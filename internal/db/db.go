package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
	"inventory-saas/internal/models"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type Store struct {
	Pool *pgxpool.Pool
}

func Connect(ctx context.Context, databaseURL string) (*Store, error) {
	var pool *pgxpool.Pool
	var err error
	for i := 0; i < 15; i++ {
		pool, err = pgxpool.New(ctx, databaseURL)
		if err == nil {
			if pingErr := pool.Ping(ctx); pingErr == nil {
				break
			} else {
				err = pingErr
				pool.Close()
			}
		}
		time.Sleep(1 * time.Second)
	}
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	return &Store{Pool: pool}, nil
}

func (s *Store) Close() {
	s.Pool.Close()
}

func (s *Store) Migrate(ctx context.Context) error {
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		sqlBytes, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}
		if _, err := s.Pool.Exec(ctx, string(sqlBytes)); err != nil {
			return fmt.Errorf("exec migration %s: %w", name, err)
		}
	}
	return nil
}

func (s *Store) SeedDemo(ctx context.Context) error {
	var count int
	if err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM accounts WHERE slug = 'demo-store'`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	hash, err := bcrypt.GenerateFromPassword([]byte("demo1234"), bcrypt.DefaultCost)
	if err != nil {
		return err
	}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var adminID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, full_name, password_hash)
		VALUES ('admin@demo.local', 'Demo Admin', $1)
		ON CONFLICT (email) DO UPDATE SET full_name = EXCLUDED.full_name
		RETURNING id
	`, string(hash)).Scan(&adminID)
	if err != nil {
		return err
	}

	var stdUserID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, full_name, password_hash)
		VALUES ('user@demo.local', 'Alex Warehouse Clerk', $1)
		ON CONFLICT (email) DO UPDATE SET full_name = EXCLUDED.full_name
		RETURNING id
	`, string(hash)).Scan(&stdUserID)
	if err != nil {
		return err
	}

	var accID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO accounts (slug, name, currency, plan)
		VALUES ('demo-store', 'Demo Retail & Warehouse', 'USD', 'pro')
		RETURNING id
	`).Scan(&accID)
	if err != nil {
		return err
	}

	var mainWHID, eastWHID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO warehouses (account_id, code, name, address, is_default)
		VALUES ($1, 'WH-MAIN', 'Main Warehouse', '100 Logistics Way, Austin, TX', TRUE)
		RETURNING id
	`, accID).Scan(&mainWHID)
	if err != nil {
		return err
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO warehouses (account_id, code, name, address, is_default)
		VALUES ($1, 'WH-EAST', 'East Distribution Center', '450 Harbor Blvd, Newark, NJ', FALSE)
		RETURNING id
	`, accID).Scan(&eastWHID)
	if err != nil {
		return err
	}

	// Seed default user group (all permissions) + restricted example group
	var defaultGroupID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO user_groups (
			account_id, name, is_default,
			can_price_check, can_purchase_order, can_goods_in, can_stock_take,
			show_sales_price, show_cost_price, show_warehouse_stock
		)
		VALUES ($1, 'Default Operators', TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, TRUE)
		RETURNING id
	`, accID).Scan(&defaultGroupID)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO user_groups (
			account_id, name, is_default,
			can_price_check, can_purchase_order, can_goods_in, can_stock_take,
			show_sales_price, show_cost_price, show_warehouse_stock
		)
		VALUES ($1, 'Floor Price Checkers', FALSE, TRUE, FALSE, FALSE, FALSE, TRUE, FALSE, TRUE)
	`, accID); err != nil {
		return err
	}

	// Admin linked to all warehouses
	if _, err := tx.Exec(ctx, `
		INSERT INTO account_members (account_id, user_id, role, all_warehouses, warehouse_id, user_group_id)
		VALUES ($1, $2, 'admin', TRUE, NULL, NULL)
	`, accID, adminID); err != nil {
		return err
	}

	// Standard user linked to Main Warehouse and Default Operators group
	if _, err := tx.Exec(ctx, `
		INSERT INTO account_members (account_id, user_id, role, all_warehouses, warehouse_id, user_group_id)
		VALUES ($1, $2, 'standard', FALSE, $3, $4)
	`, accID, stdUserID, mainWHID, defaultGroupID); err != nil {
		return err
	}

	demoProducts := []struct {
		sku, barcode, name, cat, size, color, unit string
		cost, sell                                 float64
		mainStock, eastStock                       int
		minStock                                   int
	}{
		{"SKU-1001", "4006381333931", "Wireless Barcode Scanner Pro", "Hardware", "", "Black", "pcs", 42.00, 89.99, 16, 8, 5},
		{"SKU-1002", "5901234123457", "Thermal Label Printer 4x6", "Hardware", "4x6", "White", "pcs", 95.00, 179.00, 7, 4, 4},
		{"SKU-1003", "8901234567890", "Adhesive Shipping Labels (500pk)", "Supplies", "4x6", "White", "roll", 6.50, 14.99, 40, 22, 15},
		{"SKU-1004", "012345678905", "Heavy-Duty Storage Bin 40L", "Warehouse", "40L", "Gray", "pcs", 8.20, 19.50, 24, 14, 10},
		{"SKU-1005", "7501054530107", "Organic Arabica Coffee Beans 1kg", "Beverages", "1kg", "", "bag", 11.40, 24.90, 4, 0, 10},
		{"SKU-1006", "5012345678900", "Stainless Steel Insulated Bottle", "Lifestyle", "750ml", "Silver", "pcs", 9.00, 22.00, 12, 7, 6},
		{"SKU-1007", "3017620422003", "USB-C Industrial Power Hub", "Electronics", "", "Space Gray", "pcs", 18.50, 39.99, 3, 0, 8},
		{"SKU-1008", "9780201379624", "Packaging Stretch Wrap 500mm", "Supplies", "500mm", "Clear", "roll", 5.80, 12.50, 30, 15, 12},
		{"SKU-2001-BLK-M", "4006381440011", "Cotton Crew T-Shirt", "Apparel", "M", "Black", "pcs", 7.50, 19.99, 14, 6, 5},
		{"SKU-2001-BLK-L", "4006381440028", "Cotton Crew T-Shirt", "Apparel", "L", "Black", "pcs", 7.50, 19.99, 0, 9, 5},
		{"SKU-2001-NVY-M", "4006381440035", "Cotton Crew T-Shirt", "Apparel", "M", "Navy", "pcs", 7.50, 19.99, 8, 4, 5},
		{"SKU-2001-NVY-L", "4006381440042", "Cotton Crew T-Shirt", "Apparel", "L", "Navy", "pcs", 7.50, 19.99, 5, 3, 5},
	}

	var firstProdPK, secondProdPK int64
	for i, p := range demoProducts {
		totalStock := p.mainStock + p.eastStock
		var pk int64
		err = tx.QueryRow(ctx, `
			INSERT INTO products (account_id, product_id, barcode, name, category, size, color, unit, cost_price, sell_price, stock_qty, min_stock)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			RETURNING id
		`, accID, p.sku, p.barcode, p.name, p.cat, p.size, p.color, p.unit, p.cost, p.sell, totalStock, p.minStock).Scan(&pk)
		if err != nil {
			return err
		}

		// Seed 2 price types (cost and sales)
		if _, err := tx.Exec(ctx, `
			INSERT INTO product_prices (account_id, product_id, price_type, amount)
			VALUES ($1, $2, 'cost', $3), ($1, $2, 'sales', $4)
		`, accID, pk, p.cost, p.sell); err != nil {
			return err
		}

		// Seed per-warehouse stock
		if _, err := tx.Exec(ctx, `
			INSERT INTO warehouse_stock (warehouse_id, product_id, stock_qty)
			VALUES ($1, $3, $4), ($2, $3, $5)
		`, mainWHID, eastWHID, pk, p.mainStock, p.eastStock); err != nil {
			return err
		}

		if i == 0 {
			firstProdPK = pk
		}
		if i == 1 {
			secondProdPK = pk
		}
	}

	// Sample Draft Purchase Order
	var poID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO documents (account_id, warehouse_id, doc_type, price_type, doc_number, status, supplier, reference, notes, created_by)
		VALUES ($1, $2, 'purchase_order', 'cost', 'PO-2026-0001', 'draft', 'Global Supply Co.', 'REF-Q4-RESTOCK', 'Monthly hardware restock', $3)
		RETURNING id
	`, accID, mainWHID, adminID).Scan(&poID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO document_lines (document_id, product_id, qty, unit_price)
		VALUES ($1, $2, 10, 42.00), ($1, $3, 5, 95.00)
	`, poID, firstProdPK, secondProdPK)
	if err != nil {
		return err
	}

	// Sample Draft Goods In
	var giID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO documents (account_id, warehouse_id, doc_type, price_type, doc_number, status, supplier, reference, notes, created_by)
		VALUES ($1, $2, 'goods_in', 'cost', 'GI-2026-0001', 'draft', 'Global Supply Co.', 'PO-2026-0001', 'Dock A morning delivery', $3)
		RETURNING id
	`, accID, mainWHID, adminID).Scan(&giID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO document_lines (document_id, product_id, qty, unit_price)
		VALUES ($1, $2, 4, 42.00)
	`, giID, firstProdPK)
	if err != nil {
		return err
	}

	// Sample Open Inventory Count
	var cntID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO inventory_counts (account_id, warehouse_id, count_number, location, status, notes, created_by)
		VALUES ($1, $2, 'CNT-2026-0001', 'Aisle A', 'open', 'Cycle count', $3)
		RETURNING id
	`, accID, mainWHID, adminID).Scan(&cntID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO inventory_count_lines (count_id, product_id, system_qty, counted_qty)
		VALUES ($1, $2, 16, 16)
	`, cntID, firstProdPK)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// --- Auth & Accounts ---

