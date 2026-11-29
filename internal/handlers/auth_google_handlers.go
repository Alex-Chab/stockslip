package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"inventory-saas/internal/auth"
	"inventory-saas/internal/models"
)

const googleOAuthCookieName = "inv_saas_google_oauth"

type googleOAuthState struct {
	State        string `json:"state"`
	CodeVerifier string `json:"code_verifier"`
	Mode         string `json:"mode"` // "login", "signup", "link"
	Next         string `json:"next"`
}

type googleUserInfo struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	HostedDomain  string `json:"hd"`
}

func (s *Server) handleGoogleAuthStart(w http.ResponseWriter, r *http.Request) {
	if !s.Config.GoogleAuthEnabled() {
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Google Sign-In is not configured on this server (set GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET)."), http.StatusSeeOther)
		return
	}

	mode := r.URL.Query().Get("mode")
	if mode != "signup" && mode != "link" {
		mode = "login"
	}
	if mode == "link" && auth.CurrentUser(r.Context()) == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape("/account/security"), http.StatusSeeOther)
		return
	}

	nextURL := sanitizeNextURL(r.URL.Query().Get("next"))
	state, err := auth.GenerateToken()
	if err != nil {
		http.Error(w, "Auth error", http.StatusInternalServerError)
		return
	}
	verifier, challenge, err := auth.GeneratePKCE()
	if err != nil {
		http.Error(w, "Auth error", http.StatusInternalServerError)
		return
	}

	payload, _ := json.Marshal(googleOAuthState{
		State:        state,
		CodeVerifier: verifier,
		Mode:         mode,
		Next:         nextURL,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     googleOAuthCookieName,
		Value:    base64.RawURLEncoding.EncodeToString(payload),
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		Secure:   s.Config.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
	})

	redirectURI := s.Config.AppBaseURL + "/auth/google/callback"
	params := url.Values{}
	params.Set("client_id", s.Config.GoogleClientID)
	params.Set("redirect_uri", redirectURI)
	params.Set("response_type", "code")
	params.Set("scope", "openid email profile")
	params.Set("state", state)
	params.Set("code_challenge", challenge)
	params.Set("code_challenge_method", "S256")
	params.Set("prompt", "select_account")

	http.Redirect(w, r, "https://accounts.google.com/o/oauth2/v2/auth?"+params.Encode(), http.StatusSeeOther)
}

