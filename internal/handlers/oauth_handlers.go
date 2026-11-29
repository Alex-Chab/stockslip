package handlers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"inventory-saas/internal/auth"
	"inventory-saas/internal/models"
)

const (
	oauthDefaultScope      = "mcp:tools"
	oauthAuthCodeTTL       = 10 * time.Minute
	oauthAccessTokenTTL    = 1 * time.Hour
	oauthRefreshTokenTTL   = 30 * 24 * time.Hour
	oauthClaudeCallbackURI = "https://claude.ai/api/mcp/auth_callback"
	oauthChatGPTCallback   = "https://chatgpt.com/connector_platform_oauth_redirect"
)

// registerOAuthRoutes mounts RFC 9728, RFC 8414, RFC 7591, and OAuth 2.1
// authorization/token endpoints on mux.
func (s *Server) registerOAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.handleOAuthProtectedResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.handleOAuthProtectedResourceMetadata)
	mux.HandleFunc("OPTIONS /.well-known/oauth-protected-resource", s.handleOAuthCORS)
	mux.HandleFunc("OPTIONS /.well-known/oauth-protected-resource/mcp", s.handleOAuthCORS)

	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.handleOAuthAuthorizationServerMetadata)
	mux.HandleFunc("OPTIONS /.well-known/oauth-authorization-server", s.handleOAuthCORS)

	mux.HandleFunc("POST /oauth/register", s.handleOAuthRegister)
	mux.HandleFunc("OPTIONS /oauth/register", s.handleOAuthCORS)

	mux.HandleFunc("GET /oauth/authorize", s.handleOAuthAuthorizeGet)
	mux.HandleFunc("POST /oauth/authorize", s.handleOAuthAuthorizePost)

	mux.HandleFunc("POST /oauth/token", s.handleOAuthToken)
	mux.HandleFunc("OPTIONS /oauth/token", s.handleOAuthCORS)
}

func (s *Server) handleOAuthCORS(w http.ResponseWriter, r *http.Request) {
	setOAuthCORSHeaders(w)
	w.WriteHeader(http.StatusNoContent)
}

func setOAuthCORSHeaders(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, MCP-Protocol-Version, Mcp-Session-Id")
}

func (s *Server) requestBaseURL(r *http.Request) string {
	scheme := "http"
	if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
		if idx := strings.IndexByte(proto, ','); idx > 0 {
			proto = strings.TrimSpace(proto[:idx])
		}
		if proto == "https" || proto == "http" {
			scheme = proto
		}
	} else if r.TLS != nil {
		scheme = "https"
	}

	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if idx := strings.IndexByte(host, ','); idx > 0 {
		host = strings.TrimSpace(host[:idx])
	}
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host != "" {
		return scheme + "://" + host
	}
	if strings.TrimSpace(s.Config.AppBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(s.Config.AppBaseURL), "/")
	}
	return "http://localhost:8080"
}

// GET /.well-known/oauth-protected-resource (RFC 9728)
func (s *Server) handleOAuthProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	setOAuthCORSHeaders(w)
	base := s.requestBaseURL(r)
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"resource":                 base + "/mcp",
		"authorization_servers":    []string{base},
		"scopes_supported":         []string{oauthDefaultScope},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "StockSlip MCP Server",
	})
}

// GET /.well-known/oauth-authorization-server (RFC 8414)
func (s *Server) handleOAuthAuthorizationServerMetadata(w http.ResponseWriter, r *http.Request) {
	setOAuthCORSHeaders(w)
	base := s.requestBaseURL(r)
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"issuer":                                     base,
		"authorization_endpoint":                     base + "/oauth/authorize",
		"token_endpoint":                             base + "/oauth/token",
		"registration_endpoint":                      base + "/oauth/register",
		"scopes_supported":                           []string{oauthDefaultScope, "offline_access"},
		"response_types_supported":                   []string{"code"},
		"grant_types_supported":                      []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":           []string{"S256"},
		"token_endpoint_auth_methods_supported":      []string{"none"},
		"authorization_response_iss_parameter_supported": true,
		"client_id_metadata_document_supported":          true,
	})
}

