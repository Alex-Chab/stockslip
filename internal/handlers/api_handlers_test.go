package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"inventory-saas/internal/config"
	"inventory-saas/internal/db"
	"inventory-saas/internal/models"
)

func TestGenerateAndHashAPIKey(t *testing.T) {
	raw1, prefix1, hash1, err := db.GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey failed: %v", err)
	}
	if !strings.HasPrefix(raw1, "ss_live_") {
		t.Fatalf("expected ss_live_ prefix, got %q", raw1)
	}
	if len(raw1) != len("ss_live_")+64 {
		t.Fatalf("expected length %d, got %d", len("ss_live_")+64, len(raw1))
	}
	if prefix1 != raw1[:16] {
		t.Fatalf("expected prefix %q, got %q", raw1[:16], prefix1)
	}
	if len(hash1) != 64 {
		t.Fatalf("expected 64-char SHA-256 hex hash, got len %d", len(hash1))
	}
	if db.HashAPIKey(raw1) != hash1 {
		t.Fatalf("HashAPIKey mismatch")
	}
	if db.HashAPIKey("  "+raw1+"\n") != hash1 {
		t.Fatalf("HashAPIKey should trim surrounding whitespace")
	}

	raw2, _, hash2, err := db.GenerateAPIKey()
	if err != nil {
		t.Fatalf("second GenerateAPIKey failed: %v", err)
	}
	if raw1 == raw2 || hash1 == hash2 {
		t.Fatal("expected unique keys on consecutive generations")
	}
}

func TestBearerAuthRejectsMissingAndInvalidTokens(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	mux := http.NewServeMux()
	srv.registerAPIRoutes(mux)

	cases := []struct {
		name   string
		header string
	}{
		{"missing header", ""},
		{"basic scheme", "Basic dXNlcjpwYXNz"},
		{"empty bearer", "Bearer   "},
		{"invalid token", "Bearer ss_live_invalidtoken123"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d (body: %s)", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
				t.Fatalf("expected WWW-Authenticate Bearer header, got %q", got)
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("expected JSON error body, got %q: %v", rec.Body.String(), err)
			}
			if body["error"] == "" {
				t.Fatal("expected non-empty error field")
			}
		})
	}
}

func TestBearerAuthOAuthFallbackAndRoleEnforcement(t *testing.T) {
	prev := oauthBearerValidator
	defer func() { oauthBearerValidator = prev }()

	RegisterOAuthBearerValidator(func(ctx context.Context, s *Server, token string) (*models.BearerIdentity, error) {
		if token == "oauth_std_read" {
			return &models.BearerIdentity{
				UserID:    2,
				AccountID: 1,
				Account:   &models.Account{ID: 1, Slug: "demo-store", Role: models.RoleStandard, WarehouseID: 10},
				User:      &models.User{ID: 2, Email: "clerk@demo.local"},
				AllowedWarehouses: []models.Warehouse{
					{ID: 10, AccountID: 1, Code: "WH-MAIN", Name: "Main Warehouse"},
				},
				Perms:      models.ScannerPermissions{CanPriceCheck: true, ShowSalesPrice: true},
				Scopes:     []string{"read"},
				AuthMethod: "oauth",
			}, nil
		}
		return nil, errInvalidBearer
	})

	srv := NewServer(nil, config.Config{})
	mux := http.NewServeMux()
	srv.registerAPIRoutes(mux)

	// 1. Standard user with read-only scope blocked from admin-only GET /api/v1/users -> 403
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	req.Header.Set("Authorization", "Bearer oauth_std_read")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for standard user on /api/v1/users, got %d", rec.Code)
	}

	// 2. Read-only token blocked from write endpoint POST /api/v1/batches -> 403
	req = httptest.NewRequest(http.MethodPost, "/api/v1/batches", strings.NewReader(`{"doc_type":"purchase_order"}`))
	req.Header.Set("Authorization", "Bearer oauth_std_read")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for read-only token on POST /api/v1/batches, got %d", rec.Code)
	}

	// 3. Standard user can list their own allowed warehouses without hitting DB
	req = httptest.NewRequest(http.MethodGet, "/api/v1/warehouses", nil)
	req.Header.Set("Authorization", "Bearer oauth_std_read")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for standard user on GET /api/v1/warehouses, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "WH-MAIN") {
		t.Fatalf("expected WH-MAIN in response, got %s", rec.Body.String())
	}
}

