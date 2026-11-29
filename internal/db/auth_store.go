package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"inventory-saas/internal/models"
)

// --- Sessions & MFA state ---

func (s *Store) CreateSessionWithAuth(ctx context.Context, token string, userID int64, expiresAt time.Time, authMethod string, mfaVerified bool) error {
	if authMethod == "" {
		authMethod = "password"
	}
	var mfaAt *time.Time
	if mfaVerified {
		now := time.Now().UTC()
		mfaAt = &now
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO sessions (token, user_id, expires_at, auth_method, mfa_verified_at)
		VALUES ($1, $2, $3, $4, $5)
	`, token, userID, expiresAt, authMethod, mfaAt)
	return err
}

func (s *Store) GetUserAndSession(ctx context.Context, token string) (*models.User, *models.SessionInfo, error) {
	var u models.User
	var sess models.SessionInfo
	err := s.Pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.full_name, u.password_hash, u.created_at,
		       s.token, s.user_id, s.auth_method, s.mfa_verified_at, s.expires_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token = $1 AND s.expires_at > NOW()
	`, token).Scan(
		&u.ID, &u.Email, &u.FullName, &u.PasswordHash, &u.CreatedAt,
		&sess.Token, &sess.UserID, &sess.AuthMethod, &sess.MFAVerifiedAt, &sess.ExpiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return &u, &sess, nil
}

func (s *Store) MarkSessionMFAVerified(ctx context.Context, token string) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE sessions SET mfa_verified_at = NOW() WHERE token = $1
	`, token)
	return err
}

// --- Tenant Auth Policy ---

func (s *Store) UpdateAccountAuthPolicy(ctx context.Context, accountID int64, allowGoogle bool, googleAllowedDomain string, requireMFAAdmins bool) error {
	domain := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(googleAllowedDomain, "@")))
	_, err := s.Pool.Exec(ctx, `
		UPDATE accounts
		SET allow_google_auth = $2,
		    google_allowed_domain = $3,
		    require_mfa_admins = $4
		WHERE id = $1
	`, accountID, allowGoogle, domain, requireMFAAdmins)
	return err
}

// --- Users helpers ---

func (s *Store) CreateUserOnly(ctx context.Context, email, fullName, passwordHash string) (*models.User, error) {
	var u models.User
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO users (email, full_name, password_hash)
		VALUES ($1, $2, $3)
		RETURNING id, email, full_name, password_hash, created_at
	`, strings.ToLower(strings.TrimSpace(email)), strings.TrimSpace(fullName), passwordHash).Scan(
		&u.ID, &u.Email, &u.FullName, &u.PasswordHash, &u.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *Store) UpdateUserPassword(ctx context.Context, userID int64, passwordHash string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1`, userID, passwordHash)
	return err
}

// --- External Identities (Google OIDC) ---

func (s *Store) GetUserIdentity(ctx context.Context, userID int64, provider string) (*models.UserIdentity, error) {
	var id models.UserIdentity
	err := s.Pool.QueryRow(ctx, `
		SELECT id, user_id, provider, provider_user_id, email, hosted_domain, created_at
		FROM user_identities
		WHERE user_id = $1 AND provider = $2
	`, userID, provider).Scan(&id.ID, &id.UserID, &id.Provider, &id.ProviderUserID, &id.Email, &id.HostedDomain, &id.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &id, err
}

func (s *Store) GetUserByIdentity(ctx context.Context, provider, providerUserID string) (*models.User, error) {
	var u models.User
	err := s.Pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.full_name, u.password_hash, u.created_at
		FROM user_identities i
		JOIN users u ON u.id = i.user_id
		WHERE i.provider = $1 AND i.provider_user_id = $2
	`, provider, providerUserID).Scan(&u.ID, &u.Email, &u.FullName, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

func (s *Store) UpsertUserIdentity(ctx context.Context, userID int64, provider, providerUserID, email, hostedDomain string) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO user_identities (user_id, provider, provider_user_id, email, hosted_domain)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (user_id, provider) DO UPDATE
		SET provider_user_id = EXCLUDED.provider_user_id,
		    email = EXCLUDED.email,
		    hosted_domain = EXCLUDED.hosted_domain
	`, userID, provider, providerUserID, strings.ToLower(strings.TrimSpace(email)), strings.ToLower(strings.TrimSpace(hostedDomain)))
	return err
}

func (s *Store) DeleteUserIdentity(ctx context.Context, userID int64, provider string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM user_identities WHERE user_id = $1 AND provider = $2`, userID, provider)
	return err
}

