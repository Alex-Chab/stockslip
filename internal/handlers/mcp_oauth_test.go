package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"inventory-saas/internal/config"
	"inventory-saas/internal/models"
	"inventory-saas/internal/web"
)

func TestVerifyPKCES256(t *testing.T) {
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk" // 43 chars (RFC 7636 example)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	if !verifyPKCES256(verifier, challenge) {
		t.Fatal("expected valid PKCE S256 verifier to pass")
	}
	if verifyPKCES256(verifier+"x", challenge) {
		t.Fatal("expected mismatched verifier to fail")
	}
	if verifyPKCES256("too-short", challenge) {
		t.Fatal("expected verifier shorter than 43 chars to fail")
	}
	if verifyPKCES256(verifier, "") {
		t.Fatal("expected empty challenge to fail")
	}
}

func TestValidateOAuthRedirectURI(t *testing.T) {
	loopbackClient := &models.OAuthClient{
		ClientID:     "sp_cli_test",
		RedirectURIs: []string{"http://127.0.0.1:41234/callback", "http://localhost:8999/oauth/cb"},
	}

	cases := []struct {
		name   string
		client *models.OAuthClient
		uri    string
		want   bool
	}{
		{
			name:   "Claude Code loopback exact port",
			client: loopbackClient,
			uri:    "http://127.0.0.1:41234/callback",
			want:   true,
		},
		{
			name:   "Claude Code loopback different ephemeral port (RFC 8252)",
			client: loopbackClient,
			uri:    "http://127.0.0.1:59123/callback",
			want:   true,
		},
		{
			name:   "localhost different ephemeral port",
			client: loopbackClient,
			uri:    "http://localhost:55555/oauth/cb",
			want:   true,
		},
		{
			name:   "loopback wrong path rejected",
			client: loopbackClient,
			uri:    "http://127.0.0.1:59123/other",
			want:   false,
		},
		{
			name:   "Claude.ai official callback allowed",
			client: loopbackClient,
			uri:    "https://claude.ai/api/mcp/auth_callback",
			want:   true,
		},
		{
			name:   "ChatGPT official callback allowed",
			client: loopbackClient,
			uri:    "https://chatgpt.com/connector_platform_oauth_redirect",
			want:   true,
		},
		{
			name:   "Unregistered external HTTPS rejected",
			client: loopbackClient,
			uri:    "https://evil.example.com/steal",
			want:   false,
		},
		{
			name:   "Non-loopback HTTP rejected",
			client: &models.OAuthClient{RedirectURIs: []string{"http://example.com/cb"}},
			uri:    "http://example.com/cb",
			want:   false,
		},
		{
			name:   "Fragment in redirect URI rejected",
			client: loopbackClient,
			uri:    "http://127.0.0.1:41234/callback#frag",
			want:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := validateOAuthRedirectURI(tc.client, tc.uri)
			if got != tc.want {
				t.Fatalf("validateOAuthRedirectURI(%q) = %v, want %v", tc.uri, got, tc.want)
			}
		})
	}
}

func TestOAuthWellKnownMetadata(t *testing.T) {
	srv := NewServer(nil, config.Config{AppBaseURL: "https://inventory.example.com"})
	mux := http.NewServeMux()
	srv.registerOAuthRoutes(mux)

	t.Run("RFC 9728 Protected Resource Metadata", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://inventory.example.com/.well-known/oauth-protected-resource", nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if body["resource"] != "https://inventory.example.com/mcp" {
			t.Fatalf("resource = %v, want https://inventory.example.com/mcp", body["resource"])
		}
		servers, _ := body["authorization_servers"].([]any)
		if len(servers) != 1 || servers[0] != "https://inventory.example.com" {
			t.Fatalf("authorization_servers = %v", servers)
		}
	})

	t.Run("RFC 8414 Authorization Server Metadata", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://inventory.example.com/.well-known/oauth-authorization-server", nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		wantFields := map[string]string{
			"issuer":                 "https://inventory.example.com",
			"authorization_endpoint": "https://inventory.example.com/oauth/authorize",
			"token_endpoint":         "https://inventory.example.com/oauth/token",
			"registration_endpoint":  "https://inventory.example.com/oauth/register",
		}
		for k, want := range wantFields {
			if body[k] != want {
				t.Errorf("%s = %v, want %s", k, body[k], want)
			}
		}
		if body["authorization_response_iss_parameter_supported"] != true {
			t.Error("expected authorization_response_iss_parameter_supported = true")
		}
		if body["client_id_metadata_document_supported"] != true {
			t.Error("expected client_id_metadata_document_supported = true")
		}
	})
}

