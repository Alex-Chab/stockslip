package handlers

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"inventory-saas/internal/auth"
	"inventory-saas/internal/config"
	"inventory-saas/internal/db"
	"inventory-saas/internal/models"
	"inventory-saas/internal/web"
)

type Server struct {
	Store  *db.Store
	Config config.Config
	Funcs  template.FuncMap
}

func NewServer(store *db.Store, cfg config.Config) *Server {
	s := &Server{
		Store:  store,
		Config: cfg,
	}
	s.Funcs = template.FuncMap{
		"money": func(currency string, v float64) string {
			sym := "$"
			switch strings.ToUpper(currency) {
			case "EUR":
				sym = "€"
			case "GBP":
				sym = "£"
			case "JPY":
				sym = "¥"
			case "USD", "":
				sym = "$"
			default:
				sym = currency + " "
			}
			return fmt.Sprintf("%s%.2f", sym, v)
		},
		"pct": func(v float64) string {
			return fmt.Sprintf("%.1f%%", v)
		},
		"add": func(a, b int) int { return a + b },
		"qadd": func(q models.Qty, n int) models.Qty { return q + models.WholeQty(n) },
		"qsub": func(q models.Qty, n int) models.Qty { return q - models.WholeQty(n) },
		"sub": func(a, b int) int { return a - b },
		"docTitle": func(dt string) string {
			if dt == "goods_in" {
				return "Goods In"
			}
			return "Purchase Order"
		},
		"priceTypeLabel": func(pt string) string {
			if pt == models.PriceTypeSales {
				return "Sales"
			}
			return "Cost"
		},
		"roleLabel": func(role string) string {
			if role == models.RoleAdmin || role == "owner" {
				return "Admin"
			}
			return "Standard User"
		},
		"formatDate": func(v any) string {
			switch t := v.(type) {
			case time.Time:
				return t.Format("2006-01-02 15:04")
			case *time.Time:
				if t != nil {
					return t.Format("2006-01-02 15:04")
				}
			}
			return ""
		},
		"upper":       strings.ToUpper,
		"demoEnabled": func() bool { return s.Config.SeedDemo },
	}
	return s
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// Static files & root service worker
	staticSub, err := fs.Sub(web.Assets, "static")
	if err != nil {
		log.Fatalf("static fs: %v", err)
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))
	serveAppleTouchIcon := func(w http.ResponseWriter, r *http.Request) {
		data, err := web.Assets.ReadFile("static/icons/apple-touch-icon.png")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(data)
	}
	mux.HandleFunc("GET /apple-touch-icon.png", serveAppleTouchIcon)
	mux.HandleFunc("GET /apple-touch-icon-precomposed.png", serveAppleTouchIcon)
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		data, err := web.Assets.ReadFile("static/sw.js")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	})

	// Health check
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	// Public & SaaS Account Management
	mux.HandleFunc("GET /{$}", s.handleLanding)
	mux.HandleFunc("GET /login", s.handleLoginForm)
	mux.HandleFunc("POST /login", s.handleLoginSubmit)
	mux.HandleFunc("GET /login/mfa", s.handleLoginMFAForm)
	mux.HandleFunc("POST /login/mfa", s.handleLoginMFASubmit)
	mux.HandleFunc("GET /auth/google/start", s.handleGoogleAuthStart)
	mux.HandleFunc("GET /auth/google/callback", s.handleGoogleAuthCallback)
	mux.HandleFunc("POST /auth/passkey/login/begin", s.handlePasskeyLoginBegin)
	mux.HandleFunc("POST /auth/passkey/login/finish", s.handlePasskeyLoginFinish)
	mux.HandleFunc("GET /signup", s.handleSignupForm)
	mux.HandleFunc("POST /signup", s.handleSignupSubmit)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.HandleFunc("GET /accounts", auth.RequireAuth(s.handleAccountsList))
	mux.HandleFunc("POST /accounts", auth.RequireAuth(s.handleCreateAccount))

	// User Security & Sign-In Methods (Google, Passkeys, TOTP, Password)
	mux.HandleFunc("GET /account/security", auth.RequireAuth(s.handleSecurityPage))
	mux.HandleFunc("POST /account/security/google/unlink", auth.RequireAuth(s.handleGoogleUnlink))
	mux.HandleFunc("POST /account/security/passkeys/register/begin", auth.RequireAuth(s.handlePasskeyRegisterBegin))
	mux.HandleFunc("POST /account/security/passkeys/register/finish", auth.RequireAuth(s.handlePasskeyRegisterFinish))
	mux.HandleFunc("POST /account/security/passkeys/{id}/delete", auth.RequireAuth(s.handlePasskeyDelete))
	mux.HandleFunc("POST /account/security/totp/setup", auth.RequireAuth(s.handleTOTPSetupStart))
	mux.HandleFunc("POST /account/security/totp/verify", auth.RequireAuth(s.handleTOTPSetupVerify))
	mux.HandleFunc("POST /account/security/totp/step-up", auth.RequireAuth(s.handleTOTPStepUpVerify))
	mux.HandleFunc("POST /account/security/totp/disable", auth.RequireAuth(s.handleTOTPDisable))
	mux.HandleFunc("POST /account/security/password", auth.RequireAuth(s.handlePasswordUpdate))

	// Tenant Control Panel
	reqAcc := func(h http.HandlerFunc) http.HandlerFunc {
		return auth.RequireAccount(s.Store, h)
	}
	reqAdmin := func(h http.HandlerFunc) http.HandlerFunc {
		return auth.RequireAccount(s.Store, auth.RequireAdmin(h))
	}

	mux.HandleFunc("GET /a/{slug}/panel", reqAcc(s.handlePanelDashboard))
	mux.HandleFunc("GET /a/{slug}/panel/products", reqAcc(s.handleProductsPage))
	mux.HandleFunc("GET /a/{slug}/panel/products/rows", reqAcc(s.handleProductsRows))
	mux.HandleFunc("POST /a/{slug}/panel/products", reqAcc(s.handleProductCreate))
	mux.HandleFunc("POST /a/{slug}/panel/products/{id}/update", reqAcc(s.handleProductUpdate))
	mux.HandleFunc("POST /a/{slug}/panel/products/{id}/delete", reqAdmin(s.handleProductDelete))

	// Prices (2 price types: sales & cost)
	mux.HandleFunc("GET /a/{slug}/panel/prices", reqAcc(s.handlePricesPage))
	mux.HandleFunc("POST /a/{slug}/panel/prices/{productId}", reqAdmin(s.handlePriceUpdate))

	// Warehouses
	mux.HandleFunc("GET /a/{slug}/panel/warehouses", reqAcc(s.handleWarehousesPage))
	mux.HandleFunc("POST /a/{slug}/panel/warehouses", reqAdmin(s.handleWarehouseCreate))
	mux.HandleFunc("POST /a/{slug}/panel/warehouses/{id}/update", reqAdmin(s.handleWarehouseUpdate))
	mux.HandleFunc("POST /a/{slug}/panel/warehouses/{id}/delete", reqAdmin(s.handleWarehouseDelete))

	// Tenant Users (Admin & Standard User) & User Groups
	mux.HandleFunc("GET /a/{slug}/panel/users", reqAdmin(s.handleUsersPage))
	mux.HandleFunc("POST /a/{slug}/panel/users", reqAdmin(s.handleUserCreate))
	mux.HandleFunc("POST /a/{slug}/panel/users/{userId}/update", reqAdmin(s.handleUserUpdate))
	mux.HandleFunc("POST /a/{slug}/panel/users/{userId}/reset-totp", reqAdmin(s.handleAdminResetUserTOTP))
	mux.HandleFunc("POST /a/{slug}/panel/users/{userId}/delete", reqAdmin(s.handleUserDelete))

	mux.HandleFunc("GET /a/{slug}/panel/user-groups", reqAdmin(s.handleUserGroupsPage))
	mux.HandleFunc("POST /a/{slug}/panel/user-groups", reqAdmin(s.handleUserGroupCreate))
	mux.HandleFunc("POST /a/{slug}/panel/user-groups/{id}/update", reqAdmin(s.handleUserGroupUpdate))
	mux.HandleFunc("POST /a/{slug}/panel/user-groups/{id}/delete", reqAdmin(s.handleUserGroupDelete))

	// Documents
	mux.HandleFunc("GET /a/{slug}/panel/documents/{docType}", reqAcc(s.handleDocumentsList))
	mux.HandleFunc("POST /a/{slug}/panel/documents/{docType}", reqAcc(s.handleDocumentCreate))
	mux.HandleFunc("GET /a/{slug}/panel/documents/view/{id}", reqAcc(s.handleDocumentDetail))
	mux.HandleFunc("GET /a/{slug}/panel/documents/view/{id}/csv", reqAcc(s.handleDocumentCSV))
	mux.HandleFunc("POST /a/{slug}/panel/documents/view/{id}/scan", reqAcc(s.handleDocumentPanelScan))
	mux.HandleFunc("POST /a/{slug}/panel/documents/view/{id}/lines/{lineId}", reqAcc(s.handleDocumentPanelUpdateLine))
	mux.HandleFunc("POST /a/{slug}/panel/documents/view/{id}/submit", reqAcc(s.handleDocumentSubmit))
	mux.HandleFunc("POST /a/{slug}/panel/documents/view/{id}/post", reqAcc(s.handleDocumentPostGoodsIn))

	// Inventory Counts
	mux.HandleFunc("GET /a/{slug}/panel/counts", reqAcc(s.handleCountsList))
	mux.HandleFunc("POST /a/{slug}/panel/counts", reqAcc(s.handleCountCreate))
	mux.HandleFunc("GET /a/{slug}/panel/counts/{id}", reqAcc(s.handleCountDetail))
	mux.HandleFunc("POST /a/{slug}/panel/counts/{id}/scan", reqAcc(s.handleCountPanelScan))
	mux.HandleFunc("POST /a/{slug}/panel/counts/{id}/lines/{lineId}", reqAcc(s.handleCountPanelUpdateLine))
	mux.HandleFunc("POST /a/{slug}/panel/counts/{id}/apply", reqAcc(s.handleCountApply))

	// Settings
	mux.HandleFunc("GET /a/{slug}/panel/settings", reqAdmin(s.handleSettingsPage))
	mux.HandleFunc("POST /a/{slug}/panel/settings", reqAdmin(s.handleSettingsUpdate))
	mux.HandleFunc("POST /a/{slug}/panel/settings/auth-policy", reqAdmin(s.handleSettingsAuthPolicyUpdate))
	mux.HandleFunc("POST /a/{slug}/panel/settings/operators", reqAdmin(s.handleUserCreate))
	s.registerAPIKeyPanelRoutes(mux, reqAdmin)
	s.registerConnectorPanelRoutes(mux, reqAdmin)

	// Developer Documentation & OpenAPI 3.1 Spec
	s.registerDocsRoutes(mux)
	s.registerConnectorRoutes(mux)
	s.registerConnectorAPIRoutes(mux)

	// Built-in OAuth 2.1 Authorization Server & Streamable HTTP MCP Server (/mcp)
	RegisterOAuthBearerValidator(func(ctx context.Context, srv *Server, rawToken string) (*models.BearerIdentity, error) {
		userID, accountID, scope, _, err := srv.ValidateOAuthBearer(ctx, rawToken)
		if err != nil {
			return nil, err
		}
		scopes := strings.Fields(scope)
		if len(scopes) == 0 {
			scopes = []string{"read", "write", "mcp:tools"}
		} else {
			// OAuth tokens granted for MCP also carry read/write access for tenant endpoints
			scopes = append(scopes, "read", "write")
		}
		return srv.BuildBearerIdentity(ctx, accountID, userID, scopes, "oauth")
	})
	s.registerOAuthRoutes(mux)
	s.registerMCPRoutes(mux)

	// Third-Party REST API (/api/v1/*)
	s.registerAPIRoutes(mux)

	// Tenant PWA Scanner Application
	mux.HandleFunc("GET /a/{slug}/pwa", reqAcc(s.handlePWAApp))
	mux.HandleFunc("GET /a/{slug}/pwa/manifest.webmanifest", s.handlePWAManifest)
	mux.HandleFunc("GET /a/{slug}/pwa/api/catalog", reqAcc(s.handlePWACatalogSync))
	mux.HandleFunc("POST /a/{slug}/pwa/api/sync", reqAcc(s.handlePWASyncEvents))
	mux.HandleFunc("POST /a/{slug}/pwa/price-check", reqAcc(s.handlePWAPriceCheck))

	mux.HandleFunc("GET /a/{slug}/pwa/doc/{docType}", reqAcc(s.handlePWADocTab))
	mux.HandleFunc("POST /a/{slug}/pwa/doc/{docType}/new", reqAcc(s.handlePWADocCreate))
	mux.HandleFunc("POST /a/{slug}/pwa/doc/{docType}/{id}/scan", reqAcc(s.handlePWADocScan))
	mux.HandleFunc("POST /a/{slug}/pwa/doc/{docType}/{id}/lines/{lineId}", reqAcc(s.handlePWADocLineQty))
	mux.HandleFunc("POST /a/{slug}/pwa/doc/{docType}/{id}/finalize", reqAcc(s.handlePWADocFinalize))

	mux.HandleFunc("GET /a/{slug}/pwa/count", reqAcc(s.handlePWACountTab))
	mux.HandleFunc("POST /a/{slug}/pwa/count/new", reqAcc(s.handlePWACountCreate))
	mux.HandleFunc("POST /a/{slug}/pwa/count/{id}/scan", reqAcc(s.handlePWACountScan))
	mux.HandleFunc("POST /a/{slug}/pwa/count/{id}/lines/{lineId}", reqAcc(s.handlePWACountLineQty))
	mux.HandleFunc("POST /a/{slug}/pwa/count/{id}/apply", reqAcc(s.handlePWACountApply))

	return auth.LoadSession(s.Store, mux)
}