func TestAPIRoutesRegistered(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	mux := http.NewServeMux()
	srv.registerAPIRoutes(mux)

	routes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/batches"},
		{http.MethodPost, "/api/v1/batches"},
		{http.MethodGet, "/api/v1/batches/42"},
		{http.MethodPost, "/api/v1/batches/42/scan"},
		{http.MethodPut, "/api/v1/batches/42/lines/7"},
		{http.MethodPost, "/api/v1/batches/42/submit"},
		{http.MethodPost, "/api/v1/batches/42/post"},
		{http.MethodGet, "/api/v1/counts"},
		{http.MethodPost, "/api/v1/counts"},
		{http.MethodGet, "/api/v1/counts/11"},
		{http.MethodPost, "/api/v1/counts/11/scan"},
		{http.MethodPut, "/api/v1/counts/11/lines/3"},
		{http.MethodPost, "/api/v1/counts/11/apply"},
		{http.MethodGet, "/api/v1/products"},
		{http.MethodPost, "/api/v1/products"},
		{http.MethodGet, "/api/v1/products/lookup?code=SKU-1001"},
		{http.MethodPut, "/api/v1/products/5"},
		{http.MethodDelete, "/api/v1/products/5"},
		{http.MethodGet, "/api/v1/products/5/prices"},
		{http.MethodPut, "/api/v1/products/5/prices/sales"},
		{http.MethodGet, "/api/v1/warehouses"},
		{http.MethodPost, "/api/v1/warehouses"},
		{http.MethodPut, "/api/v1/warehouses/1"},
		{http.MethodDelete, "/api/v1/warehouses/1"},
		{http.MethodGet, "/api/v1/suppliers"},
		{http.MethodPost, "/api/v1/suppliers"},
		{http.MethodPut, "/api/v1/suppliers/1"},
		{http.MethodDelete, "/api/v1/suppliers/1"},
		{http.MethodGet, "/api/v1/users"},
		{http.MethodPost, "/api/v1/users"},
		{http.MethodPut, "/api/v1/users/2"},
		{http.MethodDelete, "/api/v1/users/2"},
		{http.MethodGet, "/api/v1/user-groups"},
		{http.MethodPost, "/api/v1/user-groups"},
		{http.MethodPut, "/api/v1/user-groups/1"},
		{http.MethodDelete, "/api/v1/user-groups/1"},
	}

	for _, rt := range routes {
		req := httptest.NewRequest(rt.method, rt.path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		// Every registered route should reach auth middleware and return 401 (never 404 or 405).
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("route %s %s expected 401 (registered & auth-protected), got %d", rt.method, rt.path, rec.Code)
		}
	}
}

func TestAPIKeysPanelCardRenders(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	now := time.Now()
	rec := httptest.NewRecorder()
	srv.renderAPIKeysCard(rec, apiKeysCardData{
		Account: &models.Account{ID: 1, Slug: "demo-store", Name: "Demo Store"},
		NewKey:  "ss_live_abcdef1234567890",
		Keys: []models.APIKey{
			{
				ID:        1,
				Name:      "ERP Sync",
				UserEmail: "admin@demo.local",
				KeyPrefix: "ss_live_abcdef12",
				Scopes:    "read write",
				LastUsedAt: &now,
				CreatedAt: now,
			},
			{
				ID:        2,
				Name:      "Old Script",
				KeyPrefix: "ss_live_00001111",
				Scopes:    "read",
				RevokedAt: &now,
				CreatedAt: now,
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"ss_live_abcdef1234567890", "ERP Sync", "Active", "Revoked", "/a/demo-store/panel/settings/api-keys/1/revoke"} {
		if !strings.Contains(body, want) {
			t.Errorf("expected rendered API keys card to contain %q", want)
		}
	}
}