func (s *Store) CreateUserAndAccount(ctx context.Context, email, fullName, passwordHash, accountName, slug, currency string) (*models.User, *models.Account, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)

	var u models.User
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, full_name, password_hash)
		VALUES ($1, $2, $3)
		RETURNING id, email, full_name, password_hash, created_at
	`, strings.ToLower(strings.TrimSpace(email)), strings.TrimSpace(fullName), passwordHash).Scan(
		&u.ID, &u.Email, &u.FullName, &u.PasswordHash, &u.CreatedAt,
	)
	if err != nil {
		return nil, nil, err
	}

	var a models.Account
	err = tx.QueryRow(ctx, `
		INSERT INTO accounts (slug, name, currency, plan)
		VALUES ($1, $2, $3, 'starter')
		RETURNING id, slug, name, currency, plan, created_at
	`, slug, strings.TrimSpace(accountName), currency).Scan(
		&a.ID, &a.Slug, &a.Name, &a.Currency, &a.Plan, &a.CreatedAt,
	)
	if err != nil {
		return nil, nil, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO warehouses (account_id, code, name, address, is_default)
		VALUES ($1, 'WH-MAIN', 'Main Warehouse', '', TRUE)
	`, a.ID); err != nil {
		return nil, nil, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO user_groups (
			account_id, name, is_default,
			can_price_check, can_purchase_order, can_goods_in, can_stock_take,
			show_sales_price, show_cost_price, show_warehouse_stock
		)
		VALUES ($1, 'Default Operators', TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, TRUE)
	`, a.ID); err != nil {
		return nil, nil, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO account_members (account_id, user_id, role, all_warehouses)
		VALUES ($1, $2, 'admin', TRUE)
	`, a.ID, u.ID); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	a.Role = models.RoleAdmin
	a.AllWarehouses = true
	return &u, &a, nil
}