// POST /oauth/register (RFC 7591 Dynamic Client Registration)
func (s *Server) handleOAuthRegister(w http.ResponseWriter, r *http.Request) {
	setOAuthCORSHeaders(w)
	if s.Store == nil {
		writeOAuthError(w, http.StatusServiceUnavailable, "server_error", "database store is not configured")
		return
	}

	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid JSON request body")
		return
	}
	if len(req.RedirectURIs) == 0 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris must contain at least one URI")
		return
	}
	for _, uri := range req.RedirectURIs {
		if !isAllowedOAuthRedirectURIFormat(uri) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", fmt.Sprintf("unsupported redirect_uri: %s", uri))
			return
		}
	}

	if len(req.GrantTypes) == 0 {
		req.GrantTypes = []string{"authorization_code", "refresh_token"}
	}
	if len(req.ResponseTypes) == 0 {
		req.ResponseTypes = []string{"code"}
	}
	// Only public clients are supported: no client secret is ever issued.
	req.TokenEndpointAuthMethod = "none"
	if strings.TrimSpace(req.ClientName) == "" {
		req.ClientName = "MCP Client"
	}

	rawID, err := randomHexToken(16)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate client_id")
		return
	}
	clientID := "sp_cli_" + rawID

	client, err := s.Store.UpsertOAuthClient(r.Context(), models.OAuthClient{
		ClientID:                clientID,
		ClientName:              strings.TrimSpace(req.ClientName),
		RedirectURIs:            req.RedirectURIs,
		GrantTypes:              req.GrantTypes,
		ResponseTypes:           req.ResponseTypes,
		TokenEndpointAuthMethod: req.TokenEndpointAuthMethod,
		IsCIMD:                  false,
	})
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to register client")
		return
	}

	writeOAuthJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  client.ClientID,
		"client_name":                client.ClientName,
		"redirect_uris":              client.RedirectURIs,
		"grant_types":                client.GrantTypes,
		"response_types":             client.ResponseTypes,
		"token_endpoint_auth_method": client.TokenEndpointAuthMethod,
		"client_id_issued_at":        client.CreatedAt.Unix(),
	})
}

type oauthConsentViewData struct {
	ClientID            string
	ClientName          string
	IsCIMD              bool
	RedirectURI         string
	RedirectHost        string
	ResponseType        string
	Scope               string
	State               string
	CodeChallenge       string
	CodeChallengeMethod string
	Resource            string
}

// GET /oauth/authorize
func (s *Server) handleOAuthAuthorizeGet(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	if user == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}

	q := r.URL.Query()
	clientID := strings.TrimSpace(q.Get("client_id"))
	redirectURI := strings.TrimSpace(q.Get("redirect_uri"))
	responseType := strings.TrimSpace(q.Get("response_type"))
	scope := strings.TrimSpace(q.Get("scope"))
	if scope == "" {
		scope = oauthDefaultScope
	}
	state := q.Get("state")
	codeChallenge := strings.TrimSpace(q.Get("code_challenge"))
	codeChallengeMethod := strings.TrimSpace(q.Get("code_challenge_method"))
	resource := strings.TrimSpace(q.Get("resource"))

	if !isOwnResource(s.requestBaseURL(r), resource) {
		http.Error(w, "invalid_target: resource does not identify this server", http.StatusBadRequest)
		return
	}
	client, errMsg := s.resolveAndValidateAuthorizeRequest(r.Context(), clientID, redirectURI, responseType, codeChallenge, codeChallengeMethod)
	if errMsg != "" {
		http.Error(w, errMsg, http.StatusBadRequest)
		return
	}

	accounts, err := s.Store.ListAccountsForUser(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Failed to load workspaces", http.StatusInternalServerError)
		return
	}

	parsedRedir, _ := url.Parse(redirectURI)
	redirHost := redirectURI
	if parsedRedir != nil && parsedRedir.Host != "" {
		redirHost = parsedRedir.Scheme + "://" + parsedRedir.Host
	}

	clientName := client.ClientName
	if clientName == "" {
		clientName = friendlyOAuthClientName(client.ClientID, redirectURI)
	}

	s.renderPage(w, "base.html", "auth/oauth_consent.html", PageData{
		Title:    "Authorize " + clientName + " — StockSlip",
		User:     user,
		Accounts: accounts,
		Data: oauthConsentViewData{
			ClientID:            client.ClientID,
			ClientName:          clientName,
			IsCIMD:              client.IsCIMD,
			RedirectURI:         redirectURI,
			RedirectHost:        redirHost,
			ResponseType:        responseType,
			Scope:               scope,
			State:               state,
			CodeChallenge:       codeChallenge,
			CodeChallengeMethod: codeChallengeMethod,
			Resource:            resource,
		},
	})
}

