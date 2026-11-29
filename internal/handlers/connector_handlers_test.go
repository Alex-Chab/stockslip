package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"inventory-saas/internal/config"
	"inventory-saas/internal/connectors"
)

func getConnectorPage(t *testing.T, path string) (int, string) {
	t.Helper()
	mux := http.NewServeMux()
	NewServer(nil, config.Config{}).registerConnectorRoutes(mux)
	req := httptest.NewRequest(http.MethodGet, "https://stockslip.test"+path, nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestConnectorPages(t *testing.T) {
	code, list := getConnectorPage(t, "/connectors")
	if code != http.StatusOK || !strings.Contains(list, "</html>") {
		t.Fatalf("list: status %d", code)
	}
	seen := map[string]bool{}
	for _, c := range connectors.Catalog {
		if seen[c.Slug] {
			t.Fatalf("duplicate slug %q", c.Slug)
		}
		seen[c.Slug] = true
		if !strings.Contains(list, `href="/connectors/`+c.Slug+`"`) {
			t.Errorf("list does not link to %s", c.Slug)
		}
		code, page := getConnectorPage(t, "/connectors/"+c.Slug)
		if code != http.StatusOK || !strings.Contains(page, "</html>") {
			t.Fatalf("%s: status %d", c.Slug, code)
		}
		if got := strings.Contains(page, "not available yet"); got == c.Ready() {
			t.Errorf("%s: availability notice shown = %v", c.Slug, got)
		}
		// Visitors must never be offered a file for an unreleased connector.
		if !c.Ready() && (len(c.Downloads) > 0 || !strings.Contains(page, "nothing to download yet")) {
			t.Errorf("%s: unreleased connector must offer no download", c.Slug)
		}
		if strings.Contains(page, "{base}") {
			t.Errorf("%s: unreplaced {base}", c.Slug)
		}
	}
	_, api := getConnectorPage(t, "/connectors/rest-api")
	if !strings.Contains(api, "https://stockslip.test/api/v1/warehouses") {
		t.Error("rest-api page should show this site's URL")
	}
	if c, _ := connectors.Find("rest-api"); !strings.Contains(c.Steps[1].Code, "{base}") {
		t.Error("rendering must not modify the shared catalog")
	}
	if code, _ := getConnectorPage(t, "/connectors/unknown"); code != http.StatusNotFound {
		t.Errorf("unknown connector: status %d, want 404", code)
	}
}

func TestConnectorDeveloperGuide(t *testing.T) {
	code, page := getConnectorPage(t, "/docs/connectors")
	if code != http.StatusOK || !strings.Contains(page, "</html>") {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{"/api/v1/products", "https://stockslip.test/api/v1/batches", "Current limits", "Planned"} {
		if !strings.Contains(page, want) {
			t.Errorf("guide does not mention %q", want)
		}
	}
}