// --- WebAuthn Passkeys ---

func (s *Store) ListUserPasskeys(ctx context.Context, userID int64) ([]models.UserPasskey, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT id, user_id, credential_id, public_key, attestation_type, aaguid,
		       sign_count, transports, backup_eligible, backup_state, name, created_at, last_used_at
		FROM user_passkeys
		WHERE user_id = $1
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.UserPasskey
	for rows.Next() {
		var p models.UserPasskey
		var sc int64
		if err := rows.Scan(
			&p.ID, &p.UserID, &p.CredentialID, &p.PublicKey, &p.AttestationType, &p.AAGUID,
			&sc, &p.Transports, &p.BackupEligible, &p.BackupState, &p.Name, &p.CreatedAt, &p.LastUsedAt,
		); err != nil {
			return nil, err
		}
		p.SignCount = uint32(sc)
		list = append(list, p)
	}
	return list, nil
}

func (s *Store) GetUserByPasskeyCredentialID(ctx context.Context, credID []byte) (*models.User, error) {
	var u models.User
	err := s.Pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.full_name, u.password_hash, u.created_at
		FROM user_passkeys p
		JOIN users u ON u.id = p.user_id
		WHERE p.credential_id = $1
	`, credID).Scan(&u.ID, &u.Email, &u.FullName, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

func (s *Store) CreateUserPasskey(ctx context.Context, p models.UserPasskey) error {
	if strings.TrimSpace(p.Name) == "" {
		p.Name = "Passkey"
	}
	if p.Transports == nil {
		p.Transports = []string{}
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO user_passkeys (
			user_id, credential_id, public_key, attestation_type, aaguid,
			sign_count, transports, backup_eligible, backup_state, name
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, p.UserID, p.CredentialID, p.PublicKey, p.AttestationType, p.AAGUID,
		int64(p.SignCount), p.Transports, p.BackupEligible, p.BackupState, strings.TrimSpace(p.Name))
	return err
}

func (s *Store) UpdateUserPasskeyUsage(ctx context.Context, credID []byte, signCount uint32, backupEligible, backupState bool) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE user_passkeys
		SET sign_count = $2,
		    backup_eligible = $3,
		    backup_state = $4,
		    last_used_at = NOW()
		WHERE credential_id = $1
	`, credID, int64(signCount), backupEligible, backupState)
	return err
}

func (s *Store) DeleteUserPasskey(ctx context.Context, userID, passkeyID int64) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM user_passkeys WHERE id = $1 AND user_id = $2`, passkeyID, userID)
	return err
}

func (s *Store) SaveWebAuthnChallenge(ctx context.Context, id string, userID *int64, kind string, sessionData any, nextURL string, expiresAt time.Time) error {
	raw, err := json.Marshal(sessionData)
	if err != nil {
		return err
	}
	_, _ = s.Pool.Exec(ctx, `DELETE FROM webauthn_challenges WHERE expires_at < NOW()`)
	_, err = s.Pool.Exec(ctx, `
		INSERT INTO webauthn_challenges (id, user_id, kind, session_data, next_url, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, id, userID, kind, raw, nextURL, expiresAt)
	return err
}