// POST /oauth/authorize
func (s *Server) handleOAuthAuthorizePost(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	if user == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}

	clientID := strings.TrimSpace(r.FormValue("client_id"))
	redirectURI := strings.TrimSpace(r.FormValue("redirect_uri"))
	responseType := strings.TrimSpace(r.FormValue("response_type"))
	scope := strings.TrimSpace(r.FormValue("scope"))
	if scope == "" {
		scope = oauthDefaultScope
	}
	state := r.FormValue("state")
	codeChallenge := strings.TrimSpace(r.FormValue("code_challenge"))
	codeChallengeMethod := strings.TrimSpace(r.FormValue("code_challenge_method"))
	resource := strings.TrimSpace(r.FormValue("resource"))
	decision := strings.TrimSpace(r.FormValue("decision"))
	accountID := parseInt64(r.FormValue("account_id"))

	if !isOwnResource(s.requestBaseURL(r), resource) {
		http.Error(w, "invalid_target: resource does not identify this server", http.StatusBadRequest)
		return
	}
	client, errMsg := s.resolveAndValidateAuthorizeRequest(r.Context(), clientID, redirectURI, responseType, codeChallenge, codeChallengeMethod)
	if errMsg != "" {
		http.Error(w, errMsg, http.StatusBadRequest)
		return
	}

	issuer := s.requestBaseURL(r)

	if decision != "approve" {
		target := appendOAuthRedirectParams(redirectURI, map[string]string{
			"error":             "access_denied",
			"error_description": "User denied authorization",
			"state":             state,
			"iss":               issuer,
		})
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	acc, err := s.Store.GetAccountMembershipByID(r.Context(), accountID, user.ID)
	if err != nil || acc == nil {
		http.Error(w, "Selected workspace account not found or access denied", http.StatusForbidden)
		return
	}

	// An OAuth grant must satisfy the same workspace policy as the web panel.
	tenant, err := s.Store.GetAccountForUser(r.Context(), acc.Slug, user.ID)
	if err != nil || tenant == nil {
		http.Error(w, "Selected workspace account not found or access denied", http.StatusForbidden)
		return
	}
	sess := auth.CurrentSession(r.Context())
	if msg := auth.GoogleSignInViolation(r.Context(), s.Store, tenant, user, sess); msg != "" {
		http.Error(w, msg, http.StatusForbidden)
		return
	}
	if auth.NeedsAdminMFA(tenant, sess) {
		retry := url.Values{}
		for k, v := range map[string]string{
			"client_id": clientID, "redirect_uri": redirectURI, "response_type": responseType, "scope": scope,
			"state": state, "code_challenge": codeChallenge, "code_challenge_method": codeChallengeMethod, "resource": resource,
		} {
			if v != "" {
				retry.Set(k, v)
			}
		}
		http.Redirect(w, r, "/account/security?mfa_required=1&tenant="+url.QueryEscape(tenant.Name)+
			"&next="+url.QueryEscape("/oauth/authorize?"+retry.Encode()), http.StatusSeeOther)
		return
	}

	rawCode, err := randomHexToken(32)
	if err != nil {
		http.Error(w, "Failed to issue authorization code", http.StatusInternalServerError)
		return
	}
	rawCode = "sp_code_" + rawCode

	err = s.Store.CreateOAuthAuthCode(r.Context(), models.OAuthAuthCode{
		CodeHash:            sha256Hex(rawCode),
		ClientID:            client.ClientID,
		UserID:              user.ID,
		AccountID:           acc.ID,
		RedirectURI:         redirectURI,
		CodeChallenge:       codeChallenge,
		CodeChallengeMethod: "S256",
		Resource:            resource,
		Scope:               scope,
		ExpiresAt:           time.Now().Add(oauthAuthCodeTTL),
	})
	if err != nil {
		http.Error(w, "Failed to persist authorization code", http.StatusInternalServerError)
		return
	}

	target := appendOAuthRedirectParams(redirectURI, map[string]string{
		"code":  rawCode,
		"state": state,
		"iss":   issuer,
	})
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// POST /oauth/token
func (s *Server) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	setOAuthCORSHeaders(w)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	if s.Store == nil {
		writeOAuthError(w, http.StatusServiceUnavailable, "server_error", "database store is not configured")
		return
	}

	params := parseOAuthTokenParams(r)
	grantType := strings.TrimSpace(params["grant_type"])

	switch grantType {
	case "authorization_code":
		s.handleOAuthGrantAuthCode(w, r, params)
	case "refresh_token":
		s.handleOAuthGrantRefreshToken(w, r, params)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "supported grant_types are authorization_code and refresh_token")
	}
}