func (s *Store) CreateAccountForUser(ctx context.Context, userID int64, name, slug, currency string) (*models.Account, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var a models.Account
	err = tx.QueryRow(ctx, `
		INSERT INTO accounts (slug, name, currency, plan)
		VALUES ($1, $2, $3, 'starter')
		RETURNING id, slug, name, currency, plan, created_at
	`, slug, strings.TrimSpace(name), currency).Scan(
		&a.ID, &a.Slug, &a.Name, &a.Currency, &a.Plan, &a.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO warehouses (account_id, code, name, address, is_default)
		VALUES ($1, 'WH-MAIN', 'Main Warehouse', '', TRUE)
	`, a.ID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO user_groups (
			account_id, name, is_default,
			can_price_check, can_purchase_order, can_goods_in, can_stock_take,
			show_sales_price, show_cost_price, show_warehouse_stock
		)
		VALUES ($1, 'Default Operators', TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, TRUE)
	`, a.ID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO account_members (account_id, user_id, role, all_warehouses)
		VALUES ($1, $2, 'admin', TRUE)
	`, a.ID, userID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	a.Role = models.RoleAdmin
	a.AllWarehouses = true
	return &a, nil
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (*models.User, error) {
	var u models.User
	err := s.Pool.QueryRow(ctx, `
		SELECT id, email, full_name, password_hash, created_at
		FROM users WHERE LOWER(email) = LOWER($1)
	`, strings.TrimSpace(email)).Scan(&u.ID, &u.Email, &u.FullName, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

func (s *Store) CreateSession(ctx context.Context, token string, userID int64, expiresAt time.Time) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO sessions (token, user_id, expires_at) VALUES ($1, $2, $3)
	`, token, userID, expiresAt)
	return err
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM sessions WHERE token = $1`, token)
	return err
}

func (s *Store) GetUserBySession(ctx context.Context, token string) (*models.User, error) {
	var u models.User
	err := s.Pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.full_name, u.password_hash, u.created_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token = $1 AND s.expires_at > NOW()
	`, token).Scan(&u.ID, &u.Email, &u.FullName, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

func (s *Store) ListAccountsForUser(ctx context.Context, userID int64) ([]models.Account, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT a.id, a.slug, a.name, a.currency, a.plan, m.role, m.all_warehouses,
		       COALESCE(m.warehouse_id, 0), COALESCE(m.user_group_id, 0),
		       a.allow_google_auth, a.google_allowed_domain, a.require_mfa_admins, a.created_at
		FROM accounts a
		JOIN account_members m ON m.account_id = a.id
		WHERE m.user_id = $1
		ORDER BY a.created_at DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Account
	for rows.Next() {
		var a models.Account
		if err := rows.Scan(&a.ID, &a.Slug, &a.Name, &a.Currency, &a.Plan, &a.Role, &a.AllWarehouses,
			&a.WarehouseID, &a.UserGroupID, &a.AllowGoogleAuth, &a.GoogleAllowedDomain, &a.RequireMFAAdmins, &a.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, nil
}

func (s *Store) GetAccountForUser(ctx context.Context, slug string, userID int64) (*models.Account, error) {
	var a models.Account
	err := s.Pool.QueryRow(ctx, `
		SELECT a.id, a.slug, a.name, a.currency, a.plan, m.role, m.all_warehouses,
		       COALESCE(m.warehouse_id, 0), COALESCE(m.user_group_id, 0),
		       a.allow_google_auth, a.google_allowed_domain, a.require_mfa_admins, a.created_at
		FROM accounts a
		JOIN account_members m ON m.account_id = a.id
		WHERE a.slug = $1 AND m.user_id = $2
	`, slug, userID).Scan(&a.ID, &a.Slug, &a.Name, &a.Currency, &a.Plan, &a.Role, &a.AllWarehouses,
		&a.WarehouseID, &a.UserGroupID, &a.AllowGoogleAuth, &a.GoogleAllowedDomain, &a.RequireMFAAdmins, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

func (s *Store) GetAccountBySlug(ctx context.Context, slug string) (*models.Account, error) {
	var a models.Account
	err := s.Pool.QueryRow(ctx, `
		SELECT id, slug, name, currency, plan, allow_google_auth, google_allowed_domain, require_mfa_admins, created_at
		FROM accounts
		WHERE slug = $1
	`, slug).Scan(&a.ID, &a.Slug, &a.Name, &a.Currency, &a.Plan, &a.AllowGoogleAuth, &a.GoogleAllowedDomain, &a.RequireMFAAdmins, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

func (s *Store) UpdateAccount(ctx context.Context, accountID int64, name, currency string) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE accounts SET name = $2, currency = $3 WHERE id = $1
	`, accountID, strings.TrimSpace(name), strings.ToUpper(strings.TrimSpace(currency)))
	return err
}

// --- Warehouses ---

func (s *Store) ListWarehouses(ctx context.Context, accountID int64) ([]models.Warehouse, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT w.id, w.account_id, w.code, w.name, w.address, w.is_default,
		       COALESCE((SELECT COUNT(*)::int FROM warehouse_stock ws WHERE ws.warehouse_id = w.id AND ws.stock_qty > 0), 0),
		       COALESCE((SELECT SUM(ws.stock_qty) FROM warehouse_stock ws WHERE ws.warehouse_id = w.id), 0),
		       COALESCE((
		           SELECT COUNT(DISTINCT m.user_id)::int
		           FROM account_members m
		           LEFT JOIN account_member_warehouses mw ON mw.account_id = m.account_id AND mw.user_id = m.user_id
		           WHERE m.account_id = w.account_id
		             AND (
		                 (m.role IN ('admin','owner') AND (m.all_warehouses = TRUE OR mw.warehouse_id = w.id))
		                 OR (m.role = 'standard' AND m.warehouse_id = w.id)
		             )
		       ), 0),
		       w.created_at
		FROM warehouses w
		WHERE w.account_id = $1
		ORDER BY w.is_default DESC, w.name ASC
	`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Warehouse
	for rows.Next() {
		var w models.Warehouse
		if err := rows.Scan(&w.ID, &w.AccountID, &w.Code, &w.Name, &w.Address, &w.IsDefault,
			&w.ProductCount, &w.TotalStock, &w.UserCount, &w.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, w)
	}
	return list, nil
}

func (s *Store) ListAllowedWarehouses(ctx context.Context, accountID, userID int64) ([]models.Warehouse, error) {
	var role string
	var allWH bool
	var singleWHID int64
	err := s.Pool.QueryRow(ctx, `
		SELECT role, all_warehouses, COALESCE(warehouse_id, 0)
		FROM account_members
		WHERE account_id = $1 AND user_id = $2
	`, accountID, userID).Scan(&role, &allWH, &singleWHID)
	if err != nil {
		return nil, err
	}

	if role == models.RoleStandard {
		rows, err := s.Pool.Query(ctx, `
			SELECT id, account_id, code, name, address, is_default, created_at
			FROM warehouses
			WHERE account_id = $1 AND id = $2
		`, accountID, singleWHID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var list []models.Warehouse
		for rows.Next() {
			var w models.Warehouse
			if err := rows.Scan(&w.ID, &w.AccountID, &w.Code, &w.Name, &w.Address, &w.IsDefault, &w.CreatedAt); err != nil {
				return nil, err
			}
			list = append(list, w)
		}
		return list, nil
	}

	if allWH {
		rows, err := s.Pool.Query(ctx, `
			SELECT id, account_id, code, name, address, is_default, created_at
			FROM warehouses
			WHERE account_id = $1
			ORDER BY is_default DESC, name ASC
		`, accountID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var list []models.Warehouse
		for rows.Next() {
			var w models.Warehouse
			if err := rows.Scan(&w.ID, &w.AccountID, &w.Code, &w.Name, &w.Address, &w.IsDefault, &w.CreatedAt); err != nil {
				return nil, err
			}
			list = append(list, w)
		}
		return list, nil
	}

	rows, err := s.Pool.Query(ctx, `
		SELECT w.id, w.account_id, w.code, w.name, w.address, w.is_default, w.created_at
		FROM warehouses w
		JOIN account_member_warehouses mw ON mw.warehouse_id = w.id
		WHERE mw.account_id = $1 AND mw.user_id = $2
		ORDER BY w.is_default DESC, w.name ASC
	`, accountID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []models.Warehouse
	for rows.Next() {
		var w models.Warehouse
		if err := rows.Scan(&w.ID, &w.AccountID, &w.Code, &w.Name, &w.Address, &w.IsDefault, &w.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, w)
	}
	return list, nil
}

func (s *Store) GetDefaultWarehouse(ctx context.Context, accountID int64) (*models.Warehouse, error) {
	var w models.Warehouse
	err := s.Pool.QueryRow(ctx, `
		SELECT id, account_id, code, name, address, is_default, created_at
		FROM warehouses
		WHERE account_id = $1
		ORDER BY is_default DESC, id ASC
		LIMIT 1
	`, accountID).Scan(&w.ID, &w.AccountID, &w.Code, &w.Name, &w.Address, &w.IsDefault, &w.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &w, err
}

func (s *Store) CreateWarehouse(ctx context.Context, accountID int64, code, name, address string, isDefault bool) (*models.Warehouse, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if isDefault {
		if _, err := tx.Exec(ctx, `UPDATE warehouses SET is_default = FALSE WHERE account_id = $1`, accountID); err != nil {
			return nil, err
		}
	}

	var w models.Warehouse
	err = tx.QueryRow(ctx, `
		INSERT INTO warehouses (account_id, code, name, address, is_default)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, account_id, code, name, address, is_default, created_at
	`, accountID, strings.ToUpper(strings.TrimSpace(code)), strings.TrimSpace(name), strings.TrimSpace(address), isDefault).Scan(
		&w.ID, &w.AccountID, &w.Code, &w.Name, &w.Address, &w.IsDefault, &w.CreatedAt,
	)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &w, nil
}

func (s *Store) UpdateWarehouse(ctx context.Context, accountID, whID int64, code, name, address string, isDefault bool) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if isDefault {
		if _, err := tx.Exec(ctx, `UPDATE warehouses SET is_default = FALSE WHERE account_id = $1`, accountID); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `
		UPDATE warehouses
		SET code = $3, name = $4, address = $5, is_default = CASE WHEN $6 THEN TRUE ELSE is_default END
		WHERE id = $1 AND account_id = $2
	`, whID, accountID, strings.ToUpper(strings.TrimSpace(code)), strings.TrimSpace(name), strings.TrimSpace(address), isDefault)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) DeleteWarehouse(ctx context.Context, accountID, whID int64) error {
	var total int
	if err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM warehouses WHERE account_id = $1`, accountID).Scan(&total); err != nil {
		return err
	}
	if total <= 1 {
		return fmt.Errorf("cannot delete the only warehouse in this account")
	}
	var isDef bool
	if err := s.Pool.QueryRow(ctx, `SELECT is_default FROM warehouses WHERE id = $1 AND account_id = $2`, whID, accountID).Scan(&isDef); err != nil {
		return err
	}
	if isDef {
		return fmt.Errorf("cannot delete the default warehouse; set another warehouse as default first")
	}
	var assignedStd int
	if err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM account_members WHERE account_id = $1 AND role = 'standard' AND warehouse_id = $2`, accountID, whID).Scan(&assignedStd); err != nil {
		return err
	}
	if assignedStd > 0 {
		return fmt.Errorf("cannot delete warehouse while standard users are assigned to it")
	}
	_, err := s.Pool.Exec(ctx, `DELETE FROM warehouses WHERE id = $1 AND account_id = $2`, whID, accountID)
	if err != nil {
		return fmt.Errorf("cannot delete warehouse referenced by documents or inventory counts")
	}
	return nil
}

// --- User Groups (PWA Scanner Permissions) ---

func (s *Store) ListUserGroups(ctx context.Context, accountID int64) ([]models.UserGroup, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT g.id, g.account_id, g.name, g.is_default,
		       g.can_price_check, g.can_purchase_order, g.can_goods_in, g.can_stock_take,
		       g.show_sales_price, g.show_cost_price, g.show_warehouse_stock,
		       COALESCE((SELECT COUNT(*)::int FROM account_members m WHERE m.account_id = g.account_id AND m.user_group_id = g.id), 0),
		       g.created_at
		FROM user_groups g
		WHERE g.account_id = $1
		ORDER BY g.is_default DESC, g.name ASC
	`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.UserGroup
	for rows.Next() {
		var g models.UserGroup
		if err := rows.Scan(
			&g.ID, &g.AccountID, &g.Name, &g.IsDefault,
			&g.CanPriceCheck, &g.CanPurchaseOrder, &g.CanGoodsIn, &g.CanStockTake,
			&g.ShowSalesPrice, &g.ShowCostPrice, &g.ShowWarehouseStock,
			&g.UserCount, &g.CreatedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, g)
	}
	return list, nil
}

func (s *Store) GetScannerPermissionsForUser(ctx context.Context, accountID, userID int64) (models.ScannerPermissions, error) {
	var p models.ScannerPermissions
	err := s.Pool.QueryRow(ctx, `
		SELECT g.name, g.can_price_check, g.can_purchase_order, g.can_goods_in, g.can_stock_take,
		       g.show_sales_price, g.show_cost_price, g.show_warehouse_stock
		FROM account_members m
		JOIN user_groups g ON g.id = m.user_group_id
		WHERE m.account_id = $1 AND m.user_id = $2
	`, accountID, userID).Scan(
		&p.GroupName, &p.CanPriceCheck, &p.CanPurchaseOrder, &p.CanGoodsIn, &p.CanStockTake,
		&p.ShowSalesPrice, &p.ShowCostPrice, &p.ShowWarehouseStock,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// Fall back to the account's default group if user has no explicit group
		err = s.Pool.QueryRow(ctx, `
			SELECT name, can_price_check, can_purchase_order, can_goods_in, can_stock_take,
			       show_sales_price, show_cost_price, show_warehouse_stock
			FROM user_groups
			WHERE account_id = $1
			ORDER BY is_default DESC, id ASC
			LIMIT 1
		`, accountID).Scan(
			&p.GroupName, &p.CanPriceCheck, &p.CanPurchaseOrder, &p.CanGoodsIn, &p.CanStockTake,
			&p.ShowSalesPrice, &p.ShowCostPrice, &p.ShowWarehouseStock,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return models.FullScannerPermissions(), nil
		}
	}
	return p, err
}

func (s *Store) CreateUserGroup(ctx context.Context, g models.UserGroup) (*models.UserGroup, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if g.IsDefault {
		if _, err := tx.Exec(ctx, `UPDATE user_groups SET is_default = FALSE WHERE account_id = $1`, g.AccountID); err != nil {
			return nil, err
		}
	}

	var out models.UserGroup
	err = tx.QueryRow(ctx, `
		INSERT INTO user_groups (
			account_id, name, is_default,
			can_price_check, can_purchase_order, can_goods_in, can_stock_take,
			show_sales_price, show_cost_price, show_warehouse_stock
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id, account_id, name, is_default,
		          can_price_check, can_purchase_order, can_goods_in, can_stock_take,
		          show_sales_price, show_cost_price, show_warehouse_stock, created_at
	`, g.AccountID, strings.TrimSpace(g.Name), g.IsDefault,
		g.CanPriceCheck, g.CanPurchaseOrder, g.CanGoodsIn, g.CanStockTake,
		g.ShowSalesPrice, g.ShowCostPrice, g.ShowWarehouseStock,
	).Scan(
		&out.ID, &out.AccountID, &out.Name, &out.IsDefault,
		&out.CanPriceCheck, &out.CanPurchaseOrder, &out.CanGoodsIn, &out.CanStockTake,
		&out.ShowSalesPrice, &out.ShowCostPrice, &out.ShowWarehouseStock, &out.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) UpdateUserGroup(ctx context.Context, g models.UserGroup) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if g.IsDefault {
		if _, err := tx.Exec(ctx, `UPDATE user_groups SET is_default = FALSE WHERE account_id = $1`, g.AccountID); err != nil {
			return err
		}
	}

	_, err = tx.Exec(ctx, `
		UPDATE user_groups
		SET name = $3,
		    is_default = CASE WHEN $4 THEN TRUE ELSE is_default END,
		    can_price_check = $5,
		    can_purchase_order = $6,
		    can_goods_in = $7,
		    can_stock_take = $8,
		    show_sales_price = $9,
		    show_cost_price = $10,
		    show_warehouse_stock = $11
		WHERE id = $1 AND account_id = $2
	`, g.ID, g.AccountID, strings.TrimSpace(g.Name), g.IsDefault,
		g.CanPriceCheck, g.CanPurchaseOrder, g.CanGoodsIn, g.CanStockTake,
		g.ShowSalesPrice, g.ShowCostPrice, g.ShowWarehouseStock)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) DeleteUserGroup(ctx context.Context, accountID, groupID int64) error {
	var isDef bool
	if err := s.Pool.QueryRow(ctx, `SELECT is_default FROM user_groups WHERE id = $1 AND account_id = $2`, groupID, accountID).Scan(&isDef); err != nil {
		return err
	}
	if isDef {
		return fmt.Errorf("cannot delete the default user group; set another group as default first")
	}
	var assigned int
	if err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM account_members WHERE account_id = $1 AND user_group_id = $2`, accountID, groupID).Scan(&assigned); err != nil {
		return err
	}
	if assigned > 0 {
		return fmt.Errorf("cannot delete user group while %d user(s) are assigned to it", assigned)
	}
	_, err := s.Pool.Exec(ctx, `DELETE FROM user_groups WHERE id = $1 AND account_id = $2`, groupID, accountID)
	return err
}

// --- Tenant Users (Account Members) ---

func (s *Store) ListAccountMembers(ctx context.Context, accountID int64) ([]models.AccountMember, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT u.id, u.email, u.full_name, m.role, m.all_warehouses,
		       COALESCE(m.warehouse_id, 0), COALESCE(w.name, ''),
		       COALESCE(m.user_group_id, 0), COALESCE(g.name, ''),
		       EXISTS(SELECT 1 FROM user_identities ui WHERE ui.user_id = u.id AND ui.provider = 'google'),
		       COALESCE((SELECT COUNT(*)::int FROM user_passkeys up WHERE up.user_id = u.id), 0),
		       COALESCE((SELECT ut.enabled FROM user_totp ut WHERE ut.user_id = u.id), FALSE)
		FROM account_members m
		JOIN users u ON u.id = m.user_id
		LEFT JOIN warehouses w ON w.id = m.warehouse_id
		LEFT JOIN user_groups g ON g.id = m.user_group_id
		WHERE m.account_id = $1
		ORDER BY m.created_at ASC
	`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var res []models.AccountMember
	idxByUser := map[int64]int{}
	for rows.Next() {
		var m models.AccountMember
		if err := rows.Scan(&m.UserID, &m.Email, &m.FullName, &m.Role, &m.AllWarehouses,
			&m.WarehouseID, &m.WarehouseName, &m.UserGroupID, &m.UserGroupName,
			&m.HasGoogle, &m.PasskeyCount, &m.TOTPEnabled); err != nil {
			return nil, err
		}
		if m.Role == "owner" {
			m.Role = models.RoleAdmin
		} else if m.Role == "operator" {
			m.Role = models.RoleStandard
		}
		idxByUser[m.UserID] = len(res)
		res = append(res, m)
	}

	// Load multi-warehouse links for admins
	mwRows, err := s.Pool.Query(ctx, `
		SELECT mw.user_id, w.id, w.code, w.name
		FROM account_member_warehouses mw
		JOIN warehouses w ON w.id = mw.warehouse_id
		WHERE mw.account_id = $1
		ORDER BY w.name ASC
	`, accountID)
	if err == nil {
		defer mwRows.Close()
		for mwRows.Next() {
			var uid int64
			var w models.Warehouse
			if err := mwRows.Scan(&uid, &w.ID, &w.Code, &w.Name); err == nil {
				if idx, ok := idxByUser[uid]; ok {
					res[idx].WarehouseIDs = append(res[idx].WarehouseIDs, w.ID)
					res[idx].Warehouses = append(res[idx].Warehouses, w)
				}
			}
		}
	}
	return res, nil
}

func (s *Store) UpsertAccountMember(ctx context.Context, accountID int64, email, fullName, passwordHash, role string, allWarehouses bool, singleWarehouseID int64, multiWarehouseIDs []int64, userGroupID int64) error {
	if role != models.RoleAdmin && role != models.RoleStandard {
		role = models.RoleStandard
	}
	if role == models.RoleStandard && singleWarehouseID <= 0 {
		return fmt.Errorf("standard user must be linked to a single warehouse")
	}
	if role == models.RoleAdmin && !allWarehouses && len(multiWarehouseIDs) == 0 {
		return fmt.Errorf("admin must be linked to all warehouses or at least one warehouse")
	}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var userID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, full_name, password_hash)
		VALUES ($1, $2, $3)
		ON CONFLICT (email) DO UPDATE SET full_name = users.full_name
		RETURNING id
	`, strings.ToLower(strings.TrimSpace(email)), strings.TrimSpace(fullName), passwordHash).Scan(&userID)
	if err != nil {
		return err
	}

	if err := upsertMemberRoleAndWarehousesTx(ctx, tx, accountID, userID, role, allWarehouses, singleWarehouseID, multiWarehouseIDs, userGroupID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) UpdateAccountMember(ctx context.Context, accountID, userID int64, role string, allWarehouses bool, singleWarehouseID int64, multiWarehouseIDs []int64, userGroupID int64) error {
	if role != models.RoleAdmin && role != models.RoleStandard {
		role = models.RoleStandard
	}
	if role == models.RoleStandard && singleWarehouseID <= 0 {
		return fmt.Errorf("standard user must be linked to a single warehouse")
	}
	if role == models.RoleAdmin && !allWarehouses && len(multiWarehouseIDs) == 0 {
		return fmt.Errorf("admin must be linked to all warehouses or at least one warehouse")
	}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Ensure we don't demote the last admin
	if role == models.RoleStandard {
		var otherAdmins int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM account_members
			WHERE account_id = $1 AND role IN ('admin','owner') AND user_id <> $2
		`, accountID, userID).Scan(&otherAdmins); err != nil {
			return err
		}
		if otherAdmins == 0 {
			return fmt.Errorf("cannot demote the only admin in this account")
		}
	}

	if err := upsertMemberRoleAndWarehousesTx(ctx, tx, accountID, userID, role, allWarehouses, singleWarehouseID, multiWarehouseIDs, userGroupID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func upsertMemberRoleAndWarehousesTx(ctx context.Context, tx pgx.Tx, accountID, userID int64, role string, allWarehouses bool, singleWarehouseID int64, multiWarehouseIDs []int64, userGroupID int64) error {
	if role == models.RoleStandard {
		// Verify warehouse belongs to this account
		var exists int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM warehouses WHERE id = $1 AND account_id = $2`, singleWarehouseID, accountID).Scan(&exists); err != nil || exists == 0 {
			return fmt.Errorf("selected warehouse does not belong to this account")
		}
		// Resolve user group (verify belongs to account, or fall back to account's default group)
		var validGroupID int64
		if userGroupID > 0 {
			_ = tx.QueryRow(ctx, `SELECT id FROM user_groups WHERE id = $1 AND account_id = $2`, userGroupID, accountID).Scan(&validGroupID)
		}
		if validGroupID == 0 {
			_ = tx.QueryRow(ctx, `SELECT id FROM user_groups WHERE account_id = $1 ORDER BY is_default DESC, id ASC LIMIT 1`, accountID).Scan(&validGroupID)
		}
		if validGroupID == 0 {
			return fmt.Errorf("standard user must belong to a user group")
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO account_members (account_id, user_id, role, all_warehouses, warehouse_id, user_group_id)
			VALUES ($1, $2, 'standard', FALSE, $3, $4)
			ON CONFLICT (account_id, user_id)
			DO UPDATE SET role = 'standard', all_warehouses = FALSE, warehouse_id = EXCLUDED.warehouse_id, user_group_id = EXCLUDED.user_group_id
		`, accountID, userID, singleWarehouseID, validGroupID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM account_member_warehouses WHERE account_id = $1 AND user_id = $2`, accountID, userID)
		return err
	}

	// Admin role
	if _, err := tx.Exec(ctx, `
		INSERT INTO account_members (account_id, user_id, role, all_warehouses, warehouse_id, user_group_id)
		VALUES ($1, $2, 'admin', $3, NULL, NULL)
		ON CONFLICT (account_id, user_id)
		DO UPDATE SET role = 'admin', all_warehouses = EXCLUDED.all_warehouses, warehouse_id = NULL, user_group_id = NULL
	`, accountID, userID, allWarehouses); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM account_member_warehouses WHERE account_id = $1 AND user_id = $2`, accountID, userID); err != nil {
		return err
	}
	if !allWarehouses {
		for _, whID := range multiWarehouseIDs {
			if _, err := tx.Exec(ctx, `
				INSERT INTO account_member_warehouses (account_id, user_id, warehouse_id)
				SELECT $1, $2, w.id FROM warehouses w WHERE w.id = $3 AND w.account_id = $1
				ON CONFLICT DO NOTHING
			`, accountID, userID, whID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) RemoveAccountMember(ctx context.Context, accountID, userID int64) error {
	var otherAdmins int
	if err := s.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM account_members
		WHERE account_id = $1 AND role IN ('admin','owner') AND user_id <> $2
	`, accountID, userID).Scan(&otherAdmins); err != nil {
		return err
	}
	var targetRole string
	if err := s.Pool.QueryRow(ctx, `SELECT role FROM account_members WHERE account_id = $1 AND user_id = $2`, accountID, userID).Scan(&targetRole); err != nil {
		return err
	}
	if (targetRole == models.RoleAdmin || targetRole == "owner") && otherAdmins == 0 {
		return fmt.Errorf("cannot remove the only admin in this account")
	}
	_, err := s.Pool.Exec(ctx, `DELETE FROM account_members WHERE account_id = $1 AND user_id = $2`, accountID, userID)
	return err
}

// --- Dashboard ---

func (s *Store) GetDashboardStats(ctx context.Context, accountID int64, warehouseIDs []int64) (models.DashboardStats, error) {
	var st models.DashboardStats
	if len(warehouseIDs) > 0 {
		err := s.Pool.QueryRow(ctx, `
			WITH scoped_stock AS (
				SELECT p.id, p.min_stock, p.cost_price, p.sell_price,
				       COALESCE(SUM(ws.stock_qty), 0) AS qty
				FROM products p
				LEFT JOIN warehouse_stock ws ON ws.product_id = p.id AND ws.warehouse_id = ANY($2)
				WHERE p.account_id = $1
				GROUP BY p.id
			)
			SELECT
				COUNT(*)::int,
				COALESCE(SUM(CASE WHEN qty <= min_stock THEN 1 ELSE 0 END), 0)::int,
				COALESCE(SUM(qty), 0),
				COALESCE(SUM(qty * cost_price), 0)::float8,
				COALESCE(SUM(qty * sell_price), 0)::float8
			FROM scoped_stock
		`, accountID, warehouseIDs).Scan(&st.TotalProducts, &st.LowStockProducts, &st.TotalStockUnits, &st.InventoryValue, &st.SalesValue)
		if err != nil {
			return st, err
		}
		st.WarehouseCount = len(warehouseIDs)
		_ = s.Pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM documents WHERE account_id = $1 AND doc_type = 'purchase_order' AND status IN ('draft','submitted') AND warehouse_id = ANY($2)`, accountID, warehouseIDs).Scan(&st.OpenPurchaseOrders)
		_ = s.Pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM documents WHERE account_id = $1 AND doc_type = 'goods_in' AND status = 'draft' AND warehouse_id = ANY($2)`, accountID, warehouseIDs).Scan(&st.DraftGoodsIn)
		_ = s.Pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM inventory_counts WHERE account_id = $1 AND status = 'open' AND warehouse_id = ANY($2)`, accountID, warehouseIDs).Scan(&st.OpenCounts)
		return st, nil
	}

	err := s.Pool.QueryRow(ctx, `
		SELECT
			COUNT(*)::int,
			COALESCE(SUM(CASE WHEN stock_qty <= min_stock THEN 1 ELSE 0 END), 0)::int,
			COALESCE(SUM(stock_qty), 0),
			COALESCE(SUM(stock_qty * cost_price), 0)::float8,
			COALESCE(SUM(stock_qty * sell_price), 0)::float8
		FROM products WHERE account_id = $1
	`, accountID).Scan(&st.TotalProducts, &st.LowStockProducts, &st.TotalStockUnits, &st.InventoryValue, &st.SalesValue)
	if err != nil {
		return st, err
	}
	_ = s.Pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM warehouses WHERE account_id = $1`, accountID).Scan(&st.WarehouseCount)
	_ = s.Pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM documents WHERE account_id = $1 AND doc_type = 'purchase_order' AND status IN ('draft','submitted')`, accountID).Scan(&st.OpenPurchaseOrders)
	_ = s.Pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM documents WHERE account_id = $1 AND doc_type = 'goods_in' AND status = 'draft'`, accountID).Scan(&st.DraftGoodsIn)
	_ = s.Pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM inventory_counts WHERE account_id = $1 AND status = 'open'`, accountID).Scan(&st.OpenCounts)
	return st, nil
}

// --- Products ---

func (s *Store) ListProducts(ctx context.Context, accountID int64, query string, warehouseIDs []int64) ([]models.Product, error) {
	q := strings.TrimSpace(query)
	var rows pgx.Rows
	var err error
	if len(warehouseIDs) > 0 {
		if q == "" {
			rows, err = s.Pool.Query(ctx, `
				SELECT p.id, p.account_id, p.product_id, p.barcode, p.name, p.category, p.size, p.color, p.unit,
				       p.cost_price::float8, p.sell_price::float8,
				       COALESCE(SUM(ws.stock_qty), 0) AS scoped_stock,
				       p.min_stock, p.updated_at, p.created_at
				FROM products p
				LEFT JOIN warehouse_stock ws ON ws.product_id = p.id AND ws.warehouse_id = ANY($2)
				WHERE p.account_id = $1
				GROUP BY p.id
				ORDER BY p.updated_at DESC, p.id DESC
			`, accountID, warehouseIDs)
		} else {
			like := "%" + q + "%"
			rows, err = s.Pool.Query(ctx, `
				SELECT p.id, p.account_id, p.product_id, p.barcode, p.name, p.category, p.size, p.color, p.unit,
				       p.cost_price::float8, p.sell_price::float8,
				       COALESCE(SUM(ws.stock_qty), 0) AS scoped_stock,
				       p.min_stock, p.updated_at, p.created_at
				FROM products p
				LEFT JOIN warehouse_stock ws ON ws.product_id = p.id AND ws.warehouse_id = ANY($3)
				WHERE p.account_id = $1 AND (p.product_id ILIKE $2 OR p.barcode ILIKE $2 OR p.name ILIKE $2 OR p.category ILIKE $2 OR p.size ILIKE $2 OR p.color ILIKE $2)
				GROUP BY p.id
				ORDER BY p.updated_at DESC, p.id DESC
			`, accountID, like, warehouseIDs)
		}
	} else {
		if q == "" {
			rows, err = s.Pool.Query(ctx, `
				SELECT id, account_id, product_id, barcode, name, category, size, color, unit, cost_price::float8, sell_price::float8, stock_qty, min_stock, updated_at, created_at
				FROM products
				WHERE account_id = $1
				ORDER BY updated_at DESC, id DESC
			`, accountID)
		} else {
			like := "%" + q + "%"
			rows, err = s.Pool.Query(ctx, `
				SELECT id, account_id, product_id, barcode, name, category, size, color, unit, cost_price::float8, sell_price::float8, stock_qty, min_stock, updated_at, created_at
				FROM products
				WHERE account_id = $1 AND (product_id ILIKE $2 OR barcode ILIKE $2 OR name ILIKE $2 OR category ILIKE $2 OR size ILIKE $2 OR color ILIKE $2)
				ORDER BY updated_at DESC, id DESC
			`, accountID, like)
		}
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Product
	for rows.Next() {
		var p models.Product
		if err := rows.Scan(&p.ID, &p.AccountID, &p.ProductID, &p.Barcode, &p.Name, &p.Category, &p.Size, &p.Color, &p.Unit, &p.CostPrice, &p.SellPrice, &p.StockQty, &p.MinStock, &p.UpdatedAt, &p.CreatedAt); err != nil {
			return nil, err
		}
		p.WarehouseStock = p.StockQty
		list = append(list, p)
	}
	return list, nil
}

func (s *Store) LookupProductByCode(ctx context.Context, accountID int64, code string, warehouseID int64) (*models.Product, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, nil
	}
	var p models.Product
	err := s.Pool.QueryRow(ctx, `
		SELECT p.id, p.account_id, p.product_id, p.barcode, p.name, p.category, p.size, p.color, p.unit,
		       p.cost_price::float8, p.sell_price::float8, p.stock_qty,
		       COALESCE((SELECT ws.stock_qty FROM warehouse_stock ws WHERE ws.product_id = p.id AND ws.warehouse_id = $3), 0),
		       p.min_stock, p.updated_at, p.created_at
		FROM products p
		WHERE p.account_id = $1 AND (LOWER(p.product_id) = LOWER($2) OR LOWER(p.barcode) = LOWER($2))
		LIMIT 1
	`, accountID, code, warehouseID).Scan(
		&p.ID, &p.AccountID, &p.ProductID, &p.Barcode, &p.Name, &p.Category, &p.Size, &p.Color, &p.Unit,
		&p.CostPrice, &p.SellPrice, &p.StockQty, &p.WarehouseStock, &p.MinStock, &p.UpdatedAt, &p.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.lookupProductByExtraBarcode(ctx, accountID, code, warehouseID)
	}
	p.PackQty, p.PackUnit = models.WholeQty(1), p.Unit
	return &p, err
}

func (s *Store) lookupProductByExtraBarcode(ctx context.Context, accountID int64, code string, warehouseID int64) (*models.Product, error) {
	var p models.Product
	err := s.Pool.QueryRow(ctx, `
		SELECT p.id, p.account_id, p.product_id, p.barcode, p.name, p.category, p.size, p.color, p.unit,
		       p.cost_price::float8, p.sell_price::float8, p.stock_qty,
		       COALESCE((SELECT ws.stock_qty FROM warehouse_stock ws WHERE ws.product_id = p.id AND ws.warehouse_id = $3), 0),
		       p.min_stock, p.updated_at, p.created_at, b.qty_per, b.unit
		FROM product_barcodes b
		JOIN products p ON p.id = b.product_id AND p.account_id = b.account_id
		WHERE b.account_id = $1 AND LOWER(b.barcode) = LOWER($2)
		LIMIT 1
	`, accountID, code, warehouseID).Scan(
		&p.ID, &p.AccountID, &p.ProductID, &p.Barcode, &p.Name, &p.Category, &p.Size, &p.Color, &p.Unit,
		&p.CostPrice, &p.SellPrice, &p.StockQty, &p.WarehouseStock, &p.MinStock, &p.UpdatedAt, &p.CreatedAt,
		&p.PackQty, &p.PackUnit,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &p, err
}

// ListProductBarcodes returns the additional barcodes of the given products.
func (s *Store) ListProductBarcodes(ctx context.Context, accountID int64, productIDs []int64) (map[int64][]models.ProductBarcode, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT product_id, barcode, unit, qty_per
		FROM product_barcodes
		WHERE account_id = $1 AND product_id = ANY($2)
		ORDER BY product_id, barcode
	`, accountID, productIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64][]models.ProductBarcode)
	for rows.Next() {
		var id int64
		var b models.ProductBarcode
		if err := rows.Scan(&id, &b.Barcode, &b.Unit, &b.QtyPer); err != nil {
			return nil, err
		}
		out[id] = append(out[id], b)
	}
	return out, rows.Err()
}

// ListProductVariants returns all products in the account sharing the same
// normalized name (e.g., different sizes or colors of the same item), along
// with their stock in the given warehouse.
func (s *Store) ListProductVariants(ctx context.Context, accountID int64, productName string, warehouseID int64) ([]models.Product, error) {
	name := strings.TrimSpace(productName)
	if name == "" {
		return nil, nil
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT p.id, p.account_id, p.product_id, p.barcode, p.name, p.category, p.size, p.color, p.unit,
		       p.cost_price::float8, p.sell_price::float8, p.stock_qty,
		       COALESCE((SELECT ws.stock_qty FROM warehouse_stock ws WHERE ws.product_id = p.id AND ws.warehouse_id = $3), 0),
		       p.min_stock, p.updated_at, p.created_at
		FROM products p
		WHERE p.account_id = $1 AND LOWER(TRIM(p.name)) = LOWER($2)
		ORDER BY LOWER(p.color) ASC, LOWER(p.size) ASC, p.product_id ASC
	`, accountID, name, warehouseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Product
	for rows.Next() {
		var p models.Product
		if err := rows.Scan(
			&p.ID, &p.AccountID, &p.ProductID, &p.Barcode, &p.Name, &p.Category, &p.Size, &p.Color, &p.Unit,
			&p.CostPrice, &p.SellPrice, &p.StockQty, &p.WarehouseStock, &p.MinStock, &p.UpdatedAt, &p.CreatedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func (s *Store) CreateProduct(ctx context.Context, p models.Product, warehouseID int64) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if warehouseID <= 0 {
		_ = tx.QueryRow(ctx, `SELECT id FROM warehouses WHERE account_id = $1 ORDER BY is_default DESC, id ASC LIMIT 1`, p.AccountID).Scan(&warehouseID)
	}

	var pk int64
	err = tx.QueryRow(ctx, `
		INSERT INTO products (account_id, product_id, barcode, name, category, size, color, unit, cost_price, sell_price, stock_qty, min_stock)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING id
	`, p.AccountID, strings.TrimSpace(p.ProductID), strings.TrimSpace(p.Barcode), strings.TrimSpace(p.Name),
		strings.TrimSpace(p.Category), strings.TrimSpace(p.Size), strings.TrimSpace(p.Color),
		strings.TrimSpace(p.Unit), p.CostPrice, p.SellPrice, p.StockQty, p.MinStock).Scan(&pk)
	if err != nil {
		return err
	}

	// Sync 2 price types: cost and sales
	if _, err := tx.Exec(ctx, `
		INSERT INTO product_prices (account_id, product_id, price_type, amount, updated_at)
		VALUES ($1, $2, 'cost', $3, NOW()), ($1, $2, 'sales', $4, NOW())
	`, p.AccountID, pk, p.CostPrice, p.SellPrice); err != nil {
		return err
	}

	if warehouseID > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO warehouse_stock (warehouse_id, product_id, stock_qty, updated_at)
			VALUES ($1, $2, $3, NOW())
			ON CONFLICT (warehouse_id, product_id) DO UPDATE SET stock_qty = EXCLUDED.stock_qty, updated_at = NOW()
		`, warehouseID, pk, p.StockQty); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

func (s *Store) UpdateProduct(ctx context.Context, p models.Product, warehouseID int64) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		UPDATE products
		SET product_id = $3, barcode = $4, name = $5, category = $6, size = $7, color = $8, unit = $9,
		    cost_price = $10, sell_price = $11, min_stock = $12, updated_at = NOW()
		WHERE id = $1 AND account_id = $2
	`, p.ID, p.AccountID, strings.TrimSpace(p.ProductID), strings.TrimSpace(p.Barcode), strings.TrimSpace(p.Name),
		strings.TrimSpace(p.Category), strings.TrimSpace(p.Size), strings.TrimSpace(p.Color),
		strings.TrimSpace(p.Unit), p.CostPrice, p.SellPrice, p.MinStock)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO product_prices (account_id, product_id, price_type, amount, updated_at)
		VALUES ($1, $2, 'cost', $3, NOW()), ($1, $2, 'sales', $4, NOW())
		ON CONFLICT (account_id, product_id, price_type)
		DO UPDATE SET amount = EXCLUDED.amount, updated_at = NOW()
	`, p.AccountID, p.ID, p.CostPrice, p.SellPrice); err != nil {
		return err
	}

	if warehouseID > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO warehouse_stock (warehouse_id, product_id, stock_qty, updated_at)
			VALUES ($1, $2, $3, NOW())
			ON CONFLICT (warehouse_id, product_id) DO UPDATE SET stock_qty = EXCLUDED.stock_qty, updated_at = NOW()
		`, warehouseID, p.ID, p.StockQty); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE products p
			SET stock_qty = COALESCE((SELECT SUM(ws.stock_qty) FROM warehouse_stock ws WHERE ws.product_id = p.id), 0),
			    updated_at = NOW()
			WHERE p.id = $1 AND p.account_id = $2
		`, p.ID, p.AccountID); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

func (s *Store) DeleteProduct(ctx context.Context, accountID, productPK int64) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM products WHERE id = $1 AND account_id = $2`, productPK, accountID)
	return err
}

// --- Prices (2 Price Types: sales & cost) ---

func (s *Store) ListProductPrices(ctx context.Context, accountID int64, priceType, query string) ([]models.ProductPrice, error) {
	q := strings.TrimSpace(query)
	like := "%" + q + "%"
	var rows pgx.Rows
	var err error
	if q == "" {
		rows, err = s.Pool.Query(ctx, `
			SELECT p.id, p.account_id, p.product_id, p.barcode, p.name, p.category, p.unit,
			       COALESCE(pc.amount, p.cost_price)::float8 AS cost_amt,
			       COALESCE(ps.amount, p.sell_price)::float8 AS sales_amt,
			       GREATEST(p.updated_at, COALESCE(pc.updated_at, p.updated_at), COALESCE(ps.updated_at, p.updated_at))
			FROM products p
			LEFT JOIN product_prices pc ON pc.product_id = p.id AND pc.account_id = p.account_id AND pc.price_type = 'cost'
			LEFT JOIN product_prices ps ON ps.product_id = p.id AND ps.account_id = p.account_id AND ps.price_type = 'sales'
			WHERE p.account_id = $1
			ORDER BY p.product_id ASC
		`, accountID)
	} else {
		rows, err = s.Pool.Query(ctx, `
			SELECT p.id, p.account_id, p.product_id, p.barcode, p.name, p.category, p.unit,
			       COALESCE(pc.amount, p.cost_price)::float8 AS cost_amt,
			       COALESCE(ps.amount, p.sell_price)::float8 AS sales_amt,
			       GREATEST(p.updated_at, COALESCE(pc.updated_at, p.updated_at), COALESCE(ps.updated_at, p.updated_at))
			FROM products p
			LEFT JOIN product_prices pc ON pc.product_id = p.id AND pc.account_id = p.account_id AND pc.price_type = 'cost'
			LEFT JOIN product_prices ps ON ps.product_id = p.id AND ps.account_id = p.account_id AND ps.price_type = 'sales'
			WHERE p.account_id = $1 AND (p.product_id ILIKE $2 OR p.barcode ILIKE $2 OR p.name ILIKE $2 OR p.category ILIKE $2)
			ORDER BY p.product_id ASC
		`, accountID, like)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.ProductPrice
	for rows.Next() {
		var pp models.ProductPrice
		if err := rows.Scan(&pp.ProductPK, &pp.AccountID, &pp.ProductID, &pp.Barcode, &pp.Name, &pp.Category, &pp.Unit, &pp.CostPrice, &pp.SellPrice, &pp.UpdatedAt); err != nil {
			return nil, err
		}
		pp.PriceType = priceType
		if priceType == models.PriceTypeCost {
			pp.Amount = pp.CostPrice
		} else {
			pp.Amount = pp.SellPrice
		}
		pp.MarginAmt = pp.SellPrice - pp.CostPrice
		if pp.SellPrice > 0 {
			pp.MarginPct = (pp.MarginAmt / pp.SellPrice) * 100
		}
		list = append(list, pp)
	}
	return list, nil
}

func (s *Store) UpsertProductPrice(ctx context.Context, accountID, productPK int64, priceType string, amount float64) error {
	if priceType != models.PriceTypeSales && priceType != models.PriceTypeCost {
		return fmt.Errorf("invalid price type: %s", priceType)
	}
	if amount < 0 {
		amount = 0
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var owned bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE id = $1 AND account_id = $2)`, productPK, accountID).Scan(&owned); err != nil {
		return err
	}
	if !owned {
		return fmt.Errorf("product not found")
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO product_prices (account_id, product_id, price_type, amount, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (account_id, product_id, price_type)
		DO UPDATE SET amount = EXCLUDED.amount, updated_at = NOW()
	`, accountID, productPK, priceType, amount); err != nil {
		return err
	}

	if priceType == models.PriceTypeSales {
		_, err = tx.Exec(ctx, `UPDATE products SET sell_price = $3, updated_at = NOW() WHERE id = $1 AND account_id = $2`, productPK, accountID, amount)
	} else {
		_, err = tx.Exec(ctx, `UPDATE products SET cost_price = $3, updated_at = NOW() WHERE id = $1 AND account_id = $2`, productPK, accountID, amount)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// --- Documents (Purchase Order & Goods In) ---

func (s *Store) ListDocuments(ctx context.Context, accountID int64, docType string, warehouseIDs []int64) ([]models.Document, error) {
	var rows pgx.Rows
	var err error
	if len(warehouseIDs) > 0 {
		rows, err = s.Pool.Query(ctx, `
			SELECT d.id, d.account_id, COALESCE(d.warehouse_id, 0), COALESCE(w.name, ''), d.doc_type, d.price_type,
			       d.doc_number, d.status, d.supplier, d.reference, d.notes,
			       COUNT(l.id)::int AS line_count,
			       COALESCE(SUM(l.qty), 0) AS total_qty,
			       COALESCE(SUM(l.qty * l.unit_price), 0)::float8 AS total_amt,
			       d.created_at, d.updated_at, d.posted_at
			FROM documents d
			LEFT JOIN warehouses w ON w.id = d.warehouse_id
			LEFT JOIN document_lines l ON l.document_id = d.id
			WHERE d.account_id = $1 AND d.doc_type = $2 AND d.warehouse_id = ANY($3)
			GROUP BY d.id, w.name
			ORDER BY d.created_at DESC
		`, accountID, docType, warehouseIDs)
	} else {
		rows, err = s.Pool.Query(ctx, `
			SELECT d.id, d.account_id, COALESCE(d.warehouse_id, 0), COALESCE(w.name, ''), d.doc_type, d.price_type,
			       d.doc_number, d.status, d.supplier, d.reference, d.notes,
			       COUNT(l.id)::int AS line_count,
			       COALESCE(SUM(l.qty), 0) AS total_qty,
			       COALESCE(SUM(l.qty * l.unit_price), 0)::float8 AS total_amt,
			       d.created_at, d.updated_at, d.posted_at
			FROM documents d
			LEFT JOIN warehouses w ON w.id = d.warehouse_id
			LEFT JOIN document_lines l ON l.document_id = d.id
			WHERE d.account_id = $1 AND d.doc_type = $2
			GROUP BY d.id, w.name
			ORDER BY d.created_at DESC
		`, accountID, docType)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var docs []models.Document
	for rows.Next() {
		var d models.Document
		if err := rows.Scan(&d.ID, &d.AccountID, &d.WarehouseID, &d.WarehouseName, &d.DocType, &d.PriceType,
			&d.DocNumber, &d.Status, &d.Supplier, &d.Reference, &d.Notes,
			&d.LineCount, &d.TotalQty, &d.TotalAmt, &d.CreatedAt, &d.UpdatedAt, &d.PostedAt); err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, nil
}

func (s *Store) CreateDocument(ctx context.Context, accountID, userID, warehouseID int64, docType, priceType, supplier, reference, notes string) (*models.Document, error) {
	prefix := "PO"
	if docType == "goods_in" {
		prefix = "GI"
	}
	if priceType != models.PriceTypeSales && priceType != models.PriceTypeCost {
		priceType = models.PriceTypeCost
	}
	if warehouseID <= 0 {
		if defWH, err := s.GetDefaultWarehouse(ctx, accountID); err == nil && defWH != nil {
			warehouseID = defWH.ID
		}
	}
	docNumber := fmt.Sprintf("%s-%s-%04d", prefix, time.Now().Format("20060102"), time.Now().UnixNano()%10000)

	var d models.Document
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO documents (account_id, warehouse_id, doc_type, price_type, doc_number, status, supplier, reference, notes, created_by)
		VALUES ($1, $2, $3, $4, $5, 'draft', $6, $7, $8, $9)
		RETURNING id, account_id, COALESCE(warehouse_id, 0), doc_type, price_type, doc_number, status, supplier, reference, notes, created_at, updated_at, posted_at
	`, accountID, warehouseID, docType, priceType, docNumber, strings.TrimSpace(supplier), strings.TrimSpace(reference), strings.TrimSpace(notes), userID).Scan(
		&d.ID, &d.AccountID, &d.WarehouseID, &d.DocType, &d.PriceType, &d.DocNumber, &d.Status, &d.Supplier, &d.Reference, &d.Notes, &d.CreatedAt, &d.UpdatedAt, &d.PostedAt,
	)
	return &d, err
}