func (s *Server) renderPage(w http.ResponseWriter, layout, page string, data any) {
	tmpl, err := template.New("").Funcs(s.Funcs).ParseFS(web.Assets,
		"templates/layouts/"+layout,
		"templates/"+page,
	)
	if err != nil {
		log.Printf("template parse error (%s + %s): %v", layout, page, err)
		http.Error(w, "Template error", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, layout, data); err != nil {
		log.Printf("template exec error (%s + %s): %v", layout, page, err)
		http.Error(w, "Render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func (s *Server) renderPartial(w http.ResponseWriter, partial string, data any) {
	tmpl, err := template.New("").Funcs(s.Funcs).ParseFS(web.Assets, "templates/"+partial)
	if err != nil {
		log.Printf("partial parse error (%s): %v", partial, err)
		http.Error(w, "Template error", http.StatusInternalServerError)
		return
	}
	parts := strings.Split(partial, "/")
	name := parts[len(parts)-1]
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("partial exec error (%s): %v", partial, err)
		http.Error(w, "Render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

var slugRegex = regexp.MustCompile(`[^a-z0-9-]+`)

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, " ", "-")
	s = slugRegex.ReplaceAllString(s, "")
	s = strings.Trim(s, "-")
	if s == "" {
		s = fmt.Sprintf("acct-%d", time.Now().Unix()%10000)
	}
	return s
}

func parseInt64(s string) int64 {
	v, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return v
}

func parseInt(s string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return v
}

func parseFloat(s string) float64 {
	v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v
}

// parseQty reads an optional quantity field. An empty value gives def; an
// invalid one is an error, so a typo never changes or deletes a line.
func parseQty(s string, def models.Qty) (models.Qty, error) {
	if strings.TrimSpace(s) == "" {
		return def, nil
	}
	return models.ParseQty(s)
}

type PageData struct {
	Title               string
	User                *models.User
	Account             *models.Account
	Accounts            []models.Account
	Warehouses          []models.Warehouse
	ActiveWarehouseID   int64
	ActiveWarehouseName string
	ScannerPerms        models.ScannerPermissions
	Active              string
	Error               string
	Flash               string
	Data                any
}
