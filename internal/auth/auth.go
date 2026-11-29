package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"time"

	"golang.org/x/crypto/bcrypt"
	"inventory-saas/internal/db"
	"inventory-saas/internal/models"
)

const SessionCookieName = "inv_saas_session"

type ctxKey string

const (
	userCtxKey       ctxKey = "user"
	accountCtxKey    ctxKey = "account"
	warehousesCtxKey ctxKey = "warehouses"
	permsCtxKey      ctxKey = "scanner_perms"
)

func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	return string(b), err
}

func CheckPassword(hash, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

func GenerateToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func SetSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func CurrentUser(ctx context.Context) *models.User {
	u, _ := ctx.Value(userCtxKey).(*models.User)
	return u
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

// Middleware loads the authenticated user if a valid session cookie is present.
func LoadSession(store *db.Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(SessionCookieName)
		if err == nil && cookie.Value != "" {
			if user, err := store.GetUserBySession(r.Context(), cookie.Value); err == nil && user != nil {
				ctx := context.WithValue(r.Context(), userCtxKey, user)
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
			http.Redirect(w, r, "/login?next="+r.URL.RequestURI(), http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

// RequireAccount ensures the user is authenticated, belongs to {slug}, and loads allowed warehouses.
func RequireAccount(store *db.Store, next http.HandlerFunc) http.HandlerFunc {
	return RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		slug := r.PathValue("slug")
		user := CurrentUser(r.Context())
		acc, err := store.GetAccountForUser(r.Context(), slug, user.ID)
		if err != nil || acc == nil {
			http.Error(w, "Account not found or access denied", http.StatusForbidden)
			return
		}
		whs, _ := store.ListAllowedWarehouses(r.Context(), acc.ID, user.ID)
		perms := models.FullScannerPermissions()
		if !acc.IsAdmin() {
			if p, err := store.GetScannerPermissionsForUser(r.Context(), acc.ID, user.ID); err == nil {
				perms = p
			}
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
