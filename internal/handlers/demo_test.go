package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"inventory-saas/internal/config"
)

// The demo password is public, so it must only appear when demo seeding is on.
func TestDemoCredentialsFollowSeedDemo(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		srv := NewServer(nil, config.Config{SeedDemo: enabled})
		for _, page := range []string{"auth/landing.html", "auth/login.html"} {
			rec := httptest.NewRecorder()
			srv.renderPage(rec, "base.html", page, PageData{Data: map[string]any{}})
			body := rec.Body.String()
			if rec.Code != 200 || !strings.Contains(body, "</html>") {
				t.Fatalf("%s (demo=%v): render failed with status %d", page, enabled, rec.Code)
			}
			if got := strings.Contains(body, "demo1234"); got != enabled {
				t.Errorf("%s (demo=%v): demo password shown = %v", page, enabled, got)
			}
			if !enabled && (strings.Contains(body, "@demo.local") || strings.Contains(body, "#demo")) {
				t.Errorf("%s: demo references shown while demo is disabled", page)
			}
		}
	}
}

func TestSeedDemoEnvIsOptIn(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "nonsense": false, "true": true, "1": true} {
		t.Setenv("SEED_DEMO", value)
		if got := config.Load().SeedDemo; got != want {
			t.Errorf("SEED_DEMO=%q: SeedDemo = %v, want %v", value, got, want)
		}
	}
}