func TestMCPUnauthorizedWWWAuthenticateHeader(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	mux := http.NewServeMux()
	srv.registerMCPRoutes(mux)

	req := httptest.NewRequest(http.MethodPost, "https://app.stockslip.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	hdr := rec.Header().Get("WWW-Authenticate")
	wantSub := `Bearer resource_metadata="https://app.stockslip.test/.well-known/oauth-protected-resource", scope="mcp:tools"`
	if hdr != wantSub {
		t.Fatalf("WWW-Authenticate = %q, want %q", hdr, wantSub)
	}
}

func TestMCPInitializeAndToolsList(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	ident := &mcpIdentity{
		AuthMethod: "oauth",
		UserID:     1,
		AccountID:  10,
		User:       &models.User{ID: 1, Email: "clerk@demo.local", FullName: "Alex Clerk"},
		Account:    &models.Account{ID: 10, Slug: "demo-store", Name: "Demo Retail", Currency: "USD", Role: models.RoleStandard},
		AllowedWarehouses: []models.Warehouse{
			{ID: 100, Code: "WH-MAIN", Name: "Main Warehouse", IsDefault: true},
		},
		Perms: models.ScannerPermissions{
			GroupName:          "Floor Price Checkers",
			CanPriceCheck:      true,
			ShowSalesPrice:     true,
			ShowCostPrice:      false,
			ShowWarehouseStock: true,
		},
	}

	t.Run("initialize", func(t *testing.T) {
		resp := srv.dispatchMCPMethod(context.Background(), ident, jsonRPCRequest{
			JSONRPC: "2.0",
			ID:      json.RawMessage(`1`),
			Method:  "initialize",
		})
		if resp.Error != nil {
			t.Fatalf("unexpected error: %+v", resp.Error)
		}
		res, ok := resp.Result.(map[string]any)
		if !ok {
			t.Fatalf("unexpected result type: %T", resp.Result)
		}
		if res["protocolVersion"] != mcpProtocolVersions[0] {
			t.Fatalf("protocolVersion = %v, want %s", res["protocolVersion"], mcpProtocolVersions[0])
		}
	})

	t.Run("tools/list contains all 16 tools", func(t *testing.T) {
		resp := srv.dispatchMCPMethod(context.Background(), ident, jsonRPCRequest{
			JSONRPC: "2.0",
			ID:      json.RawMessage(`2`),
			Method:  "tools/list",
		})
		if resp.Error != nil {
			t.Fatalf("unexpected error: %+v", resp.Error)
		}
		res := resp.Result.(map[string]any)
		tools := res["tools"].([]mcpToolDefinition)
		if len(tools) != 16 {
			t.Fatalf("len(tools) = %d, want 16", len(tools))
		}
		names := map[string]mcpToolDefinition{}
		for _, td := range tools {
			names[td.Name] = td
		}
		required := []string{
			"get_store_context", "check_product_price_and_stock", "find_product_variants",
			"search_catalog", "get_warehouse_summary", "list_batches", "get_batch_details",
			"create_batch", "scan_batch_item", "submit_purchase_order", "post_goods_in",
			"apply_inventory_count", "create_product", "update_product_price",
			"list_suppliers", "create_supplier",
		}
		for _, rname := range required {
			if _, ok := names[rname]; !ok {
				t.Errorf("missing expected MCP tool %q", rname)
			}
		}
		if !names["post_goods_in"].Annotations.DestructiveHint {
			t.Error("expected post_goods_in to have destructiveHint=true")
		}
		if !names["apply_inventory_count"].Annotations.DestructiveHint {
			t.Error("expected apply_inventory_count to have destructiveHint=true")
		}
		if !names["find_product_variants"].Annotations.ReadOnlyHint {
			t.Error("expected find_product_variants to have readOnlyHint=true")
		}
	})

	t.Run("formatProductForMCP never leaks hidden cost_price", func(t *testing.T) {
		out := formatProductForMCP(models.Product{
			ID:        5,
			ProductID: "SKU-2001-NVY-L",
			Name:      "Cotton Crew T-Shirt",
			Size:      "L",
			Color:     "Navy",
			CostPrice: 7.50,
			SellPrice: 19.99,
			StockQty:  models.WholeQty(8),
		}, ident, 100, map[int64]models.Qty{100: models.WholeQty(5)})

		if _, leaked := out["cost_price"]; leaked {
			t.Fatal("cost_price must not be present when ShowCostPrice is false")
		}
		if out["sell_price"] != 19.99 {
			t.Fatalf("sell_price = %v, want 19.99", out["sell_price"])
		}
		if _, leaked := out["total_stock_qty"]; leaked {
			t.Fatal("total_stock_qty must not be leaked to standard user")
		}
	})

	t.Run("admin-only tools reject standard user", func(t *testing.T) {
		res := srv.executeMCPTool(context.Background(), ident, "update_product_price", map[string]any{
			"code": "SKU-1001", "price_type": "sales", "amount": 99.0,
		})
		if !res.IsError {
			t.Fatal("expected update_product_price to reject standard user")
		}
		res2 := srv.executeMCPTool(context.Background(), ident, "create_supplier", map[string]any{
			"code": "SUP-1", "name": "Acme",
		})
		if !res2.IsError {
			t.Fatal("expected create_supplier to reject standard user")
		}
	})
}

func TestOAuthConsentTemplateRenders(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	tmpl, err := template.New("").Funcs(srv.Funcs).ParseFS(web.Assets,
		"templates/layouts/base.html",
		"templates/auth/oauth_consent.html",
	)
	if err != nil {
		t.Fatalf("parse oauth_consent.html: %v", err)
	}
	var buf bytes.Buffer
	err = tmpl.ExecuteTemplate(&buf, "base.html", PageData{
		Title: "Authorize ChatGPT",
		User:  &models.User{ID: 1, Email: "admin@demo.local", FullName: "Demo Admin"},
		Accounts: []models.Account{
			{ID: 1, Slug: "demo-store", Name: "Demo Retail", Currency: "USD", Role: models.RoleAdmin},
		},
		Data: oauthConsentViewData{
			ClientID:            "https://chatgpt.com/oauth",
			ClientName:          "ChatGPT",
			IsCIMD:              true,
			RedirectURI:         oauthChatGPTCallback,
			RedirectHost:        "https://chatgpt.com",
			ResponseType:        "code",
			Scope:               "mcp:tools",
			State:               "xyz",
			CodeChallenge:       "abc",
			CodeChallengeMethod: "S256",
		},
	})
	if err != nil {
		t.Fatalf("execute oauth_consent.html: %v", err)
	}
	html := buf.String()
	for _, want := range []string{"Authorize ChatGPT", "Demo Retail", "Approve &amp; Connect", "Deny"} {
		if !strings.Contains(html, want) {
			t.Errorf("expected rendered consent page to contain %q", want)
		}
	}
}
