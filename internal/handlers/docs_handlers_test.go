package handlers

import (
	"bytes"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"inventory-saas/internal/config"
	"inventory-saas/internal/web"
)

func TestDocsPortalTemplateAndHandler(t *testing.T) {
	srv := NewServer(nil, config.Config{})

	// 1. Verify template parses and executes cleanly directly.
	tmpl, err := template.New("").Funcs(srv.Funcs).ParseFS(web.Assets,
		"templates/layouts/base.html",
		"templates/docs/portal.html",
	)
	if err != nil {
		t.Fatalf("failed to parse docs/portal.html: %v", err)
	}
	var directBuf bytes.Buffer
	err = tmpl.ExecuteTemplate(&directBuf, "base.html", PageData{
		Title: "Developer Docs — StockSlip",
		Data: map[string]any{
			"BaseURL": "https://inventory.example.com",
			"Host":    "inventory.example.com",
		},
	})
	if err != nil {
		t.Fatalf("failed to execute docs/portal.html: %v", err)
	}

	// 2. Verify GET /docs via registerDocsRoutes with reverse-proxy headers.
	mux := http.NewServeMux()
	srv.registerDocsRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/docs", nil)
	req.Host = "stockslip.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /docs returned status %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("GET /docs Content-Type = %q, want text/html", ct)
	}

	body := rec.Body.String()
	for _, want := range []string{
		"https://stockslip.example.com/api/v1",
		"https://stockslip.example.com/mcp",
		"https://stockslip.example.com/api/v1/openapi.json",
		"ChatGPT",
		"Claude Code",
		"claude mcp add --transport http stockslip https://stockslip.example.com/mcp",
		"find_product_variants",
		"check_product_price_and_stock",
		"/api/v1/products/lookup",
		"/api/v1/batches",
		"/api/v1/suppliers",
		"/api/v1/user-groups",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /docs response missing expected snippet %q", want)
		}
	}
}

func TestOpenAPISpecHandler(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	mux := http.NewServeMux()
	srv.registerDocsRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil)
	req.Host = "api.stockslip.test"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/openapi.json returned status %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}

	var spec struct {
		OpenAPI string `json:"openapi"`
		Info    struct {
			Title   string `json:"title"`
			Version string `json:"version"`
		} `json:"info"`
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			SecuritySchemes map[string]any `json:"securitySchemes"`
			Responses       map[string]any `json:"responses"`
			Schemas         map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatalf("invalid OpenAPI JSON: %v", err)
	}

	if spec.OpenAPI != "3.1.0" {
		t.Errorf("openapi = %q, want 3.1.0", spec.OpenAPI)
	}
	if len(spec.Servers) == 0 || spec.Servers[0].URL != "https://api.stockslip.test" {
		t.Errorf("servers[0].url = %+v, want https://api.stockslip.test", spec.Servers)
	}

	// Verify Bearer & OAuth 2.1 security schemes.
	if _, ok := spec.Components.SecuritySchemes["bearerAuth"]; !ok {
		t.Error("missing bearerAuth securityScheme")
	}
	if _, ok := spec.Components.SecuritySchemes["oauth2"]; !ok {
		t.Error("missing oauth2 securityScheme")
	}

	// Verify Product schema includes size & color.
	prodSchema, ok := spec.Components.Schemas["Product"]
	if !ok {
		t.Fatal("missing Product schema")
	}
	for _, prop := range []string{"product_id", "barcode", "name", "size", "color", "sell_price", "cost_price"} {
		if _, exists := prodSchema.Properties[prop]; !exists {
			t.Errorf("Product schema missing property %q", prop)
		}
	}

	// Verify all required /api/v1/* paths are documented.
	wantPaths := []string{
		"/api/v1/batches",
		"/api/v1/batches/{id}",
		"/api/v1/batches/{id}/scan",
		"/api/v1/batches/{id}/lines/{lineId}",
		"/api/v1/batches/{id}/submit",
		"/api/v1/batches/{id}/post",
		"/api/v1/counts",
		"/api/v1/counts/{id}",
		"/api/v1/counts/{id}/scan",
		"/api/v1/counts/{id}/lines/{lineId}",
		"/api/v1/counts/{id}/apply",
		"/api/v1/products",
		"/api/v1/products/lookup",
		"/api/v1/products/{id}",
		"/api/v1/products/{id}/prices",
		"/api/v1/products/{id}/prices/{priceType}",
		"/api/v1/warehouses",
		"/api/v1/warehouses/{id}",
		"/api/v1/suppliers",
		"/api/v1/suppliers/{id}",
		"/api/v1/users",
		"/api/v1/users/{id}",
		"/api/v1/user-groups",
		"/api/v1/user-groups/{id}",
	}
	for _, p := range wantPaths {
		if _, exists := spec.Paths[p]; !exists {
			t.Errorf("OpenAPI spec missing path %q", p)
		}
	}
}
