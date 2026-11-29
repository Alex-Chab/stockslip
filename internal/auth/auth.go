package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"inventory-saas/internal/db"
	"inventory-saas/internal/models"
)

const SessionCookieName = "inv_saas_session"

type ctxKey string

const (
	userCtxKey       ctxKey = "user"
	sessionCtxKey    ctxKey = "session"
	accountCtxKey    ctxKey = "account"
	warehousesCtxKey ctxKey = "warehouses"
	permsCtxKey      ctxKey = "scanner_perms"
)

func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	return string(b), err
}

func CheckPassword(hash, plain string) bool {
	if hash == "" || plain == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

func GenerateToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func SetSessionCookie(w http.ResponseWriter, token string, expires time.Time, secure ...bool) {
	isSecure := len(secure) > 0 && secure[0]
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   isSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func ClearSessionCookie(w http.ResponseWriter, secure ...bool) {
	isSecure := len(secure) > 0 && secure[0]
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func CurrentUser(ctx context.Context) *models.User {
	u, _ := ctx.Value(userCtxKey).(*models.User)
	return u
}

func CurrentSession(ctx context.Context) *models.SessionInfo {
	s, _ := ctx.Value(sessionCtxKey).(*models.SessionInfo)
	return s
}

func CurrentAccount(ctx context.Context) *models.Account {
	a, _ := ctx.Value(accountCtxKey).(*models.Account)
	return a
}

func AllowedWarehouses(ctx context.Context) []models.Warehouse {
	whs, _ := ctx.Value(warehousesCtxKey).([]models.Warehouse)
	return whs
}

func AllowedWarehouseIDs(ctx context.Context) []int64 {
	whs := AllowedWarehouses(ctx)
	ids := make([]int64, 0, len(whs))
	for _, w := range whs {
		ids = append(ids, w.ID)
	}
	return ids
}

func CanAccessWarehouse(ctx context.Context, warehouseID int64) bool {
	for _, w := range AllowedWarehouses(ctx) {
		if w.ID == warehouseID {
			return true
		}
	}
	return false
}

func CurrentScannerPermissions(ctx context.Context) models.ScannerPermissions {
	if p, ok := ctx.Value(permsCtxKey).(models.ScannerPermissions); ok {
		return p
	}
	return models.FullScannerPermissions()
}

// Middleware loads the authenticated user and session metadata if a valid session cookie is present.
func LoadSession(store *db.Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(SessionCookieName)
		if err == nil && cookie.Value != "" {
			if user, sess, err := store.GetUserAndSession(r.Context(), cookie.Value); err == nil && user != nil {
				ctx := context.WithValue(r.Context(), userCtxKey, user)
				ctx = context.WithValue(ctx, sessionCtxKey, sess)
				r = r.WithContext(ctx)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAuth redirects unauthenticated requests to /login.
func RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if CurrentUser(r.Context()) == nil {
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

// GoogleSignInViolation returns why a Google session may not access acc, or ""
// when the tenant's Google Sign-In policy allows it.
func GoogleSignInViolation(ctx context.Context, store *db.Store, acc *models.Account, user *models.User, sess *models.SessionInfo) string {
	if sess == nil || (sess.AuthMethod != "google" && sess.AuthMethod != "google+totp") {
		return ""
	}
	if !acc.AllowGoogleAuth {
		return "Google Sign-In is disabled for " + acc.Name + ". Please sign in with password or passkey."
	}
	if acc.GoogleAllowedDomain == "" {
		return ""
	}
	allowed := strings.ToLower(strings.TrimSpace(acc.GoogleAllowedDomain))
	id, _ := store.GetUserIdentity(ctx, user.ID, "google")
	emailDomain := ""
	if parts := strings.SplitN(strings.ToLower(user.Email), "@", 2); len(parts) == 2 {
		emailDomain = parts[1]
	}
	hosted := ""
	if id != nil {
		hosted = strings.ToLower(strings.TrimSpace(id.HostedDomain))
	}
	if hosted != allowed && emailDomain != allowed {
		return acc.Name + " restricts Google Sign-In to @" + allowed + " accounts."
	}
	return ""
}

// NeedsAdminMFA reports whether acc requires MFA that this session lacks.
func NeedsAdminMFA(acc *models.Account, sess *models.SessionInfo) bool {
	return acc.RequireMFAAdmins && acc.IsAdmin() && (sess == nil || !sess.IsMFAVerified())
}

// RequireAccount ensures the user is authenticated, belongs to {slug}, satisfies tenant auth policies, and loads allowed warehouses.
func RequireAccount(store *db.Store, next http.HandlerFunc) http.HandlerFunc {
	return RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		slug := r.PathValue("slug")
		user := CurrentUser(r.Context())
		sess := CurrentSession(r.Context())
		acc, err := store.GetAccountForUser(r.Context(), slug, user.ID)
		if err != nil || acc == nil {
			http.Error(w, "Account not found or access denied", http.StatusForbidden)
			return
		}

		// Tenant policy 1: Google Sign-In restriction
		if msg := GoogleSignInViolation(r.Context(), store, acc, user, sess); msg != "" {
			http.Redirect(w, r, "/accounts?error="+url.QueryEscape(msg), http.StatusSeeOther)
			return
		}

		// Tenant policy 2: Require MFA (TOTP or Passkey) for tenant admins / owners only
		if NeedsAdminMFA(acc, sess) {
			nextURI := r.URL.RequestURI()
			http.Redirect(w, r, "/account/security?mfa_required=1&tenant="+url.QueryEscape(acc.Name)+"&next="+url.QueryEscape(nextURI), http.StatusSeeOther)
			return
		}

		whs, _ := store.ListAllowedWarehouses(r.Context(), acc.ID, user.ID)
		perms := models.FullScannerPermissions()
		if p, err := store.GetScannerPermissionsForUser(r.Context(), acc.ID, user.ID); err == nil {
			perms = p
		}
		ctx := context.WithValue(r.Context(), accountCtxKey, acc)
		ctx = context.WithValue(ctx, warehousesCtxKey, whs)
		ctx = context.WithValue(ctx, permsCtxKey, perms)
		next(w, r.WithContext(ctx))
	})
}

// RequireAdmin ensures the authenticated tenant member has the admin role.
func RequireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		acc := CurrentAccount(r.Context())
		if acc == nil || !acc.IsAdmin() {
			http.Error(w, "Admin access required", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}
