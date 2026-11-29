package handlers

import (
	"net/http"
	"strings"
	"time"

	"inventory-saas/internal/auth"
)

func (s *Server) handleLanding(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	s.renderPage(w, "base.html", "auth/landing.html", PageData{
		Title: "StockSlip SaaS — Multi-Tenant Inventory & PWA Barcode Scanner",
		User:  user,
	})
}

func (s *Server) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	if auth.CurrentUser(r.Context()) != nil {
		http.Redirect(w, r, "/accounts", http.StatusSeeOther)
		return
	}
	s.renderPage(w, "base.html", "auth/login.html", PageData{
		Title: "Sign In — StockSlip SaaS",
		Data:  map[string]string{"Next": r.URL.Query().Get("next")},
	})
}

func (s *Server) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")
	nextURL := r.FormValue("next")

	user, err := s.Store.GetUserByEmail(r.Context(), email)
	if err != nil || user == nil || !auth.CheckPassword(user.PasswordHash, password) {
		s.renderPage(w, "base.html", "auth/login.html", PageData{
			Title: "Sign In — StockSlip SaaS",
			Error: "Invalid email or password.",
			Data:  map[string]string{"Email": email, "Next": nextURL},
		})
		return
	}

	token, err := auth.GenerateToken()
	if err != nil {
		http.Error(w, "Session error", http.StatusInternalServerError)
		return
	}
	expires := time.Now().Add(14 * 24 * time.Hour)
	if err := s.Store.CreateSession(r.Context(), token, user.ID, expires); err != nil {
		http.Error(w, "Session error", http.StatusInternalServerError)
		return
	}
	auth.SetSessionCookie(w, token, expires)

	if strings.HasPrefix(nextURL, "/") && !strings.HasPrefix(nextURL, "//") {
		http.Redirect(w, r, nextURL, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/accounts", http.StatusSeeOther)
}

func (s *Server) handleSignupForm(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, "base.html", "auth/signup.html", PageData{
		Title: "Create Inventory Account — StockSlip SaaS",
	})
}

func (s *Server) handleSignupSubmit(w http.ResponseWriter, r *http.Request) {
	fullName := strings.TrimSpace(r.FormValue("full_name"))
	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")
	accountName := strings.TrimSpace(r.FormValue("account_name"))
	slugInput := strings.TrimSpace(r.FormValue("slug"))
	currency := strings.ToUpper(strings.TrimSpace(r.FormValue("currency")))
	if currency == "" {
		currency = "USD"
	}

	if fullName == "" || email == "" || len(password) < 6 || accountName == "" {
		s.renderPage(w, "base.html", "auth/signup.html", PageData{
			Title: "Create Inventory Account — StockSlip SaaS",
			Error: "Please fill in all fields (password must be at least 6 characters).",
		})
		return
	}
	if slugInput == "" {
		slugInput = accountName
	}
	slug := slugify(slugInput)

	hash, err := auth.HashPassword(password)
	if err != nil {
		http.Error(w, "Hash error", http.StatusInternalServerError)
		return
	}

	user, acc, err := s.Store.CreateUserAndAccount(r.Context(), email, fullName, hash, accountName, slug, currency)
	if err != nil {
		s.renderPage(w, "base.html", "auth/signup.html", PageData{
			Title: "Create Inventory Account — StockSlip SaaS",
			Error: "Could not create account (email or account slug may already be in use).",
		})
		return
	}

	token, _ := auth.GenerateToken()
	expires := time.Now().Add(14 * 24 * time.Hour)
	_ = s.Store.CreateSession(r.Context(), token, user.ID, expires)
	auth.SetSessionCookie(w, token, expires)

	http.Redirect(w, r, "/a/"+acc.Slug+"/panel", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		_ = s.Store.DeleteSession(r.Context(), c.Value)
	}
	auth.ClearSessionCookie(w)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleAccountsList(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	accounts, err := s.Store.ListAccountsForUser(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Failed to load accounts", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "base.html", "auth/accounts.html", PageData{
		Title:    "My Inventory Accounts — StockSlip SaaS",
		User:     user,
		Accounts: accounts,
		Flash:    r.URL.Query().Get("flash"),
		Error:    r.URL.Query().Get("error"),
	})
}

func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	name := strings.TrimSpace(r.FormValue("name"))
	slugInput := strings.TrimSpace(r.FormValue("slug"))
	currency := strings.ToUpper(strings.TrimSpace(r.FormValue("currency")))
	if currency == "" {
		currency = "USD"
	}
	if name == "" {
		http.Redirect(w, r, "/accounts?error=Account+name+is+required", http.StatusSeeOther)
		return
	}
	if slugInput == "" {
		slugInput = name
	}
	slug := slugify(slugInput)
	acc, err := s.Store.CreateAccountForUser(r.Context(), user.ID, name, slug, currency)
	if err != nil {
		http.Redirect(w, r, "/accounts?error=Account+slug+already+exists", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel", http.StatusSeeOther)
}