func (s *Store) GetDocumentWithLines(ctx context.Context, accountID, docID int64) (*models.Document, error) {
	var d models.Document
	err := s.Pool.QueryRow(ctx, `
		SELECT d.id, d.account_id, COALESCE(d.warehouse_id, 0), COALESCE(w.name, ''), d.doc_type, d.price_type,
		       d.doc_number, d.status, d.supplier, d.reference, d.notes, d.created_at, d.updated_at, d.posted_at
		FROM documents d
		LEFT JOIN warehouses w ON w.id = d.warehouse_id
		WHERE d.id = $1 AND d.account_id = $2
	`, docID, accountID).Scan(&d.ID, &d.AccountID, &d.WarehouseID, &d.WarehouseName, &d.DocType, &d.PriceType,
		&d.DocNumber, &d.Status, &d.Supplier, &d.Reference, &d.Notes, &d.CreatedAt, &d.UpdatedAt, &d.PostedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	rows, err := s.Pool.Query(ctx, `
		SELECT l.id, l.document_id, l.product_id, p.product_id, p.barcode, p.name, p.unit, l.qty, l.unit_price::float8
		FROM document_lines l
		JOIN products p ON p.id = l.product_id
		WHERE l.document_id = $1
		ORDER BY l.updated_at DESC, l.id DESC
	`, d.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var l models.DocumentLine
		if err := rows.Scan(&l.ID, &l.DocumentID, &l.ProductPK, &l.ProductID, &l.Barcode, &l.Name, &l.Unit, &l.Qty, &l.UnitPrice); err != nil {
			return nil, err
		}
		l.LineTotal = l.Qty.Float() * l.UnitPrice
		d.Lines = append(d.Lines, l)
		d.LineCount++
		d.TotalQty += l.Qty
		d.TotalAmt += l.LineTotal
	}
	return &d, nil
}

func (s *Store) ScanProductIntoDocument(ctx context.Context, accountID, docID int64, code string, deltaQty models.Qty) (*models.Product, error) {
	if deltaQty <= 0 {
		deltaQty = models.WholeQty(1)
	}
	var status, priceType string
	var whID int64
	if err := s.Pool.QueryRow(ctx, `SELECT status, price_type, COALESCE(warehouse_id, 0) FROM documents WHERE id = $1 AND account_id = $2`, docID, accountID).Scan(&status, &priceType, &whID); err != nil {
		return nil, err
	}
	if status != "draft" {
		return nil, fmt.Errorf("document is %s and cannot be modified", status)
	}

	prod, err := s.LookupProductByCode(ctx, accountID, code, whID)
	if err != nil {
		return nil, err
	}
	if prod == nil {
		return nil, nil
	}

	deltaQty = deltaQty.Times(prod.PackQty)

	unitPrice := prod.CostPrice
	if priceType == models.PriceTypeSales {
		unitPrice = prod.SellPrice
	}

	_, err = s.Pool.Exec(ctx, `
		INSERT INTO document_lines (document_id, product_id, qty, unit_price, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (document_id, product_id)
		DO UPDATE SET qty = document_lines.qty + EXCLUDED.qty, updated_at = NOW()
	`, docID, prod.ID, deltaQty, unitPrice)
	if err != nil {
		return nil, err
	}
	_, _ = s.Pool.Exec(ctx, `UPDATE documents SET updated_at = NOW() WHERE id = $1`, docID)
	return prod, nil
}

func (s *Store) UpdateDocumentLineQty(ctx context.Context, accountID, docID, lineID int64, qty models.Qty) error {
	if qty <= 0 {
		_, err := s.Pool.Exec(ctx, `
			DELETE FROM document_lines l
			USING documents d
			WHERE l.id = $1 AND l.document_id = $2 AND d.id = l.document_id AND d.account_id = $3 AND d.status = 'draft'
		`, lineID, docID, accountID)
		return err
	}
	_, err := s.Pool.Exec(ctx, `
		UPDATE document_lines l
		SET qty = $4, updated_at = NOW()
		FROM documents d
		WHERE l.id = $1 AND l.document_id = $2 AND d.id = l.document_id AND d.account_id = $3 AND d.status = 'draft'
	`, lineID, docID, accountID, qty)
	return err
}

func (s *Store) SubmitPurchaseOrder(ctx context.Context, accountID, docID int64) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE documents
		SET status = 'submitted', updated_at = NOW(), posted_at = NOW()
		WHERE id = $1 AND account_id = $2 AND doc_type = 'purchase_order' AND status = 'draft'
	`, docID, accountID)
	return err
}

// PostGoodsIn atomically increments warehouse_stock for the document's warehouse and recalculates products.stock_qty.
func (s *Store) PostGoodsIn(ctx context.Context, accountID, docID int64) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var status string
	var warehouseID int64
	err = tx.QueryRow(ctx, `
		SELECT status, COALESCE(warehouse_id, 0) FROM documents
		WHERE id = $1 AND account_id = $2 AND doc_type = 'goods_in'
		FOR UPDATE
	`, docID, accountID).Scan(&status, &warehouseID)
	if err != nil {
		return err
	}
	if status != "draft" {
		return fmt.Errorf("goods in document is already %s", status)
	}
	if warehouseID <= 0 {
		_ = tx.QueryRow(ctx, `SELECT id FROM warehouses WHERE account_id = $1 ORDER BY is_default DESC, id ASC LIMIT 1`, accountID).Scan(&warehouseID)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO warehouse_stock (warehouse_id, product_id, stock_qty, updated_at)
		SELECT $1, l.product_id, l.qty, NOW()
		FROM document_lines l
		WHERE l.document_id = $2
		ON CONFLICT (warehouse_id, product_id)
		DO UPDATE SET stock_qty = warehouse_stock.stock_qty + EXCLUDED.stock_qty, updated_at = NOW()
	`, warehouseID, docID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `
		UPDATE products p
		SET stock_qty = COALESCE((SELECT SUM(ws.stock_qty) FROM warehouse_stock ws WHERE ws.product_id = p.id), 0),
		    updated_at = NOW()
		FROM document_lines l
		WHERE l.document_id = $1 AND l.product_id = p.id AND p.account_id = $2
	`, docID, accountID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `
		UPDATE documents
		SET status = 'posted', updated_at = NOW(), posted_at = NOW()
		WHERE id = $1 AND account_id = $2
	`, docID, accountID)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// --- Inventory Counting ---

