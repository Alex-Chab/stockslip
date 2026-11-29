package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"inventory-saas/internal/models"
)

// --- OAuth 2.1 Clients ---

func (s *Store) UpsertOAuthClient(ctx context.Context, c models.OAuthClient) (*models.OAuthClient, error) {
	if len(c.RedirectURIs) == 0 {
		c.RedirectURIs = []string{}
	}
	if len(c.GrantTypes) == 0 {
		c.GrantTypes = []string{"authorization_code", "refresh_token"}
	}
	if len(c.ResponseTypes) == 0 {
		c.ResponseTypes = []string{"code"}
	}
	if strings.TrimSpace(c.TokenEndpointAuthMethod) == "" {
		c.TokenEndpointAuthMethod = "none"
	}

	redirJSON, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return nil, err
	}
	grantsJSON, err := json.Marshal(c.GrantTypes)
	if err != nil {
		return nil, err
	}
	respJSON, err := json.Marshal(c.ResponseTypes)
	if err != nil {
		return nil, err
	}

	var out models.OAuthClient
	var rBytes, gBytes, rtBytes []byte
	err = s.Pool.QueryRow(ctx, `
		INSERT INTO oauth_clients (
			client_id, client_name, redirect_uris, grant_types, response_types,
			token_endpoint_auth_method, is_cimd
		)
		VALUES ($1, $2, $3::jsonb, $4::jsonb, $5::jsonb, $6, $7)
		ON CONFLICT (client_id) DO UPDATE SET
			client_name = CASE WHEN EXCLUDED.client_name <> '' THEN EXCLUDED.client_name ELSE oauth_clients.client_name END,
			redirect_uris = EXCLUDED.redirect_uris,
			grant_types = EXCLUDED.grant_types,
			response_types = EXCLUDED.response_types,
			token_endpoint_auth_method = EXCLUDED.token_endpoint_auth_method,
			is_cimd = EXCLUDED.is_cimd
		RETURNING client_id, client_name, redirect_uris, grant_types, response_types,
		          token_endpoint_auth_method, is_cimd, created_at
	`, strings.TrimSpace(c.ClientID), strings.TrimSpace(c.ClientName), string(redirJSON),
		string(grantsJSON), string(respJSON), c.TokenEndpointAuthMethod, c.IsCIMD).Scan(
		&out.ClientID, &out.ClientName, &rBytes, &gBytes, &rtBytes,
		&out.TokenEndpointAuthMethod, &out.IsCIMD, &out.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rBytes, &out.RedirectURIs)
	_ = json.Unmarshal(gBytes, &out.GrantTypes)
	_ = json.Unmarshal(rtBytes, &out.ResponseTypes)
	return &out, nil
}

func (s *Store) GetOAuthClient(ctx context.Context, clientID string) (*models.OAuthClient, error) {
	var out models.OAuthClient
	var rBytes, gBytes, rtBytes []byte
	err := s.Pool.QueryRow(ctx, `
		SELECT client_id, client_name, redirect_uris, grant_types, response_types,
		       token_endpoint_auth_method, is_cimd, created_at
		FROM oauth_clients
		WHERE client_id = $1
	`, strings.TrimSpace(clientID)).Scan(
		&out.ClientID, &out.ClientName, &rBytes, &gBytes, &rtBytes,
		&out.TokenEndpointAuthMethod, &out.IsCIMD, &out.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rBytes, &out.RedirectURIs)
	_ = json.Unmarshal(gBytes, &out.GrantTypes)
	_ = json.Unmarshal(rtBytes, &out.ResponseTypes)
	return &out, nil
}

// --- OAuth 2.1 Authorization Codes ---

