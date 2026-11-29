package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"inventory-saas/internal/config"
	"inventory-saas/internal/models"
)

func TestGoogleAuthStartRedirectAndPKCE(t *testing.T) {
	srv := NewServer(nil, config.Config{
		AppBaseURL:         "https://stockslip.app",
		GoogleClientID:     "test-client-id.apps.googleusercontent.com",
		GoogleClientSecret: "test-secret",
	})

	req := httptest.NewRequest(http.MethodGet, "/auth/google/start?mode=signup&next=/accounts", nil)
	rec := httptest.NewRecorder()
	srv.handleGoogleAuthStart(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	loc := rec.Header().Get("Location")
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("parse redirect URL: %v", err)
	}
	if u.Host != "accounts.google.com" {
		t.Fatalf("host = %q, want accounts.google.com", u.Host)
	}
	q := u.Query()
	if q.Get("client_id") != "test-client-id.apps.googleusercontent.com" {
		t.Fatalf("client_id = %q", q.Get("client_id"))
	}
	if q.Get("redirect_uri") != "https://stockslip.app/auth/google/callback" {
		t.Fatalf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatalf("missing PKCE challenge params")
	}
	if q.Get("state") == "" {
		t.Fatalf("missing state param")
	}
	cookies := rec.Result().Cookies()
	found := false
	for _, c := range cookies {
		if c.Name == googleOAuthCookieName && c.HttpOnly && c.Secure {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected HttpOnly Secure %s cookie", googleOAuthCookieName)
	}
}

func TestGoogleAuthStartUnconfigured(t *testing.T) {
	srv := NewServer(nil, config.Config{AppBaseURL: "http://localhost:8080"})
	req := httptest.NewRequest(http.MethodGet, "/auth/google/start", nil)
	rec := httptest.NewRecorder()
	srv.handleGoogleAuthStart(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Location"), "/login?error=") {
		t.Fatalf("unexpected redirect: %q", rec.Header().Get("Location"))
	}
}

func TestSanitizeNextURL(t *testing.T) {
	cases := map[string]string{
		"/accounts":            "/accounts",
		"/a/demo/panel":        "/a/demo/panel",
		"//evil.com/phish":     "",
		"https://evil.com":     "",
		"javascript:alert(1)":  "",
		"  /a/demo/pwa?x=1  ":  "/a/demo/pwa?x=1",
	}
	for in, want := range cases {
		if got := sanitizeNextURL(in); got != want {
			t.Errorf("sanitizeNextURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAuthAndSecurityTemplatesRender(t *testing.T) {
	srv := NewServer(nil, config.Config{AppBaseURL: "http://localhost:8080"})
	now := time.Now()
	user := &models.User{ID: 1, Email: "admin@demo.local", FullName: "Demo Admin", PasswordHash: "hash"}
	acc := &models.Account{
		ID:                  1,
		Slug:                "demo-store",
		Name:                "Demo Store",
		Currency:            "USD",
		Role:                models.RoleAdmin,
		AllowGoogleAuth:     true,
		GoogleAllowedDomain: "demo.local",
		RequireMFAAdmins:    true,
	}

	pages := []struct {
		name   string
		layout string
		page   string
		data   PageData
		expect string
	}{
		{
			name:   "login",
			layout: "base.html",
			page:   "auth/login.html",
			data:   PageData{Title: "Sign In", Data: map[string]any{"Next": "/accounts", "Email": "", "GoogleEnabled": true}},
			expect: "Continue with Google",
		},
		{
			name:   "signup",
			layout: "base.html",
			page:   "auth/signup.html",
			data:   PageData{Title: "Sign Up", Data: map[string]any{"GoogleEnabled": true}},
			expect: "Sign up with Google",
		},
		{
			name:   "mfa",
			layout: "base.html",
			page:   "auth/mfa.html",
			data:   PageData{Title: "MFA", Data: map[string]any{"Email": "admin@demo.local"}},
			expect: "Two-Factor Verification",
		},
		{
			name:   "security",
			layout: "base.html",
			page:   "auth/security.html",
			data: PageData{
				Title: "Security",
				User:  user,
				Data: map[string]any{
					"GoogleEnabled":     true,
					"GoogleIdentity":    &models.UserIdentity{Email: "admin@demo.local", HostedDomain: "demo.local"},
					"Passkeys":          []models.UserPasskey{{ID: 1, Name: "MacBook Touch ID", CreatedAt: now, LastUsedAt: &now}},
					"TOTP":              &models.UserTOTP{UserID: 1, Enabled: true},
					"PendingTOTP":       false,
					"RecoveryCodes":     []string{"ABCD-EFGH"},
					"UnusedRecovery":    8,
					"Session":           &models.SessionInfo{AuthMethod: "passkey", MFAVerifiedAt: &now, ExpiresAt: now.Add(time.Hour)},
					"MFARequiredBanner": true,
					"MFARequiredTenant": "Demo Store",
					"Next":              "/a/demo-store/panel",
					"HasPassword":       true,
				},
			},
			expect: "MacBook Touch ID",
		},
		{
			name:   "settings",
			layout: "panel.html",
			page:   "panel/settings.html",
			data: PageData{
				Title:   "Settings",
				User:    user,
				Account: acc,
				Active:  "settings",
				Data: map[string]any{
					"Members":       []models.AccountMember{},
					"AllWarehouses": []models.Warehouse{},
					"UserGroups":    []models.UserGroup{},
					"PWAURL":        "http://localhost:8080/a/demo-store/pwa",
					"GoogleEnabled": true,
				},
			},
			expect: "Authentication &amp; Security Policy",
		},
		{
			name:   "users",
			layout: "panel.html",
			page:   "panel/users.html",
			data: PageData{
				Title:   "Users",
				User:    user,
				Account: acc,
				Active:  "users",
				Data: map[string]any{
					"Members": []models.AccountMember{{
						UserID:       2,
						Email:        "op@demo.local",
						FullName:     "Operator",
						Role:         models.RoleStandard,
						HasGoogle:    true,
						PasskeyCount: 1,
						TOTPEnabled:  true,
					}},
					"AllWarehouses": []models.Warehouse{},
					"UserGroups":    []models.UserGroup{},
				},
			},
			expect: "Reset TOTP",
		},
	}

	for _, tc := range pages {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			srv.renderPage(rec, tc.layout, tc.page, tc.data)
			if rec.Code != http.StatusOK {
				t.Fatalf("render %s: status %d body=%s", tc.name, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.expect) {
				t.Fatalf("render %s: expected %q in output", tc.name, tc.expect)
			}
		})
	}
}