func (s *Store) ListInventoryCounts(ctx context.Context, accountID int64, warehouseIDs []int64) ([]models.InventoryCount, error) {
	var rows pgx.Rows
	var err error
	if len(warehouseIDs) > 0 {
		rows, err = s.Pool.Query(ctx, `
			SELECT c.id, c.account_id, COALESCE(c.warehouse_id, 0), COALESCE(w.name, ''), c.count_number, c.location, c.status, c.notes,
			       COUNT(l.id)::int AS line_count,
			       COALESCE(SUM(l.counted_qty), 0) AS total_counted,
			       COALESCE(SUM(l.counted_qty - l.system_qty), 0) AS total_variance,
			       c.created_at, c.updated_at, c.applied_at
			FROM inventory_counts c
			LEFT JOIN warehouses w ON w.id = c.warehouse_id
			LEFT JOIN inventory_count_lines l ON l.count_id = c.id
			WHERE c.account_id = $1 AND c.warehouse_id = ANY($2)
			GROUP BY c.id, w.name
			ORDER BY c.created_at DESC
		`, accountID, warehouseIDs)
	} else {
		rows, err = s.Pool.Query(ctx, `
			SELECT c.id, c.account_id, COALESCE(c.warehouse_id, 0), COALESCE(w.name, ''), c.count_number, c.location, c.status, c.notes,
			       COUNT(l.id)::int AS line_count,
			       COALESCE(SUM(l.counted_qty), 0) AS total_counted,
			       COALESCE(SUM(l.counted_qty - l.system_qty), 0) AS total_variance,
			       c.created_at, c.updated_at, c.applied_at
			FROM inventory_counts c
			LEFT JOIN warehouses w ON w.id = c.warehouse_id
			LEFT JOIN inventory_count_lines l ON l.count_id = c.id
			WHERE c.account_id = $1
			GROUP BY c.id, w.name
			ORDER BY c.created_at DESC
		`, accountID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var counts []models.InventoryCount
	for rows.Next() {
		var c models.InventoryCount
		if err := rows.Scan(&c.ID, &c.AccountID, &c.WarehouseID, &c.WarehouseName, &c.CountNumber, &c.Location, &c.Status, &c.Notes,
			&c.LineCount, &c.TotalCounted, &c.TotalVariance, &c.CreatedAt, &c.UpdatedAt, &c.AppliedAt); err != nil {
			return nil, err
		}
		counts = append(counts, c)
	}
	return counts, nil
}

func (s *Store) CreateInventoryCount(ctx context.Context, accountID, userID, warehouseID int64, location, notes string) (*models.InventoryCount, error) {
	if strings.TrimSpace(location) == "" {
		location = "General Zone"
	}
	if warehouseID <= 0 {
		if defWH, err := s.GetDefaultWarehouse(ctx, accountID); err == nil && defWH != nil {
			warehouseID = defWH.ID
		}
	}
	num := fmt.Sprintf("CNT-%s-%04d", time.Now().Format("20060102"), time.Now().UnixNano()%10000)
	var c models.InventoryCount
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO inventory_counts (account_id, warehouse_id, count_number, location, status, notes, created_by)
		VALUES ($1, $2, $3, $4, 'open', $5, $6)
		RETURNING id, account_id, COALESCE(warehouse_id, 0), count_number, location, status, notes, created_at, updated_at, applied_at
	`, accountID, warehouseID, num, strings.TrimSpace(location), strings.TrimSpace(notes), userID).Scan(
		&c.ID, &c.AccountID, &c.WarehouseID, &c.CountNumber, &c.Location, &c.Status, &c.Notes, &c.CreatedAt, &c.UpdatedAt, &c.AppliedAt,
	)
	return &c, err
}

func (s *Store) GetInventoryCountWithLines(ctx context.Context, accountID, countID int64) (*models.InventoryCount, error) {
	var c models.InventoryCount
	err := s.Pool.QueryRow(ctx, `
		SELECT c.id, c.account_id, COALESCE(c.warehouse_id, 0), COALESCE(w.name, ''), c.count_number, c.location, c.status, c.notes, c.created_at, c.updated_at, c.applied_at
		FROM inventory_counts c
		LEFT JOIN warehouses w ON w.id = c.warehouse_id
		WHERE c.id = $1 AND c.account_id = $2
	`, countID, accountID).Scan(&c.ID, &c.AccountID, &c.WarehouseID, &c.WarehouseName, &c.CountNumber, &c.Location, &c.Status, &c.Notes, &c.CreatedAt, &c.UpdatedAt, &c.AppliedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	rows, err := s.Pool.Query(ctx, `
		SELECT l.id, l.count_id, l.product_id, p.product_id, p.barcode, p.name, p.unit, l.system_qty, l.counted_qty
		FROM inventory_count_lines l
		JOIN products p ON p.id = l.product_id
		WHERE l.count_id = $1
		ORDER BY l.updated_at DESC, l.id DESC
	`, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var l models.InventoryCountLine
		if err := rows.Scan(&l.ID, &l.CountID, &l.ProductPK, &l.ProductID, &l.Barcode, &l.Name, &l.Unit, &l.SystemQty, &l.CountedQty); err != nil {
			return nil, err
		}
		l.Variance = l.CountedQty - l.SystemQty
		c.Lines = append(c.Lines, l)
		c.LineCount++
		c.TotalCounted += l.CountedQty
		c.TotalVariance += l.Variance
	}
	return &c, nil
}

func (s *Store) ScanProductIntoCount(ctx context.Context, accountID, countID int64, code string, deltaQty models.Qty) (*models.Product, error) {
	if deltaQty <= 0 {
		deltaQty = models.WholeQty(1)
	}
	var status string
	var whID int64
	if err := s.Pool.QueryRow(ctx, `SELECT status, COALESCE(warehouse_id, 0) FROM inventory_counts WHERE id = $1 AND account_id = $2`, countID, accountID).Scan(&status, &whID); err != nil {
		return nil, err
	}
	if status != "open" {
		return nil, fmt.Errorf("inventory count is %s and cannot be modified", status)
	}

	prod, err := s.LookupProductByCode(ctx, accountID, code, whID)
	if err != nil {
		return nil, err
	}
	if prod == nil {
		return nil, nil
	}

	deltaQty = deltaQty.Times(prod.PackQty)

	systemQty := prod.WarehouseStock
	if whID <= 0 {
		systemQty = prod.StockQty
	}

	_, err = s.Pool.Exec(ctx, `
		INSERT INTO inventory_count_lines (count_id, product_id, system_qty, counted_qty, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (count_id, product_id)
		DO UPDATE SET counted_qty = inventory_count_lines.counted_qty + EXCLUDED.counted_qty, updated_at = NOW()
	`, countID, prod.ID, systemQty, deltaQty)
	if err != nil {
		return nil, err
	}
	_, _ = s.Pool.Exec(ctx, `UPDATE inventory_counts SET updated_at = NOW() WHERE id = $1`, countID)
	return prod, nil
}

func (s *Store) SetCountLineQty(ctx context.Context, accountID, countID, lineID int64, qty models.Qty) error {
	if qty < 0 {
		_, err := s.Pool.Exec(ctx, `
			DELETE FROM inventory_count_lines l
			USING inventory_counts c
			WHERE l.id = $1 AND l.count_id = $2 AND c.id = l.count_id AND c.account_id = $3 AND c.status = 'open'
		`, lineID, countID, accountID)
		return err
	}
	_, err := s.Pool.Exec(ctx, `
		UPDATE inventory_count_lines l
		SET counted_qty = $4, updated_at = NOW()
		FROM inventory_counts c
		WHERE l.id = $1 AND l.count_id = $2 AND c.id = l.count_id AND c.account_id = $3 AND c.status = 'open'
	`, lineID, countID, accountID, qty)
	return err
}

// ApplyInventoryCount sets warehouse_stock.stock_qty to counted_qty for the count's warehouse, recomputes products.stock_qty, and closes the session.
func (s *Store) ApplyInventoryCount(ctx context.Context, accountID, countID int64) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var status string
	var warehouseID int64
	err = tx.QueryRow(ctx, `
		SELECT status, COALESCE(warehouse_id, 0) FROM inventory_counts
		WHERE id = $1 AND account_id = $2
		FOR UPDATE
	`, countID, accountID).Scan(&status, &warehouseID)
	if err != nil {
		return err
	}
	if status != "open" {
		return fmt.Errorf("inventory count is already %s", status)
	}
	if warehouseID <= 0 {
		_ = tx.QueryRow(ctx, `SELECT id FROM warehouses WHERE account_id = $1 ORDER BY is_default DESC, id ASC LIMIT 1`, accountID).Scan(&warehouseID)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO warehouse_stock (warehouse_id, product_id, stock_qty, updated_at)
		SELECT $1, l.product_id, l.counted_qty, NOW()
		FROM inventory_count_lines l
		WHERE l.count_id = $2
		ON CONFLICT (warehouse_id, product_id)
		DO UPDATE SET stock_qty = EXCLUDED.stock_qty, updated_at = NOW()
	`, warehouseID, countID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `
		UPDATE products p
		SET stock_qty = COALESCE((SELECT SUM(ws.stock_qty) FROM warehouse_stock ws WHERE ws.product_id = p.id), 0),
		    updated_at = NOW()
		FROM inventory_count_lines l
		WHERE l.count_id = $1 AND l.product_id = p.id AND p.account_id = $2
	`, countID, accountID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `
		UPDATE inventory_counts
		SET status = 'applied', updated_at = NOW(), applied_at = NOW()
		WHERE id = $1 AND account_id = $2
	`, countID, accountID)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// ListProductsForPWASync returns tenant products with per-warehouse stock for
// the caller's allowed warehouses. When since is non-nil, only products
// updated at or after since are returned (incremental delta sync).
func (s *Store) ListProductsForPWASync(ctx context.Context, accountID int64, warehouseIDs []int64, since *time.Time) ([]models.PWASyncProduct, error) {
	var rows pgx.Rows
	var err error
	if since != nil {
		rows, err = s.Pool.Query(ctx, `
			SELECT id, product_id, barcode, name, category, size, color, unit,
			       cost_price::float8, sell_price::float8, stock_qty, min_stock, updated_at
			FROM products
			WHERE account_id = $1 AND updated_at >= $2
			ORDER BY updated_at ASC, id ASC
		`, accountID, *since)
	} else {
		rows, err = s.Pool.Query(ctx, `
			SELECT id, product_id, barcode, name, category, size, color, unit,
			       cost_price::float8, sell_price::float8, stock_qty, min_stock, updated_at
			FROM products
			WHERE account_id = $1
			ORDER BY id ASC
		`, accountID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]models.PWASyncProduct, 0)
	indexByID := make(map[int64]int)
	productIDs := make([]int64, 0)

	for rows.Next() {
		var p models.PWASyncProduct
		var cost, sell float64
		var stock models.Qty
		if err := rows.Scan(&p.ID, &p.ProductID, &p.Barcode, &p.Name, &p.Category, &p.Size, &p.Color, &p.Unit,
			&cost, &sell, &stock, &p.MinStock, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.CostPrice = &cost
		p.SellPrice = &sell
		p.StockQty = &stock
		p.WarehouseStocks = make(map[int64]models.Qty)
		indexByID[p.ID] = len(list)
		productIDs = append(productIDs, p.ID)
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(productIDs) == 0 {
		return list, nil
	}

	barcodes, err := s.ListProductBarcodes(ctx, accountID, productIDs)
	if err != nil {
		return nil, err
	}
	for prodID, extra := range barcodes {
		list[indexByID[prodID]].Barcodes = extra
	}

	if len(warehouseIDs) == 0 {
		return list, nil
	}

	wsRows, err := s.Pool.Query(ctx, `
		SELECT product_id, warehouse_id, stock_qty
		FROM warehouse_stock
		WHERE product_id = ANY($1) AND warehouse_id = ANY($2)
	`, productIDs, warehouseIDs)
	if err != nil {
		return nil, err
	}
	defer wsRows.Close()

	for wsRows.Next() {
		var prodID, whID int64
		var qty models.Qty
		if err := wsRows.Scan(&prodID, &whID, &qty); err != nil {
			return nil, err
		}
		if idx, ok := indexByID[prodID]; ok {
			list[idx].WarehouseStocks[whID] = qty
		}
	}
	return list, wsRows.Err()
}

// ClaimPWASyncEvent atomically records an idempotency key for an account.
// Returns true if newly claimed, or false if the event was already processed.
func (s *Store) ClaimPWASyncEvent(ctx context.Context, accountID int64, idempotencyKey, actionType string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `
		INSERT INTO pwa_sync_events (account_id, idempotency_key, action_type)
		VALUES ($1, $2, $3)
		ON CONFLICT (account_id, idempotency_key) DO NOTHING
	`, accountID, idempotencyKey, actionType)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ReleasePWASyncEvent removes a claimed idempotency key when an event fails
// before mutating inventory state so the client may fix or retry it later.
func (s *Store) ReleasePWASyncEvent(ctx context.Context, accountID int64, idempotencyKey string) {
	_, _ = s.Pool.Exec(ctx, `
		DELETE FROM pwa_sync_events
		WHERE account_id = $1 AND idempotency_key = $2
	`, accountID, idempotencyKey)
}
