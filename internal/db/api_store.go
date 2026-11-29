package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"inventory-saas/internal/models"
)

const apiKeyPrefix = "ss_live_"

// GenerateAPIKey creates a new high-entropy StockSlip API key (ss_live_<64 hex chars>),
// its display prefix, and its SHA-256 hex digest for storage.
func GenerateAPIKey() (rawKey, keyPrefix, keyHash string, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate api key entropy: %w", err)
	}
	rawKey = apiKeyPrefix + hex.EncodeToString(buf)
	keyPrefix = rawKey[:16] // "ss_live_" + first 8 hex chars
	keyHash = HashAPIKey(rawKey)
	return rawKey, keyPrefix, keyHash, nil
}

// HashAPIKey returns the SHA-256 hex digest of a raw Bearer API key.
func HashAPIKey(rawKey string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawKey)))
	return hex.EncodeToString(sum[:])
}

// --- Users & Accounts by ID (for Bearer / OAuth Auth) ---

func (s *Store) GetUserByID(ctx context.Context, userID int64) (*models.User, error) {
	var u models.User
	err := s.Pool.QueryRow(ctx, `
		SELECT id, email, full_name, password_hash, created_at
		FROM users
		WHERE id = $1
	`, userID).Scan(&u.ID, &u.Email, &u.FullName, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

func (s *Store) GetAccountForUserByID(ctx context.Context, accountID, userID int64) (*models.Account, error) {
	var a models.Account
	err := s.Pool.QueryRow(ctx, `
		SELECT a.id, a.slug, a.name, a.currency, a.plan, m.role, m.all_warehouses,
		       COALESCE(m.warehouse_id, 0), COALESCE(m.user_group_id, 0), a.created_at
		FROM accounts a
		JOIN account_members m ON m.account_id = a.id
		WHERE a.id = $1 AND m.user_id = $2
	`, accountID, userID).Scan(
		&a.ID, &a.Slug, &a.Name, &a.Currency, &a.Plan, &a.Role, &a.AllWarehouses,
		&a.WarehouseID, &a.UserGroupID, &a.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

// --- API Keys ---

func (s *Store) CreateAPIKey(ctx context.Context, accountID, userID int64, name, scopes string) (*models.APIKey, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", fmt.Errorf("api key name is required")
	}
	scopes = strings.TrimSpace(scopes)
	if scopes == "" {
		scopes = "read write"
	}

	rawKey, prefix, hash, err := GenerateAPIKey()
	if err != nil {
		return nil, "", err
	}

	var k models.APIKey
	err = s.Pool.QueryRow(ctx, `
		INSERT INTO api_keys (account_id, user_id, name, key_prefix, key_hash, scopes)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, account_id, user_id, name, key_prefix, key_hash, scopes, last_used_at, revoked_at, created_at
	`, accountID, userID, name, prefix, hash, scopes).Scan(
		&k.ID, &k.AccountID, &k.UserID, &k.Name, &k.KeyPrefix, &k.KeyHash,
		&k.Scopes, &k.LastUsedAt, &k.RevokedAt, &k.CreatedAt,
	)
	if err != nil {
		return nil, "", err
	}
	return &k, rawKey, nil
}

func (s *Store) ListAPIKeys(ctx context.Context, accountID int64) ([]models.APIKey, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT k.id, k.account_id, k.user_id, COALESCE(u.email, ''), COALESCE(u.full_name, ''),
		       k.name, k.key_prefix, k.scopes, k.last_used_at, k.revoked_at, k.created_at
		FROM api_keys k
		LEFT JOIN users u ON u.id = k.user_id
		WHERE k.account_id = $1
		ORDER BY k.revoked_at IS NOT NULL ASC, k.created_at DESC
	`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.APIKey
	for rows.Next() {
		var k models.APIKey
		if err := rows.Scan(
			&k.ID, &k.AccountID, &k.UserID, &k.UserEmail, &k.UserName,
			&k.Name, &k.KeyPrefix, &k.Scopes, &k.LastUsedAt, &k.RevokedAt, &k.CreatedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, k)
	}
	return list, rows.Err()
}

func (s *Store) RevokeAPIKey(ctx context.Context, accountID, keyID int64) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE api_keys
		SET revoked_at = NOW()
		WHERE id = $1 AND account_id = $2 AND revoked_at IS NULL
	`, keyID, accountID)
	return err
}

func (s *Store) LookupAPIKeyByHash(ctx context.Context, keyHash string) (*models.APIKey, error) {
	var k models.APIKey
	err := s.Pool.QueryRow(ctx, `
		SELECT id, account_id, user_id, name, key_prefix, key_hash, scopes, last_used_at, revoked_at, created_at
		FROM api_keys
		WHERE key_hash = $1 AND revoked_at IS NULL
	`, keyHash).Scan(
		&k.ID, &k.AccountID, &k.UserID, &k.Name, &k.KeyPrefix, &k.KeyHash,
		&k.Scopes, &k.LastUsedAt, &k.RevokedAt, &k.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &k, err
}

func (s *Store) TouchAPIKeyLastUsed(ctx context.Context, keyID int64) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE api_keys SET last_used_at = NOW() WHERE id = $1
	`, keyID)
	return err
}

// --- Suppliers CRUD ---

func (s *Store) ListSuppliers(ctx context.Context, accountID int64, query string) ([]models.Supplier, error) {
	q := strings.TrimSpace(query)
	var rows pgx.Rows
	var err error
	if q == "" {
		rows, err = s.Pool.Query(ctx, `
			SELECT id, account_id, code, name, email, phone, address, notes, created_at, updated_at
			FROM suppliers
			WHERE account_id = $1
			ORDER BY name ASC, id ASC
		`, accountID)
	} else {
		like := "%" + q + "%"
		rows, err = s.Pool.Query(ctx, `
			SELECT id, account_id, code, name, email, phone, address, notes, created_at, updated_at
			FROM suppliers
			WHERE account_id = $1 AND (code ILIKE $2 OR name ILIKE $2 OR email ILIKE $2 OR phone ILIKE $2)
			ORDER BY name ASC, id ASC
		`, accountID, like)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Supplier
	for rows.Next() {
		var sup models.Supplier
		if err := rows.Scan(
			&sup.ID, &sup.AccountID, &sup.Code, &sup.Name, &sup.Email,
			&sup.Phone, &sup.Address, &sup.Notes, &sup.CreatedAt, &sup.UpdatedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, sup)
	}
	return list, rows.Err()
}

func (s *Store) GetSupplier(ctx context.Context, accountID, supplierID int64) (*models.Supplier, error) {
	var sup models.Supplier
	err := s.Pool.QueryRow(ctx, `
		SELECT id, account_id, code, name, email, phone, address, notes, created_at, updated_at
		FROM suppliers
		WHERE id = $1 AND account_id = $2
	`, supplierID, accountID).Scan(
		&sup.ID, &sup.AccountID, &sup.Code, &sup.Name, &sup.Email,
		&sup.Phone, &sup.Address, &sup.Notes, &sup.CreatedAt, &sup.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &sup, err
}

func (s *Store) CreateSupplier(ctx context.Context, sup models.Supplier) (*models.Supplier, error) {
	code := strings.ToUpper(strings.TrimSpace(sup.Code))
	name := strings.TrimSpace(sup.Name)
	if code == "" || name == "" {
		return nil, fmt.Errorf("supplier code and name are required")
	}
	var out models.Supplier
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO suppliers (account_id, code, name, email, phone, address, notes)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, account_id, code, name, email, phone, address, notes, created_at, updated_at
	`, sup.AccountID, code, name, strings.TrimSpace(sup.Email), strings.TrimSpace(sup.Phone),
		strings.TrimSpace(sup.Address), strings.TrimSpace(sup.Notes)).Scan(
		&out.ID, &out.AccountID, &out.Code, &out.Name, &out.Email,
		&out.Phone, &out.Address, &out.Notes, &out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) UpdateSupplier(ctx context.Context, sup models.Supplier) (*models.Supplier, error) {
	code := strings.ToUpper(strings.TrimSpace(sup.Code))
	name := strings.TrimSpace(sup.Name)
	if code == "" || name == "" {
		return nil, fmt.Errorf("supplier code and name are required")
	}
	var out models.Supplier
	err := s.Pool.QueryRow(ctx, `
		UPDATE suppliers
		SET code = $3, name = $4, email = $5, phone = $6, address = $7, notes = $8, updated_at = NOW()
		WHERE id = $1 AND account_id = $2
		RETURNING id, account_id, code, name, email, phone, address, notes, created_at, updated_at
	`, sup.ID, sup.AccountID, code, name, strings.TrimSpace(sup.Email), strings.TrimSpace(sup.Phone),
		strings.TrimSpace(sup.Address), strings.TrimSpace(sup.Notes)).Scan(
		&out.ID, &out.AccountID, &out.Code, &out.Name, &out.Email,
		&out.Phone, &out.Address, &out.Notes, &out.CreatedAt, &out.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) DeleteSupplier(ctx context.Context, accountID, supplierID int64) error {
	tag, err := s.Pool.Exec(ctx, `
		DELETE FROM suppliers WHERE id = $1 AND account_id = $2
	`, supplierID, accountID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// --- Additional API Store Helpers ---

func (s *Store) GetProductByID(ctx context.Context, accountID, productPK int64) (*models.Product, error) {
	var p models.Product
	err := s.Pool.QueryRow(ctx, `
		SELECT id, account_id, product_id, barcode, name, category, size, color, unit,
		       cost_price::float8, sell_price::float8, stock_qty, min_stock, updated_at, created_at
		FROM products
		WHERE id = $1 AND account_id = $2
	`, productPK, accountID).Scan(
		&p.ID, &p.AccountID, &p.ProductID, &p.Barcode, &p.Name, &p.Category, &p.Size, &p.Color, &p.Unit,
		&p.CostPrice, &p.SellPrice, &p.StockQty, &p.MinStock, &p.UpdatedAt, &p.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &p, err
}

func (s *Store) SetDocumentSupplierID(ctx context.Context, accountID, docID, supplierID int64) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE documents
		SET supplier_id = $3, updated_at = NOW()
		WHERE id = $1 AND account_id = $2
	`, docID, accountID, supplierID)
	return err
}