func (s *Server) handleGoogleAuthCallback(w http.ResponseWriter, r *http.Request) {
	if !s.Config.GoogleAuthEnabled() {
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Google Sign-In is not configured."), http.StatusSeeOther)
		return
	}

	// Clear state cookie immediately
	clearCookie := func() {
		http.SetCookie(w, &http.Cookie{
			Name:     googleOAuthCookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   s.Config.IsHTTPS(),
			SameSite: http.SameSiteLaxMode,
		})
	}

	stateCookie, err := r.Cookie(googleOAuthCookieName)
	clearCookie()
	if err != nil || stateCookie.Value == "" {
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Google sign-in session expired. Please try again."), http.StatusSeeOther)
		return
	}
	rawState, err := base64.RawURLEncoding.DecodeString(stateCookie.Value)
	if err != nil {
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Invalid Google sign-in state."), http.StatusSeeOther)
		return
	}
	var st googleOAuthState
	if err := json.Unmarshal(rawState, &st); err != nil {
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Invalid Google sign-in state."), http.StatusSeeOther)
		return
	}

	if errParam := r.URL.Query().Get("error"); errParam != "" {
		dest := "/login"
		if st.Mode == "link" {
			dest = "/account/security"
		}
		http.Redirect(w, r, dest+"?error="+url.QueryEscape("Google sign-in was cancelled or denied."), http.StatusSeeOther)
		return
	}

	if r.URL.Query().Get("state") == "" || r.URL.Query().Get("state") != st.State {
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Google sign-in state mismatch. Please try again."), http.StatusSeeOther)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Missing Google authorization code."), http.StatusSeeOther)
		return
	}

	info, err := s.exchangeGoogleCode(r.Context(), code, st.CodeVerifier)
	if err != nil {
		dest := "/login"
		if st.Mode == "link" {
			dest = "/account/security"
		}
		http.Redirect(w, r, dest+"?error="+url.QueryEscape("Google authentication failed: "+err.Error()), http.StatusSeeOther)
		return
	}
	if !info.EmailVerified || info.Email == "" || info.Sub == "" {
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Your Google account must have a verified email address."), http.StatusSeeOther)
		return
	}

	// Mode 1: Link Google account to currently signed-in user
	if st.Mode == "link" {
		curUser := auth.CurrentUser(r.Context())
		if curUser == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if existing, _ := s.Store.GetUserByIdentity(r.Context(), "google", info.Sub); existing != nil && existing.ID != curUser.ID {
			http.Redirect(w, r, "/account/security?error="+url.QueryEscape("This Google account is already linked to another StockSlip user."), http.StatusSeeOther)
			return
		}
		if err := s.Store.UpsertUserIdentity(r.Context(), curUser.ID, "google", info.Sub, info.Email, info.HostedDomain); err != nil {
			http.Redirect(w, r, "/account/security?error="+url.QueryEscape("Could not link Google account."), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/account/security?flash="+url.QueryEscape("Google account linked ("+info.Email+")."), http.StatusSeeOther)
		return
	}

	// Mode 2: Sign In or Self-Service Sign Up (including creating a new tenant account)
	user, err := s.Store.GetUserByIdentity(r.Context(), "google", info.Sub)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	isNewUser := false
	if user == nil {
		user, err = s.Store.GetUserByEmail(r.Context(), info.Email)
		if err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}
		if user == nil {
			fullName := strings.TrimSpace(info.Name)
			if fullName == "" {
				fullName = strings.SplitN(info.Email, "@", 2)[0]
			}
			user, err = s.Store.CreateUserOnly(r.Context(), info.Email, fullName, "")
			if err != nil {
				http.Redirect(w, r, "/login?error="+url.QueryEscape("Could not create user account."), http.StatusSeeOther)
				return
			}
			isNewUser = true
		}
		if err := s.Store.UpsertUserIdentity(r.Context(), user.ID, "google", info.Sub, info.Email, info.HostedDomain); err != nil {
			http.Redirect(w, r, "/login?error="+url.QueryEscape("Could not link Google identity."), http.StatusSeeOther)
			return
		}
	} else {
		// Refresh email / hosted_domain metadata
		_ = s.Store.UpsertUserIdentity(r.Context(), user.ID, "google", info.Sub, info.Email, info.HostedDomain)
	}

	// If user has TOTP enabled, require second-factor step before completing login
	totpCfg, _ := s.Store.GetUserTOTP(r.Context(), user.ID)
	if totpCfg != nil && totpCfg.Enabled {
		s.startMFAChallenge(w, r, user, "google", st.Next)
		return
	}

	// Issue session
	if err := s.issueUserSession(w, r, user, "google", false); err != nil {
		http.Error(w, "Session error", http.StatusInternalServerError)
		return
	}

	if st.Next != "" {
		http.Redirect(w, r, st.Next, http.StatusSeeOther)
		return
	}
	if isNewUser {
		http.Redirect(w, r, "/accounts?welcome=1&flash="+url.QueryEscape("Signed in with Google! Create your first inventory tenant account below."), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, s.postLoginRedirect(r.Context(), user.ID, ""), http.StatusSeeOther)
}

func (s *Server) handleGoogleUnlink(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	passkeys, _ := s.Store.ListUserPasskeys(r.Context(), user.ID)
	if !user.HasPassword() && len(passkeys) == 0 {
		http.Redirect(w, r, "/account/security?error="+url.QueryEscape("Set a password or add a Passkey before unlinking Google so you don't lose access."), http.StatusSeeOther)
		return
	}
	_ = s.Store.DeleteUserIdentity(r.Context(), user.ID, "google")
	http.Redirect(w, r, "/account/security?flash="+url.QueryEscape("Google account unlinked."), http.StatusSeeOther)
}

func (s *Server) exchangeGoogleCode(ctx context.Context, code, codeVerifier string) (*googleUserInfo, error) {
	httpClient := &http.Client{Timeout: 10 * time.Second}
	redirectURI := s.Config.AppBaseURL + "/auth/google/callback"

	form := url.Values{}
	form.Set("client_id", s.Config.GoogleClientID)
	form.Set("client_secret", s.Config.GoogleClientSecret)
	form.Set("code", code)
	form.Set("code_verifier", codeVerifier)
	form.Set("grant_type", "authorization_code")
	form.Set("redirect_uri", redirectURI)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token endpoint returned %d", resp.StatusCode)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tokenResp); err != nil || tokenResp.AccessToken == "" {
		return nil, fmt.Errorf("missing access token from Google")
	}

	uReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://openidconnect.googleapis.com/v1/userinfo", nil)
	if err != nil {
		return nil, err
	}
	uReq.Header.Set("Authorization", "Bearer "+tokenResp.AccessToken)

	uResp, err := httpClient.Do(uReq)
	if err != nil {
		return nil, err
	}
	defer uResp.Body.Close()
	uBody, _ := io.ReadAll(io.LimitReader(uResp.Body, 1<<20))
	if uResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo endpoint returned %d", uResp.StatusCode)
	}

	var info googleUserInfo
	if err := json.Unmarshal(uBody, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func (s *Server) issueUserSession(w http.ResponseWriter, r *http.Request, user *models.User, authMethod string, mfaVerified bool) error {
	// Rotate any previous session cookie to prevent session fixation
	if old, err := r.Cookie(auth.SessionCookieName); err == nil && old.Value != "" {
		_ = s.Store.DeleteSession(r.Context(), old.Value)
	}
	token, err := auth.GenerateToken()
	if err != nil {
		return err
	}
	expires := time.Now().Add(14 * 24 * time.Hour)
	if err := s.Store.CreateSessionWithAuth(r.Context(), token, user.ID, expires, authMethod, mfaVerified); err != nil {
		return err
	}
	auth.SetSessionCookie(w, token, expires, s.Config.IsHTTPS())
	return nil
}

func sanitizeNextURL(nextURL string) string {
	nextURL = strings.TrimSpace(nextURL)
	if strings.HasPrefix(nextURL, "/") && !strings.HasPrefix(nextURL, "//") {
		return nextURL
	}
	return ""
}

func (s *Server) postLoginRedirect(ctx context.Context, userID int64, nextURL string) string {
	if clean := sanitizeNextURL(nextURL); clean != "" {
		return clean
	}
	accounts, err := s.Store.ListAccountsForUser(ctx, userID)
	if err == nil {
		if len(accounts) == 1 {
			return "/a/" + accounts[0].Slug + "/panel"
		}
		if len(accounts) == 0 {
			return "/accounts?welcome=1"
		}
	}
	return "/accounts"
}