func (s *Server) handleOAuthGrantAuthCode(w http.ResponseWriter, r *http.Request, params map[string]string) {
	code := strings.TrimSpace(params["code"])
	codeVerifier := strings.TrimSpace(params["code_verifier"])
	redirectURI := strings.TrimSpace(params["redirect_uri"])
	clientID := strings.TrimSpace(params["client_id"])
	resource := strings.TrimSpace(params["resource"])

	if code == "" || codeVerifier == "" || redirectURI == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "code, code_verifier, and redirect_uri are required")
		return
	}

	authCode, err := s.Store.ConsumeOAuthAuthCode(r.Context(), sha256Hex(code))
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to validate authorization code")
		return
	}
	if authCode == nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "authorization code is invalid, expired, or already used")
		return
	}

	if clientID != "" && authCode.ClientID != clientID {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "client_id does not match authorization code")
		return
	}
	if authCode.RedirectURI != redirectURI {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri does not match authorization code")
		return
	}
	if authCode.Resource != "" && resource != "" && normalizeResourceURI(authCode.Resource) != normalizeResourceURI(resource) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "resource does not match authorization code")
		return
	}
	if !verifyPKCES256(codeVerifier, authCode.CodeChallenge) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "PKCE code_verifier verification failed")
		return
	}

	accessHex, err := randomHexToken(32)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate access token")
		return
	}
	refreshHex, err := randomHexToken(32)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate refresh token")
		return
	}

	rawAccess := "sp_at_" + accessHex
	rawRefresh := "sp_rt_" + refreshHex
	now := time.Now()
	refreshExp := now.Add(oauthRefreshTokenTTL)

	effectiveResource := authCode.Resource
	if effectiveResource == "" {
		effectiveResource = resource
	}

	_, err = s.Store.CreateOAuthToken(r.Context(), models.OAuthToken{
		AccessTokenHash:  sha256Hex(rawAccess),
		RefreshTokenHash: sha256Hex(rawRefresh),
		ClientID:         authCode.ClientID,
		UserID:           authCode.UserID,
		AccountID:        authCode.AccountID,
		Resource:         effectiveResource,
		Scope:            authCode.Scope,
		ExpiresAt:        now.Add(oauthAccessTokenTTL),
		RefreshExpiresAt: &refreshExp,
	})
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to store token")
		return
	}

	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"access_token":  rawAccess,
		"token_type":    "Bearer",
		"expires_in":    int(oauthAccessTokenTTL.Seconds()),
		"refresh_token": rawRefresh,
		"scope":         authCode.Scope,
	})
}

func (s *Server) handleOAuthGrantRefreshToken(w http.ResponseWriter, r *http.Request, params map[string]string) {
	refreshToken := strings.TrimSpace(params["refresh_token"])
	clientID := strings.TrimSpace(params["client_id"])
	if refreshToken == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required")
		return
	}

	accessHex, err := randomHexToken(32)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate access token")
		return
	}
	refreshHex, err := randomHexToken(32)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate refresh token")
		return
	}

	rawAccess := "sp_at_" + accessHex
	rawRefresh := "sp_rt_" + refreshHex
	now := time.Now()

	rotated, err := s.Store.RotateOAuthRefreshToken(
		r.Context(),
		sha256Hex(refreshToken),
		clientID,
		sha256Hex(rawAccess),
		sha256Hex(rawRefresh),
		now.Add(oauthAccessTokenTTL),
		now.Add(oauthRefreshTokenTTL),
	)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", err.Error())
		return
	}
	if rotated == nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "refresh_token is invalid, expired, or revoked")
		return
	}

	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"access_token":  rawAccess,
		"token_type":    "Bearer",
		"expires_in":    int(oauthAccessTokenTTL.Seconds()),
		"refresh_token": rawRefresh,
		"scope":         rotated.Scope,
	})
}