func (s *Store) CreateOAuthAuthCode(ctx context.Context, code models.OAuthAuthCode) error {
	if strings.TrimSpace(code.CodeChallengeMethod) == "" {
		code.CodeChallengeMethod = "S256"
	}
	if strings.TrimSpace(code.Scope) == "" {
		code.Scope = "mcp:tools"
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO oauth_auth_codes (
			code_hash, client_id, user_id, account_id, redirect_uri,
			code_challenge, code_challenge_method, resource, scope, expires_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, code.CodeHash, code.ClientID, code.UserID, code.AccountID, code.RedirectURI,
		code.CodeChallenge, code.CodeChallengeMethod, code.Resource, code.Scope, code.ExpiresAt)
	return err
}

// ConsumeOAuthAuthCode atomically marks an unexpired, unconsumed auth code as
// consumed and returns it. Returns (nil, nil) if not found, expired, or already used.
func (s *Store) ConsumeOAuthAuthCode(ctx context.Context, codeHash string) (*models.OAuthAuthCode, error) {
	var out models.OAuthAuthCode
	err := s.Pool.QueryRow(ctx, `
		UPDATE oauth_auth_codes
		SET consumed_at = NOW()
		WHERE code_hash = $1 AND consumed_at IS NULL AND expires_at > NOW()
		RETURNING code_hash, client_id, user_id, account_id, redirect_uri,
		          code_challenge, code_challenge_method, resource, scope,
		          expires_at, consumed_at, created_at
	`, codeHash).Scan(
		&out.CodeHash, &out.ClientID, &out.UserID, &out.AccountID, &out.RedirectURI,
		&out.CodeChallenge, &out.CodeChallengeMethod, &out.Resource, &out.Scope,
		&out.ExpiresAt, &out.ConsumedAt, &out.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// --- OAuth 2.1 Tokens ---

func (s *Store) CreateOAuthToken(ctx context.Context, tok models.OAuthToken) (*models.OAuthToken, error) {
	var refreshPtr *string
	if strings.TrimSpace(tok.RefreshTokenHash) != "" {
		v := tok.RefreshTokenHash
		refreshPtr = &v
	}
	var out models.OAuthToken
	var outRefresh *string
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO oauth_tokens (
			access_token_hash, refresh_token_hash, client_id, user_id, account_id,
			resource, scope, expires_at, refresh_expires_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id, access_token_hash, refresh_token_hash, client_id, user_id, account_id,
		          resource, scope, expires_at, refresh_expires_at, revoked_at, created_at
	`, tok.AccessTokenHash, refreshPtr, tok.ClientID, tok.UserID, tok.AccountID,
		tok.Resource, tok.Scope, tok.ExpiresAt, tok.RefreshExpiresAt).Scan(
		&out.ID, &out.AccessTokenHash, &outRefresh, &out.ClientID, &out.UserID, &out.AccountID,
		&out.Resource, &out.Scope, &out.ExpiresAt, &out.RefreshExpiresAt, &out.RevokedAt, &out.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	if outRefresh != nil {
		out.RefreshTokenHash = *outRefresh
	}
	return &out, nil
}

func (s *Store) GetOAuthTokenByAccessHash(ctx context.Context, accessHash string) (*models.OAuthToken, error) {
	var out models.OAuthToken
	var outRefresh *string
	err := s.Pool.QueryRow(ctx, `
		SELECT id, access_token_hash, refresh_token_hash, client_id, user_id, account_id,
		       resource, scope, expires_at, refresh_expires_at, revoked_at, created_at
		FROM oauth_tokens
		WHERE access_token_hash = $1 AND revoked_at IS NULL AND expires_at > NOW()
	`, accessHash).Scan(
		&out.ID, &out.AccessTokenHash, &outRefresh, &out.ClientID, &out.UserID, &out.AccountID,
		&out.Resource, &out.Scope, &out.ExpiresAt, &out.RefreshExpiresAt, &out.RevokedAt, &out.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if outRefresh != nil {
		out.RefreshTokenHash = *outRefresh
	}
	return &out, nil
}

// RotateOAuthRefreshToken atomically revokes the old refresh token and issues a
// replacement access/refresh token pair. If clientID is non-empty, it must match.
func (s *Store) RotateOAuthRefreshToken(
	ctx context.Context,
	oldRefreshHash, clientID, newAccessHash, newRefreshHash string,
	newExpiresAt, newRefreshExpiresAt time.Time,
) (*models.OAuthToken, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var prev models.OAuthToken
	err = tx.QueryRow(ctx, `
		SELECT id, client_id, user_id, account_id, resource, scope, refresh_expires_at, revoked_at
		FROM oauth_tokens
		WHERE refresh_token_hash = $1
		FOR UPDATE
	`, oldRefreshHash).Scan(
		&prev.ID, &prev.ClientID, &prev.UserID, &prev.AccountID,
		&prev.Resource, &prev.Scope, &prev.RefreshExpiresAt, &prev.RevokedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if prev.RevokedAt != nil {
		return nil, nil
	}
	if prev.RefreshExpiresAt != nil && time.Now().After(*prev.RefreshExpiresAt) {
		return nil, nil
	}
	if strings.TrimSpace(clientID) != "" && prev.ClientID != strings.TrimSpace(clientID) {
		return nil, fmt.Errorf("client_id mismatch")
	}

	if _, err := tx.Exec(ctx, `UPDATE oauth_tokens SET revoked_at = NOW() WHERE id = $1`, prev.ID); err != nil {
		return nil, err
	}

	var out models.OAuthToken
	var outRefresh *string
	err = tx.QueryRow(ctx, `
		INSERT INTO oauth_tokens (
			access_token_hash, refresh_token_hash, client_id, user_id, account_id,
			resource, scope, expires_at, refresh_expires_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id, access_token_hash, refresh_token_hash, client_id, user_id, account_id,
		          resource, scope, expires_at, refresh_expires_at, revoked_at, created_at
	`, newAccessHash, newRefreshHash, prev.ClientID, prev.UserID, prev.AccountID,
		prev.Resource, prev.Scope, newExpiresAt, newRefreshExpiresAt).Scan(
		&out.ID, &out.AccessTokenHash, &outRefresh, &out.ClientID, &out.UserID, &out.AccountID,
		&out.Resource, &out.Scope, &out.ExpiresAt, &out.RefreshExpiresAt, &out.RevokedAt, &out.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	if outRefresh != nil {
		out.RefreshTokenHash = *outRefresh
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) RevokeOAuthTokenByHash(ctx context.Context, tokenHash string) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE oauth_tokens
		SET revoked_at = NOW()
		WHERE (access_token_hash = $1 OR refresh_token_hash = $1) AND revoked_at IS NULL
	`, tokenHash)
	return err
}

// --- Identity & MCP Data Helpers (zero dependency on api_store.go) ---

func (s *Store) GetAccountMembershipByID(ctx context.Context, accountID, userID int64) (*models.Account, error) {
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
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Store) GetUserBasicByID(ctx context.Context, userID int64) (*models.User, error) {
	var u models.User
	err := s.Pool.QueryRow(ctx, `
		SELECT id, email, full_name, created_at
		FROM users
		WHERE id = $1
	`, userID).Scan(&u.ID, &u.Email, &u.FullName, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// LookupAPIKeyForMCP checks the api_keys table (if migrated) so static API keys
// (ss_live_...) also authenticate seamlessly against /mcp.
func (s *Store) LookupAPIKeyForMCP(ctx context.Context, keyHash string) (userID, accountID int64, scopes string, found bool, err error) {
	err = s.Pool.QueryRow(ctx, `
		SELECT user_id, account_id, scopes
		FROM api_keys
		WHERE key_hash = $1 AND revoked_at IS NULL
	`, keyHash).Scan(&userID, &accountID, &scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, "", false, nil
	}
	if err != nil {
		return 0, 0, "", false, err
	}
	_, _ = s.Pool.Exec(ctx, `UPDATE api_keys SET last_used_at = NOW() WHERE key_hash = $1`, keyHash)
	return userID, accountID, scopes, true, nil
}

// GetProductWarehouseStocks returns map[productID]map[warehouseID]stockQty for
// the specified products and allowed warehouses.
func (s *Store) GetProductWarehouseStocks(ctx context.Context, productIDs, warehouseIDs []int64) (map[int64]map[int64]models.Qty, error) {
	res := make(map[int64]map[int64]models.Qty)
	if len(productIDs) == 0 || len(warehouseIDs) == 0 {
		return res, nil
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT product_id, warehouse_id, stock_qty
		FROM warehouse_stock
		WHERE product_id = ANY($1) AND warehouse_id = ANY($2)
	`, productIDs, warehouseIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var pid, wid int64
		var qty models.Qty
		if err := rows.Scan(&pid, &wid, &qty); err != nil {
			return nil, err
		}
		if res[pid] == nil {
			res[pid] = make(map[int64]models.Qty)
		}
		res[pid][wid] = qty
	}
	return res, rows.Err()
}

// MCPSupplierRow is a self-contained supplier representation used by MCP tools
// so mcp_handlers.go has zero compile dependency on api_store.go.
type MCPSupplierRow struct {
	ID        int64     `json:"id"`
	AccountID int64     `json:"account_id"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Email     string    `json:"email,omitempty"`
	Phone     string    `json:"phone,omitempty"`
	Address   string    `json:"address,omitempty"`
	Notes     string    `json:"notes,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Store) ListSuppliersForMCP(ctx context.Context, accountID int64, query string) ([]MCPSupplierRow, error) {
	q := strings.TrimSpace(query)
	var rows pgx.Rows
	var err error
	if q == "" {
		rows, err = s.Pool.Query(ctx, `
			SELECT id, account_id, code, name, email, phone, address, notes, created_at, updated_at
			FROM suppliers
			WHERE account_id = $1
			ORDER BY name ASC, code ASC
		`, accountID)
	} else {
		like := "%" + q + "%"
		rows, err = s.Pool.Query(ctx, `
			SELECT id, account_id, code, name, email, phone, address, notes, created_at, updated_at
			FROM suppliers
			WHERE account_id = $1 AND (code ILIKE $2 OR name ILIKE $2 OR email ILIKE $2)
			ORDER BY name ASC, code ASC
		`, accountID, like)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]MCPSupplierRow, 0)
	for rows.Next() {
		var r MCPSupplierRow
		if err := rows.Scan(&r.ID, &r.AccountID, &r.Code, &r.Name, &r.Email, &r.Phone, &r.Address, &r.Notes, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func (s *Store) CreateSupplierForMCP(ctx context.Context, accountID int64, code, name, email, phone, address, notes string) (*MCPSupplierRow, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	name = strings.TrimSpace(name)
	if code == "" || name == "" {
		return nil, fmt.Errorf("supplier code and name are required")
	}
	var r MCPSupplierRow
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO suppliers (account_id, code, name, email, phone, address, notes)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, account_id, code, name, email, phone, address, notes, created_at, updated_at
	`, accountID, code, name, strings.TrimSpace(email), strings.TrimSpace(phone), strings.TrimSpace(address), strings.TrimSpace(notes)).Scan(
		&r.ID, &r.AccountID, &r.Code, &r.Name, &r.Email, &r.Phone, &r.Address, &r.Notes, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}
