package models

import "time"

// OAuthClient represents a registered OAuth 2.1 client (via Dynamic Client
// Registration or a Client ID Metadata Document URL).
type OAuthClient struct {
	ClientID                string    `json:"client_id"`
	ClientName              string    `json:"client_name"`
	RedirectURIs            []string  `json:"redirect_uris"`
	GrantTypes              []string  `json:"grant_types"`
	ResponseTypes           []string  `json:"response_types"`
	TokenEndpointAuthMethod string    `json:"token_endpoint_auth_method"`
	IsCIMD                  bool      `json:"is_cimd"`
	CreatedAt               time.Time `json:"created_at"`
}

// OAuthAuthCode represents a short-lived PKCE S256 authorization code.
type OAuthAuthCode struct {
	CodeHash            string
	ClientID            string
	UserID              int64
	AccountID           int64
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	Resource            string
	Scope               string
	ExpiresAt           time.Time
	ConsumedAt          *time.Time
	CreatedAt           time.Time
}

// OAuthToken represents an issued OAuth 2.1 access/refresh token pair (stored hashed).
type OAuthToken struct {
	ID               int64
	AccessTokenHash  string
	RefreshTokenHash string
	ClientID         string
	UserID           int64
	AccountID        int64
	Resource         string
	Scope            string
	ExpiresAt        time.Time
	RefreshExpiresAt *time.Time
	RevokedAt        *time.Time
	CreatedAt        time.Time
}
