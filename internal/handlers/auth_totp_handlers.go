package handlers

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	qrcode "github.com/skip2/go-qrcode"
	"inventory-saas/internal/auth"
	"inventory-saas/internal/models"
)

const mfaChallengeCookieName = "inv_saas_mfa_challenge"

func (s *Server) startMFAChallenge(w http.ResponseWriter, r *http.Request, user *models.User, authMethod, nextURL string) {
	token, err := auth.GenerateToken()
	if err != nil {
		http.Error(w, "Auth error", http.StatusInternalServerError)
		return
	}
	expires := time.Now().Add(10 * time.Minute)
	if err := s.Store.CreateMFAChallenge(r.Context(), token, user.ID, authMethod, sanitizeNextURL(nextURL), expires); err != nil {
		http.Error(w, "Auth error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     mfaChallengeCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   s.Config.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/login/mfa", http.StatusSeeOther)
}

func (s *Server) clearMFAChallengeCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     mfaChallengeCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.Config.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) handleLoginMFAForm(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(mfaChallengeCookieName)
	if err != nil || cookie.Value == "" {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	ch, err := s.Store.GetMFAChallenge(r.Context(), cookie.Value)
	if err != nil || ch == nil {
		s.clearMFAChallengeCookie(w)
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Verification session expired. Please sign in again."), http.StatusSeeOther)
		return
	}
	user, _ := s.Store.GetUserByID(r.Context(), ch.UserID)
	email := ""
	if user != nil {
		email = user.Email
	}
	s.renderPage(w, "base.html", "auth/mfa.html", PageData{
		Title: "Two-Factor Verification — StockSlip",
		Error: r.URL.Query().Get("error"),
		Data: map[string]any{
			"Email": email,
		},
	})
}

func (s *Server) handleLoginMFASubmit(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(mfaChallengeCookieName)
	if err != nil || cookie.Value == "" {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	ch, err := s.Store.GetMFAChallenge(r.Context(), cookie.Value)
	if err != nil || ch == nil {
		s.clearMFAChallengeCookie(w)
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Verification session expired. Please sign in again."), http.StatusSeeOther)
		return
	}

	code := strings.TrimSpace(r.FormValue("code"))
	user, err := s.Store.GetUserByID(r.Context(), ch.UserID)
	if err != nil || user == nil {
		s.clearMFAChallengeCookie(w)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	verified, errMsg := s.verifyUserTOTPOrRecovery(r, user.ID, code)
	if !verified {
		s.renderPage(w, "base.html", "auth/mfa.html", PageData{
			Title: "Two-Factor Verification — StockSlip",
			Error: errMsg,
			Data: map[string]any{
				"Email": user.Email,
			},
		})
		return
	}

	_ = s.Store.DeleteMFAChallenge(r.Context(), ch.Token)
	s.clearMFAChallengeCookie(w)

	method := ch.AuthMethod + "+totp"
	if err := s.issueUserSession(w, r, user, method, true); err != nil {
		http.Error(w, "Session error", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, s.postLoginRedirect(r.Context(), user.ID, ch.NextURL), http.StatusSeeOther)
}

func (s *Server) verifyUserTOTPOrRecovery(r *http.Request, userID int64, code string) (bool, string) {
	cleanCode := strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if cleanCode == "" {
		return false, "Please enter your 6-digit authenticator code or a recovery code."
	}

	totpRec, err := s.Store.GetUserTOTP(r.Context(), userID)
	if err != nil || totpRec == nil || !totpRec.Enabled {
		return false, "TOTP is not enabled on this account."
	}

	// Try 6-digit TOTP first
	if len(cleanCode) == 6 && isAllDigits(cleanCode) {
		secret, err := auth.DecryptSecret(s.Config.AuthEncryptionKey, totpRec.SecretEncrypted)
		if err != nil {
			return false, "Unable to verify authenticator secret."
		}
		now := time.Now().UTC()
		step := now.Unix() / 30
		ok, err := totp.ValidateCustom(cleanCode, secret, now, totp.ValidateOpts{
			Period:    30,
			Skew:      1,
			Digits:    otp.DigitsSix,
			Algorithm: otp.AlgorithmSHA1,
		})
		if err == nil && ok {
			if step <= totpRec.LastUsedStep {
				return false, "This code was already used. Please wait for the next 30-second code."
			}
			_ = s.Store.UpdateUserTOTPLastStep(r.Context(), userID, step)
			return true, ""
		}
		return false, "Invalid authenticator code. Please try again."
	}

	// Fallback: check single-use recovery code
	used, err := s.Store.ConsumeUserRecoveryCode(r.Context(), userID, auth.HashRecoveryCode(cleanCode))
	if err == nil && used {
		return true, ""
	}
	return false, "Invalid authenticator or recovery code."
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// --- Security & Sign-In Methods Page (/account/security) ---

func (s *Server) handleSecurityPage(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	sess := auth.CurrentSession(r.Context())

	googleID, _ := s.Store.GetUserIdentity(r.Context(), user.ID, "google")
	passkeys, _ := s.Store.ListUserPasskeys(r.Context(), user.ID)
	totpRec, _ := s.Store.GetUserTOTP(r.Context(), user.ID)
	unusedCodes, _ := s.Store.CountUnusedRecoveryCodes(r.Context(), user.ID)

	var qrDataURI string
	var manualSecret string
	var pendingTOTP bool
	if totpRec != nil && !totpRec.Enabled {
		if secret, err := auth.DecryptSecret(s.Config.AuthEncryptionKey, totpRec.SecretEncrypted); err == nil {
			pendingTOTP = true
			manualSecret = secret
			otpURL := "otpauth://totp/StockSlip:" + url.PathEscape(user.Email) + "?secret=" + url.QueryEscape(secret) + "&issuer=StockSlip&algorithm=SHA1&digits=6&period=30"
			if pngBytes, err := qrcode.Encode(otpURL, qrcode.Medium, 220); err == nil {
				qrDataURI = "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
			}
		}
	}

	s.renderPage(w, "base.html", "auth/security.html", PageData{
		Title: "Account Security — StockSlip",
		User:  user,
		Flash: r.URL.Query().Get("flash"),
		Error: r.URL.Query().Get("error"),
		Data: map[string]any{
			"GoogleEnabled":      s.Config.GoogleAuthEnabled(),
			"GoogleIdentity":     googleID,
			"Passkeys":           passkeys,
			"TOTP":               totpRec,
			"PendingTOTP":        pendingTOTP,
			"ManualSecret":       manualSecret,
			"QRDataURI":          qrDataURI,
			"UnusedRecovery":     unusedCodes,
			"Session":            sess,
			"MFARequiredBanner":  r.URL.Query().Get("mfa_required") == "1",
			"MFARequiredTenant":  r.URL.Query().Get("tenant"),
			"Next":               sanitizeNextURL(r.URL.Query().Get("next")),
			"HasPassword":        user.HasPassword(),
		},
	})
}

func (s *Server) handleTOTPSetupStart(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      "StockSlip",
		AccountName: user.Email,
		Period:      30,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		http.Redirect(w, r, "/account/security?error=Could+not+generate+TOTP+secret", http.StatusSeeOther)
		return
	}
	enc, err := auth.EncryptSecret(s.Config.AuthEncryptionKey, key.Secret())
	if err != nil {
		http.Redirect(w, r, "/account/security?error=Could+not+encrypt+TOTP+secret", http.StatusSeeOther)
		return
	}
	if err := s.Store.UpsertPendingUserTOTP(r.Context(), user.ID, enc); err != nil {
		http.Redirect(w, r, "/account/security?error=Database+error", http.StatusSeeOther)
		return
	}
	nextParam := sanitizeNextURL(r.FormValue("next"))
	dest := "/account/security?flash=" + url.QueryEscape("Scan the QR code with your authenticator app and enter the 6-digit code to activate TOTP.")
	if nextParam != "" {
		dest += "&next=" + url.QueryEscape(nextParam)
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) handleTOTPSetupVerify(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	sess := auth.CurrentSession(r.Context())
	code := strings.ReplaceAll(strings.TrimSpace(r.FormValue("code")), " ", "")
	nextURL := sanitizeNextURL(r.FormValue("next"))

	totpRec, err := s.Store.GetUserTOTP(r.Context(), user.ID)
	if err != nil || totpRec == nil {
		http.Redirect(w, r, "/account/security?error=Start+TOTP+setup+first", http.StatusSeeOther)
		return
	}
	secret, err := auth.DecryptSecret(s.Config.AuthEncryptionKey, totpRec.SecretEncrypted)
	if err != nil {
		http.Redirect(w, r, "/account/security?error=Secret+decryption+failed", http.StatusSeeOther)
		return
	}
	now := time.Now().UTC()
	ok, err := totp.ValidateCustom(code, secret, now, totp.ValidateOpts{
		Period:    30,
		Skew:      1,
		Digits:    otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil || !ok {
		dest := "/account/security?error=" + url.QueryEscape("Invalid 6-digit code. Check your authenticator app time and try again.")
		if nextURL != "" {
			dest += "&next=" + url.QueryEscape(nextURL)
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)
		return
	}

	if err := s.Store.EnableUserTOTP(r.Context(), user.ID, now.Unix()/30); err != nil {
		http.Redirect(w, r, "/account/security?error=Failed+to+enable+TOTP", http.StatusSeeOther)
		return
	}

	plainCodes, err := auth.GenerateRecoveryCodes(8)
	if err == nil {
		hashes := make([]string, 0, len(plainCodes))
		for _, c := range plainCodes {
			hashes = append(hashes, auth.HashRecoveryCode(c))
		}
		_ = s.Store.ReplaceUserRecoveryCodes(r.Context(), user.ID, hashes)
	}

	if sess != nil {
		_ = s.Store.MarkSessionMFAVerified(r.Context(), sess.Token)
	}

	// Render security page once with the generated recovery codes
	googleID, _ := s.Store.GetUserIdentity(r.Context(), user.ID, "google")
	passkeys, _ := s.Store.ListUserPasskeys(r.Context(), user.ID)
	updatedTOTP, _ := s.Store.GetUserTOTP(r.Context(), user.ID)
	s.renderPage(w, "base.html", "auth/security.html", PageData{
		Title: "Account Security — StockSlip",
		User:  user,
		Flash: "TOTP authenticator app enabled! Save your single-use recovery codes below — they are only shown once.",
		Data: map[string]any{
			"GoogleEnabled":  s.Config.GoogleAuthEnabled(),
			"GoogleIdentity": googleID,
			"Passkeys":       passkeys,
			"TOTP":           updatedTOTP,
			"RecoveryCodes":  plainCodes,
			"UnusedRecovery": len(plainCodes),
			"Session":        sess,
			"Next":           nextURL,
			"HasPassword":    user.HasPassword(),
		},
	})
}

func (s *Server) handleTOTPStepUpVerify(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	sess := auth.CurrentSession(r.Context())
	code := strings.TrimSpace(r.FormValue("code"))
	nextURL := sanitizeNextURL(r.FormValue("next"))

	verified, errMsg := s.verifyUserTOTPOrRecovery(r, user.ID, code)
	if !verified {
		dest := "/account/security?mfa_required=1&error=" + url.QueryEscape(errMsg)
		if nextURL != "" {
			dest += "&next=" + url.QueryEscape(nextURL)
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)
		return
	}
	if sess != nil {
		_ = s.Store.MarkSessionMFAVerified(r.Context(), sess.Token)
	}
	if nextURL != "" {
		http.Redirect(w, r, nextURL, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/account/security?flash=Session+MFA+verified", http.StatusSeeOther)
}

func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	_ = s.Store.DisableUserTOTP(r.Context(), user.ID)
	http.Redirect(w, r, "/account/security?flash=TOTP+two-factor+authentication+disabled", http.StatusSeeOther)
}

func (s *Server) handlePasswordUpdate(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	current := r.FormValue("current_password")
	newPass := r.FormValue("new_password")

	if len(newPass) < 6 {
		http.Redirect(w, r, "/account/security?error=New+password+must+be+at+least+6+characters", http.StatusSeeOther)
		return
	}
	if user.HasPassword() && !auth.CheckPassword(user.PasswordHash, current) {
		http.Redirect(w, r, "/account/security?error=Current+password+is+incorrect", http.StatusSeeOther)
		return
	}
	hash, err := auth.HashPassword(newPass)
	if err != nil {
		http.Redirect(w, r, "/account/security?error=Could+not+hash+password", http.StatusSeeOther)
		return
	}
	if err := s.Store.UpdateUserPassword(r.Context(), user.ID, hash); err != nil {
		http.Redirect(w, r, "/account/security?error=Failed+to+update+password", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/account/security?flash=Password+updated", http.StatusSeeOther)
}

// Admin recovery: reset a tenant member's TOTP if they lost their authenticator device.
func (s *Server) handleAdminResetUserTOTP(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	targetUserID := parseInt64(r.PathValue("userId"))
	if targetUserID <= 0 {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error=Invalid+user", http.StatusSeeOther)
		return
	}
	// Verify target user belongs to this tenant account
	targetAcc, err := s.Store.GetAccountForUser(r.Context(), acc.Slug, targetUserID)
	if err != nil || targetAcc == nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error=User+not+found+in+this+tenant", http.StatusSeeOther)
		return
	}
	if err := s.Store.DisableUserTOTP(r.Context(), targetUserID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error=Failed+to+reset+TOTP", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?flash=User+TOTP+2FA+has+been+reset", http.StatusSeeOther)
}
