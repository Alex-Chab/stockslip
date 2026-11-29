package handlers

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"inventory-saas/internal/auth"
	"inventory-saas/internal/models"
)

type webauthnUserAdapter struct {
	user     *models.User
	passkeys []models.UserPasskey
}

func (u *webauthnUserAdapter) WebAuthnID() []byte {
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, uint64(u.user.ID))
	return buf
}

func (u *webauthnUserAdapter) WebAuthnName() string {
	return u.user.Email
}

func (u *webauthnUserAdapter) WebAuthnDisplayName() string {
	if u.user.FullName != "" {
		return u.user.FullName
	}
	return u.user.Email
}

func (u *webauthnUserAdapter) WebAuthnCredentials() []webauthn.Credential {
	creds := make([]webauthn.Credential, 0, len(u.passkeys))
	for _, p := range u.passkeys {
		transports := make([]protocol.AuthenticatorTransport, 0, len(p.Transports))
		for _, t := range p.Transports {
			transports = append(transports, protocol.AuthenticatorTransport(t))
		}
		creds = append(creds, webauthn.Credential{
			ID:              p.CredentialID,
			PublicKey:       p.PublicKey,
			AttestationType: p.AttestationType,
			Transport:       transports,
			Flags: webauthn.CredentialFlags{
				BackupEligible: p.BackupEligible,
				BackupState:    p.BackupState,
			},
			Authenticator: webauthn.Authenticator{
				AAGUID:    p.AAGUID,
				SignCount: p.SignCount,
			},
		})
	}
	return creds
}

func (s *Server) newWebAuthn() (*webauthn.WebAuthn, error) {
	return webauthn.New(&webauthn.Config{
		RPDisplayName: "StockSlip",
		RPID:          s.Config.WebAuthnRPID,
		RPOrigins:     s.Config.WebAuthnRPOrigins,
	})
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *Server) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	wa, err := s.newWebAuthn()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "WebAuthn configuration error")
		return
	}

	existing, _ := s.Store.ListUserPasskeys(r.Context(), user.ID)
	adapter := &webauthnUserAdapter{user: user, passkeys: existing}

	exclude := make([]protocol.CredentialDescriptor, 0, len(existing))
	for _, p := range existing {
		exclude = append(exclude, protocol.CredentialDescriptor{
			Type:         protocol.PublicKeyCredentialType,
			CredentialID: protocol.URLEncodedBase64(p.CredentialID),
		})
	}

	options, sessionData, err := wa.BeginRegistration(
		adapter,
		webauthn.WithExclusions(exclude),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationPreferred,
		}),
	)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to start passkey registration")
		return
	}

	challengeID, err := auth.GenerateToken()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Token error")
		return
	}
	uid := user.ID
	if err := s.Store.SaveWebAuthnChallenge(r.Context(), challengeID, &uid, "register", sessionData, "", time.Now().Add(5*time.Minute)); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to store challenge")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"challenge_id": challengeID,
		"options":      options,
	})
}