// ValidateOAuthBearer validates a raw OAuth 2.1 Bearer access token and returns
// the bound StockSlip (userID, accountID, scope, resource).
func (s *Server) ValidateOAuthBearer(ctx context.Context, rawToken string) (userID, accountID int64, scope, resource string, err error) {
	if s.Store == nil {
		return 0, 0, "", "", errors.New("store unavailable")
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return 0, 0, "", "", errors.New("empty bearer token")
	}
	tok, err := s.Store.GetOAuthTokenByAccessHash(ctx, sha256Hex(rawToken))
	if err != nil {
		return 0, 0, "", "", err
	}
	if tok == nil {
		return 0, 0, "", "", errors.New("invalid or expired oauth token")
	}
	return tok.UserID, tok.AccountID, tok.Scope, tok.Resource, nil
}

// --- OAuth Validation & Crypto Helpers ---

func (s *Server) resolveAndValidateAuthorizeRequest(
	ctx context.Context,
	clientID, redirectURI, responseType, codeChallenge, codeChallengeMethod string,
) (*models.OAuthClient, string) {
	if responseType != "code" {
		return nil, "invalid_request: response_type must be 'code'"
	}
	if clientID == "" || redirectURI == "" {
		return nil, "invalid_request: client_id and redirect_uri are required"
	}
	if !isAllowedOAuthRedirectURIFormat(redirectURI) {
		return nil, "invalid_request: redirect_uri is not allowed"
	}
	if codeChallenge == "" {
		return nil, "invalid_request: PKCE code_challenge is required"
	}
	if codeChallengeMethod != "" && codeChallengeMethod != "S256" {
		return nil, "invalid_request: only PKCE code_challenge_method=S256 is supported"
	}

	var client *models.OAuthClient
	if s.Store != nil {
		var err error
		client, err = s.Store.GetOAuthClient(ctx, clientID)
		if err != nil {
			return nil, "server_error: failed to look up OAuth client"
		}
	}

	staleCIMD := client != nil && client.IsCIMD && !validateOAuthRedirectURI(client, redirectURI)
	if client == nil || staleCIMD {
		// Support CIMD (HTTPS URL client_id) or well-known MCP clients.
		if isCIMDClientID(clientID) {
			client = resolveCIMDClient(ctx, clientID, redirectURI)
			// Do not cache an empty result from an unreachable document.
			if client != nil && len(client.RedirectURIs) > 0 && s.Store != nil {
				_, _ = s.Store.UpsertOAuthClient(ctx, *client)
			}
		} else if isWellKnownMCPCallback(redirectURI) || isLoopbackRedirectURI(redirectURI) {
			client = &models.OAuthClient{
				ClientID:                clientID,
				ClientName:              friendlyOAuthClientName(clientID, redirectURI),
				RedirectURIs:            []string{redirectURI},
				GrantTypes:              []string{"authorization_code", "refresh_token"},
				ResponseTypes:           []string{"code"},
				TokenEndpointAuthMethod: "none",
			}
			if s.Store != nil {
				_, _ = s.Store.UpsertOAuthClient(ctx, *client)
			}
		}
	}

	if client == nil {
		return nil, "unauthorized_client: unknown client_id (register via /oauth/register or use an HTTPS CIMD client_id)"
	}
	if !validateOAuthRedirectURI(client, redirectURI) {
		return nil, "invalid_request: redirect_uri is not registered for this client"
	}
	return client, ""
}

func isCIMDClientID(clientID string) bool {
	u, err := url.Parse(clientID)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return false
	}
	return true
}

func resolveCIMDClient(ctx context.Context, clientID, redirectURI string) *models.OAuthClient {
	client := &models.OAuthClient{
		ClientID:                clientID,
		ClientName:              friendlyOAuthClientName(clientID, redirectURI),
		RedirectURIs:            []string{},
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		IsCIMD:                  true,
	}

	// Best-effort fetch of the Client ID Metadata Document (short timeout).
	fetchCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, clientID, nil)
	if err == nil {
		req.Header.Set("Accept", "application/json")
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var doc struct {
					ClientID     string   `json:"client_id"`
					ClientName   string   `json:"client_name"`
					RedirectURIs []string `json:"redirect_uris"`
				}
				if json.NewDecoder(io.LimitReader(resp.Body, 32<<10)).Decode(&doc) == nil {
					if doc.ClientID == "" || doc.ClientID == clientID {
						if strings.TrimSpace(doc.ClientName) != "" {
							client.ClientName = strings.TrimSpace(doc.ClientName)
						}
						for _, u := range doc.RedirectURIs {
							if isAllowedOAuthRedirectURIFormat(u) {
								client.RedirectURIs = append(client.RedirectURIs, u)
							}
						}
					}
				}
			}
		}
	}

	// If metadata document wasn't reachable or omitted loopback/well-known URI,
	// still allow trusted MCP callbacks and loopback redirects.
	if len(client.RedirectURIs) == 0 && (isWellKnownMCPCallback(redirectURI) || isLoopbackRedirectURI(redirectURI)) {
		client.RedirectURIs = []string{redirectURI}
	}
	return client
}