func (s *Store) ConsumeWebAuthnChallenge(ctx context.Context, id, kind string) (userID *int64, sessionJSON []byte, nextURL string, err error) {
	err = s.Pool.QueryRow(ctx, `
		DELETE FROM webauthn_challenges
		WHERE id = $1 AND kind = $2 AND expires_at > NOW()
		RETURNING user_id, session_data, next_url
	`, id, kind).Scan(&userID, &sessionJSON, &nextURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, "", nil
	}
	return userID, sessionJSON, nextURL, err
}

// --- TOTP & Recovery Codes ---

func (s *Store) GetUserTOTP(ctx context.Context, userID int64) (*models.UserTOTP, error) {
	var t models.UserTOTP
	err := s.Pool.QueryRow(ctx, `
		SELECT user_id, secret_encrypted, enabled, verified_at, last_used_step, created_at
		FROM user_totp
		WHERE user_id = $1
	`, userID).Scan(&t.UserID, &t.SecretEncrypted, &t.Enabled, &t.VerifiedAt, &t.LastUsedStep, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &t, err
}

func (s *Store) UpsertPendingUserTOTP(ctx context.Context, userID int64, secretEncrypted string) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO user_totp (user_id, secret_encrypted, enabled, verified_at, last_used_step)
		VALUES ($1, $2, FALSE, NULL, 0)
		ON CONFLICT (user_id) DO UPDATE
		SET secret_encrypted = EXCLUDED.secret_encrypted,
		    enabled = FALSE,
		    verified_at = NULL,
		    last_used_step = 0
	`, userID, secretEncrypted)
	return err
}

func (s *Store) EnableUserTOTP(ctx context.Context, userID int64, lastUsedStep int64) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE user_totp
		SET enabled = TRUE, verified_at = NOW(), last_used_step = $2
		WHERE user_id = $1
	`, userID, lastUsedStep)
	return err
}

func (s *Store) UpdateUserTOTPLastStep(ctx context.Context, userID int64, step int64) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE user_totp SET last_used_step = $2 WHERE user_id = $1
	`, userID, step)
	return err
}

func (s *Store) DisableUserTOTP(ctx context.Context, userID int64) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM user_totp WHERE user_id = $1`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM user_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ReplaceUserRecoveryCodes(ctx context.Context, userID int64, codeHashes []string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM user_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return err
	}
	for _, h := range codeHashes {
		if _, err := tx.Exec(ctx, `INSERT INTO user_recovery_codes (user_id, code_hash) VALUES ($1, $2)`, userID, h); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) ConsumeUserRecoveryCode(ctx context.Context, userID int64, codeHash string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `
		UPDATE user_recovery_codes
		SET used_at = NOW()
		WHERE id = (
			SELECT id FROM user_recovery_codes
			WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL
			LIMIT 1
		)
	`, userID, codeHash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Store) CountUnusedRecoveryCodes(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM user_recovery_codes WHERE user_id = $1 AND used_at IS NULL
	`, userID).Scan(&n)
	return n, err
}

// --- MFA Login Challenges ---

func (s *Store) CreateMFAChallenge(ctx context.Context, token string, userID int64, authMethod, nextURL string, expiresAt time.Time) error {
	_, _ = s.Pool.Exec(ctx, `DELETE FROM mfa_challenges WHERE expires_at < NOW()`)
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO mfa_challenges (token, user_id, auth_method, next_url, expires_at)
		VALUES ($1, $2, $3, $4, $5)
	`, token, userID, authMethod, nextURL, expiresAt)
	return err
}

func (s *Store) GetMFAChallenge(ctx context.Context, token string) (*models.MFAChallenge, error) {
	var c models.MFAChallenge
	err := s.Pool.QueryRow(ctx, `
		SELECT token, user_id, auth_method, next_url, expires_at
		FROM mfa_challenges
		WHERE token = $1 AND expires_at > NOW()
	`, token).Scan(&c.Token, &c.UserID, &c.AuthMethod, &c.NextURL, &c.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &c, err
}

func (s *Store) DeleteMFAChallenge(ctx context.Context, token string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM mfa_challenges WHERE token = $1`, token)
	return err
}