func (s *Server) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	challengeID := strings.TrimSpace(r.URL.Query().Get("challenge_id"))
	label := strings.TrimSpace(r.URL.Query().Get("name"))
	if label == "" {
		label = "Passkey"
	}
	if challengeID == "" {
		writeJSONError(w, http.StatusBadRequest, "Missing challenge_id")
		return
	}

	uid, sessionJSON, _, err := s.Store.ConsumeWebAuthnChallenge(r.Context(), challengeID, "register")
	if err != nil || uid == nil || *uid != user.ID || len(sessionJSON) == 0 {
		writeJSONError(w, http.StatusBadRequest, "Passkey registration challenge expired or invalid")
		return
	}

	var sessionData webauthn.SessionData
	if err := json.Unmarshal(sessionJSON, &sessionData); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid challenge data")
		return
	}

	wa, err := s.newWebAuthn()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "WebAuthn configuration error")
		return
	}

	existing, _ := s.Store.ListUserPasskeys(r.Context(), user.ID)
	adapter := &webauthnUserAdapter{user: user, passkeys: existing}

	cred, err := wa.FinishRegistration(adapter, sessionData, r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Passkey verification failed: "+err.Error())
		return
	}

	transports := make([]string, 0, len(cred.Transport))
	for _, t := range cred.Transport {
		transports = append(transports, string(t))
	}

	err = s.Store.CreateUserPasskey(r.Context(), models.UserPasskey{
		UserID:          user.ID,
		CredentialID:    cred.ID,
		PublicKey:       cred.PublicKey,
		AttestationType: cred.AttestationType,
		AAGUID:          cred.Authenticator.AAGUID,
		SignCount:       cred.Authenticator.SignCount,
		Transports:      transports,
		BackupEligible:  cred.Flags.BackupEligible,
		BackupState:     cred.Flags.BackupState,
		Name:            label,
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to save passkey")
		return
	}

	// Enrolling a passkey satisfies MFA for the current session
	if sess := auth.CurrentSession(r.Context()); sess != nil {
		_ = s.Store.MarkSessionMFAVerified(r.Context(), sess.Token)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (s *Server) handlePasskeyDelete(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	passkeyID := parseInt64(r.PathValue("id"))
	if passkeyID <= 0 {
		http.Redirect(w, r, "/account/security?error=Invalid+passkey", http.StatusSeeOther)
		return
	}
	passkeys, _ := s.Store.ListUserPasskeys(r.Context(), user.ID)
	googleID, _ := s.Store.GetUserIdentity(r.Context(), user.ID, "google")
	if len(passkeys) <= 1 && !user.HasPassword() && googleID == nil {
		http.Redirect(w, r, "/account/security?error="+url.QueryEscape("Cannot remove your last sign-in method. Set a password or link Google first."), http.StatusSeeOther)
		return
	}
	_ = s.Store.DeleteUserPasskey(r.Context(), user.ID, passkeyID)
	http.Redirect(w, r, "/account/security?flash=Passkey+removed", http.StatusSeeOther)
}

func (s *Server) handlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	wa, err := s.newWebAuthn()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "WebAuthn configuration error")
		return
	}

	nextURL := sanitizeNextURL(r.URL.Query().Get("next"))
	options, sessionData, err := wa.BeginDiscoverableLogin(
		webauthn.WithUserVerification(protocol.VerificationPreferred),
	)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to start passkey sign-in")
		return
	}

	challengeID, err := auth.GenerateToken()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Token error")
		return
	}
	if err := s.Store.SaveWebAuthnChallenge(r.Context(), challengeID, nil, "login", sessionData, nextURL, time.Now().Add(5*time.Minute)); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to store challenge")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"challenge_id": challengeID,
		"options":      options,
	})
}

func (s *Server) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	challengeID := strings.TrimSpace(r.URL.Query().Get("challenge_id"))
	if challengeID == "" {
		writeJSONError(w, http.StatusBadRequest, "Missing challenge_id")
		return
	}

	_, sessionJSON, nextURL, err := s.Store.ConsumeWebAuthnChallenge(r.Context(), challengeID, "login")
	if err != nil || len(sessionJSON) == 0 {
		writeJSONError(w, http.StatusBadRequest, "Passkey challenge expired or invalid")
		return
	}

	var sessionData webauthn.SessionData
	if err := json.Unmarshal(sessionJSON, &sessionData); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid challenge data")
		return
	}

	wa, err := s.newWebAuthn()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "WebAuthn configuration error")
		return
	}

	var matchedUser *models.User
	cred, err := wa.FinishDiscoverableLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		var u *models.User
		if len(userHandle) == 8 {
			uid := int64(binary.BigEndian.Uint64(userHandle))
			u, _ = s.Store.GetUserByID(r.Context(), uid)
		}
		if u == nil && len(rawID) > 0 {
			u, _ = s.Store.GetUserByPasskeyCredentialID(r.Context(), rawID)
		}
		if u == nil {
			return nil, protocol.ErrBadRequest.WithDetails("Unknown passkey user")
		}
		pks, err := s.Store.ListUserPasskeys(r.Context(), u.ID)
		if err != nil {
			return nil, err
		}
		matchedUser = u
		return &webauthnUserAdapter{user: u, passkeys: pks}, nil
	}, sessionData, r)
	if err != nil || matchedUser == nil {
		writeJSONError(w, http.StatusUnauthorized, "Passkey sign-in failed")
		return
	}

	_ = s.Store.UpdateUserPasskeyUsage(r.Context(), cred.ID, cred.Authenticator.SignCount, cred.Flags.BackupEligible, cred.Flags.BackupState)

	// Passkey is phishing-resistant strong auth -> satisfies MFA
	if err := s.issueUserSession(w, r, matchedUser, "passkey", true); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Session error")
		return
	}

	redirectTo := s.postLoginRedirect(r.Context(), matchedUser.ID, nextURL)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"redirect": redirectTo})
}