func friendlyOAuthClientName(clientID, redirectURI string) string {
	lower := strings.ToLower(clientID + " " + redirectURI)
	switch {
	case strings.Contains(lower, "chatgpt.com") || strings.Contains(lower, "openai.com"):
		return "ChatGPT"
	case strings.Contains(lower, "claude.ai") || strings.Contains(lower, "anthropic"):
		return "Claude"
	case isLoopbackRedirectURI(redirectURI):
		return "Claude Code / Local MCP Client"
	}
	if u, err := url.Parse(clientID); err == nil && u.Host != "" {
		return u.Host
	}
	return clientID
}

func isWellKnownMCPCallback(raw string) bool {
	return raw == oauthClaudeCallbackURI || raw == oauthChatGPTCallback
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func isLoopbackRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if u.Fragment != "" {
		return false
	}
	return isLoopbackHost(u.Hostname())
}

func isAllowedOAuthRedirectURIFormat(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme == "http" && isLoopbackHost(u.Hostname()) {
		return true
	}
	return false
}

// validateOAuthRedirectURI checks whether redirectURI is permitted for client.
// Supports exact matches, RFC 8252 port-agnostic loopback matching
// (http://127.0.0.1:<port>/..., http://localhost:<port>/..., http://[::1]:<port>/...),
// and the official Claude.ai / ChatGPT MCP OAuth callbacks.
func validateOAuthRedirectURI(client *models.OAuthClient, redirectURI string) bool {
	if !isAllowedOAuthRedirectURIFormat(redirectURI) {
		return false
	}
	if isWellKnownMCPCallback(redirectURI) {
		return true
	}
	if client == nil {
		return false
	}
	reqURL, err := url.Parse(redirectURI)
	if err != nil {
		return false
	}
	reqLoopback := reqURL.Scheme == "http" && isLoopbackHost(reqURL.Hostname())

	for _, registered := range client.RedirectURIs {
		if registered == redirectURI {
			return true
		}
		if reqLoopback {
			regURL, err := url.Parse(registered)
			if err == nil && regURL.Scheme == "http" && isLoopbackHost(regURL.Hostname()) {
				// RFC 8252 Section 7.3: loopback redirects match ignoring ephemeral port.
				if strings.EqualFold(regURL.Hostname(), reqURL.Hostname()) && regURL.Path == reqURL.Path {
					return true
				}
			}
		}
	}
	return false
}

// verifyPKCES256 verifies a PKCE S256 code_verifier against code_challenge (RFC 7636).
func verifyPKCES256(codeVerifier, codeChallenge string) bool {
	if len(codeVerifier) < 43 || len(codeVerifier) > 128 || codeChallenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(codeVerifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(codeChallenge)) == 1
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func appendOAuthRedirectParams(baseURI string, params map[string]string) string {
	u, err := url.Parse(baseURI)
	if err != nil {
		return baseURI
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// isOwnResource accepts an absent RFC 8707 resource, or one naming this server
// or its MCP endpoint.
func isOwnResource(base, resource string) bool {
	if resource == "" {
		return true
	}
	got := normalizeResourceURI(resource)
	return strings.EqualFold(got, base) || strings.EqualFold(got, base+"/mcp")
}

func normalizeResourceURI(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func parseOAuthTokenParams(r *http.Request) map[string]string {
	out := map[string]string{}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		var body map[string]any
		if json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&body) == nil {
			for k, v := range body {
				if s, ok := v.(string); ok {
					out[k] = s
				}
			}
		}
		return out
	}
	_ = r.ParseForm()
	for k, vals := range r.Form {
		if len(vals) > 0 {
			out[k] = vals[0]
		}
	}
	return out
}

func writeOAuthJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOAuthError(w http.ResponseWriter, status int, errCode, desc string) {
	writeOAuthJSON(w, status, map[string]string{
		"error":             errCode,
		"error_description": desc,
	})
}
