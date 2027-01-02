package services

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/store"
)

const (
	// OAuthScopeMCP is the single OAuth scope granting MCP access to a user's blkhole instance.
	OAuthScopeMCP = "mcp"

	DefaultOAuthMaxClients      = 500
	DefaultOAuthCodeTTL         = 60 * time.Second
	DefaultOAuthAccessTokenTTL  = 1 * time.Hour
	DefaultOAuthRefreshTokenTTL = 30 * 24 * time.Hour
	DefaultOAuthCSRFTokenTTL    = 10 * time.Minute

	maxOAuthPendingCodes = 1000
	maxRedirectURIs      = 10
	maxRedirectURILen    = 2048
	maxClientNameLen     = 128
	maxOAuthStateLen     = 512

	oauthAccessTokenPrefix = "blko_"
	oauthAccessHMACDomain  = "oauth_access."
	oauthCSRFHMACDomain    = "oauth_csrf."
)

// OAuthError represents an RFC 6749 / RFC 7591 / RFC 8707 protocol error.
// When Direct is true (invalid client_id or redirect_uri), callers must render
// an error page directly and never redirect.
type OAuthError struct {
	Code        string
	Description string
	Status      int
	Direct      bool
}

func (e *OAuthError) Error() string {
	if e.Description != "" {
		return e.Code + ": " + e.Description
	}
	return e.Code
}

// OAuthConfig configures the embedded OAuth 2.1 authorization server.
type OAuthConfig struct {
	Domain          string
	ClientsPath     string
	SessionKey      []byte
	MaxClients      int
	CodeTTL         time.Duration
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	CSRFTokenTTL    time.Duration
	Now             func() time.Time
}

// OAuthClientRegistrationRequest is the RFC 7591 Dynamic Client Registration payload.
type OAuthClientRegistrationRequest struct {
	ClientName              string   `json:"client_name,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	Scope                   string   `json:"scope,omitempty"`
}

// OAuthClient represents a registered public OAuth 2.1 client persisted in oauth_clients.json.
type OAuthClient struct {
	ClientID                string    `json:"client_id"`
	ClientName              string    `json:"client_name"`
	RedirectURIs            []string  `json:"redirect_uris"`
	GrantTypes              []string  `json:"grant_types"`
	ResponseTypes           []string  `json:"response_types"`
	TokenEndpointAuthMethod string    `json:"token_endpoint_auth_method"`
	CreatedAt               time.Time `json:"created_at"`
	LastUsedAt              time.Time `json:"last_used_at"`
}

// OAuthAuthorizeParams captures the validated parameters of an /oauth/authorize request.
type OAuthAuthorizeParams struct {
	ClientID            string
	RedirectURI         string
	ResponseType        string
	CodeChallenge       string
	CodeChallengeMethod string
	Scope               string
	State               string
	Resource            string
}

// OAuthTokenResponse is the RFC 6749 JSON response from POST /oauth/token.
type OAuthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope"`
}

// OAuthService implements blkhole's OAuth 2.1 DCR, PKCE authorization code, token rotation,
// and stateless access token verification.
type OAuthService interface {
	Issuer() string
	Resource() string
	ResourceMetadataURL() string

	RegisterClient(req OAuthClientRegistrationRequest) (OAuthClient, error)
	GetClient(clientID string) (OAuthClient, bool)

	ValidateAuthorizeRequest(params OAuthAuthorizeParams) (OAuthClient, OAuthAuthorizeParams, error)
	IssueCSRFToken(sessionCookie string, params OAuthAuthorizeParams) (string, error)
	VerifyCSRFToken(token, sessionCookie string, params OAuthAuthorizeParams) bool

	CreateAuthorizationCode(session VerifiedSession, params OAuthAuthorizeParams) (string, error)
	ExchangeAuthorizationCode(clientID, redirectURI, code, codeVerifier, resource string) (OAuthTokenResponse, error)
	ExchangeRefreshToken(clientID, refreshToken, resource string) (OAuthTokenResponse, error)
	VerifyAccessToken(token string) (string, bool)
}

type oauthAuthCode struct {
	clientID      string
	clientName    string
	allowRefresh  bool
	redirectURI   string
	codeChallenge string
	username      string
	userID        string
	authRevision  uint64
	scope         string
	resource      string
	createdAt     time.Time
	expiresAt     time.Time
}

type oauthAccessTokenPayload struct {
	Username     string `json:"u"`
	UserID       string `json:"uid"`
	AuthRevision uint64 `json:"rev"`
	GrantID      string `json:"gid"`
	ClientID     string `json:"cid"`
	Audience     string `json:"aud"`
	Scope        string `json:"scope"`
	IssuedAt     int64  `json:"iat"`
	ExpiresAt    int64  `json:"exp"`
}

type oauthClientsFile struct {
	Clients []OAuthClient `json:"clients"`
}

type oauthService struct {
	store       *store.Store
	domain      string
	issuer      string
	resource    string
	clientsPath string
	sessionKey  []byte
	maxClients  int
	codeTTL     time.Duration
	accessTTL   time.Duration
	refreshTTL  time.Duration
	csrfTTL     time.Duration
	now         func() time.Time

	clientsMu          sync.Mutex
	clients            map[string]OAuthClient
	clientsPersistedAt time.Time

	codesMu sync.Mutex
	codes   map[string]oauthAuthCode
}

// NewOAuthService initializes the OAuth 2.1 service and loads any persisted DCR clients.
func NewOAuthService(st *store.Store, cfg OAuthConfig) (OAuthService, error) {
	if st == nil {
		return nil, fmt.Errorf("store is required")
	}
	domain := strings.TrimSuffix(strings.TrimSpace(cfg.Domain), ".")
	if domain == "" || isLocalhostRP(domain) {
		return nil, fmt.Errorf("standalone HTTPS domain is required for OAuth")
	}
	if len(cfg.SessionKey) < 32 {
		return nil, fmt.Errorf("session key must be at least 32 bytes")
	}
	clientsPath := strings.TrimSpace(cfg.ClientsPath)
	if clientsPath == "" {
		clientsPath = st.Paths().OAuthClientsPath
	}
	if cfg.MaxClients <= 0 {
		cfg.MaxClients = DefaultOAuthMaxClients
	}
	if cfg.CodeTTL <= 0 {
		cfg.CodeTTL = DefaultOAuthCodeTTL
	}
	if cfg.AccessTokenTTL <= 0 {
		cfg.AccessTokenTTL = DefaultOAuthAccessTokenTTL
	}
	if cfg.RefreshTokenTTL <= 0 {
		cfg.RefreshTokenTTL = DefaultOAuthRefreshTokenTTL
	}
	if cfg.CSRFTokenTTL <= 0 {
		cfg.CSRFTokenTTL = DefaultOAuthCSRFTokenTTL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	issuer := "https://" + domain
	svc := &oauthService{
		store:       st,
		domain:      domain,
		issuer:      issuer,
		resource:    issuer + "/mcp",
		clientsPath: clientsPath,
		sessionKey:  slices.Clone(cfg.SessionKey),
		maxClients:  cfg.MaxClients,
		codeTTL:     cfg.CodeTTL,
		accessTTL:   cfg.AccessTokenTTL,
		refreshTTL:  cfg.RefreshTokenTTL,
		csrfTTL:     cfg.CSRFTokenTTL,
		now:         cfg.Now,
		clients:     make(map[string]OAuthClient),
		codes:       make(map[string]oauthAuthCode),
	}

	if err := svc.loadClientsFromDisk(); err != nil {
		return nil, err
	}
	return svc, nil
}

func (s *oauthService) Issuer() string   { return s.issuer }
func (s *oauthService) Resource() string { return s.resource }
func (s *oauthService) ResourceMetadataURL() string {
	return s.issuer + "/.well-known/oauth-protected-resource"
}

// ValidateOAuthRedirectURI strictly validates an OAuth 2.1 redirect URI:
// only https:// or loopback http://127.0.0.1[:port] / http://localhost[:port],
// rejecting fragments (#), wildcards (*), credentials, and non-HTTP(S) schemes.
func ValidateOAuthRedirectURI(raw string) error {
	if raw == "" || len(raw) > maxRedirectURILen {
		return &OAuthError{Code: "invalid_redirect_uri", Description: "redirect_uri is empty or too long", Status: http.StatusBadRequest}
	}
	if strings.ContainsAny(raw, " \t\r\n\x00") || strings.Contains(raw, "#") || strings.Contains(raw, "*") {
		return &OAuthError{Code: "invalid_redirect_uri", Description: "redirect_uri contains forbidden characters, fragments, or wildcards", Status: http.StatusBadRequest}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return &OAuthError{Code: "invalid_redirect_uri", Description: "redirect_uri must be a valid URL without credentials or fragments", Status: http.StatusBadRequest}
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return &OAuthError{Code: "invalid_redirect_uri", Description: "redirect_uri must include a host", Status: http.StatusBadRequest}
	}
	if port := u.Port(); port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return &OAuthError{Code: "invalid_redirect_uri", Description: "redirect_uri port is invalid", Status: http.StatusBadRequest}
		}
	}

	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if host == "127.0.0.1" || host == "localhost" {
			return nil
		}
		return &OAuthError{Code: "invalid_redirect_uri", Description: "plain http redirect_uri is only allowed for 127.0.0.1 or localhost", Status: http.StatusBadRequest}
	default:
		return &OAuthError{Code: "invalid_redirect_uri", Description: "redirect_uri must use https or loopback http", Status: http.StatusBadRequest}
	}
}

// RegisterClient validates and persists a public OAuth 2.1 client via RFC 7591 DCR.
func (s *oauthService) RegisterClient(req OAuthClientRegistrationRequest) (OAuthClient, error) {
	// Only public clients (token_endpoint_auth_method=none) are supported.
	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	}
	if authMethod != "none" {
		return OAuthClient{}, &OAuthError{
			Code:        "invalid_client_metadata",
			Description: "only public clients (token_endpoint_auth_method=none) are supported",
			Status:      http.StatusBadRequest,
		}
	}

	// Validate grant_types (default: authorization_code + refresh_token).
	grantTypes := req.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	} else {
		hasAuthCode := false
		seen := make(map[string]struct{}, len(grantTypes))
		dedup := make([]string, 0, len(grantTypes))
		for _, gt := range grantTypes {
			switch gt {
			case "authorization_code":
				hasAuthCode = true
			case "refresh_token":
			default:
				return OAuthClient{}, &OAuthError{
					Code:        "invalid_client_metadata",
					Description: fmt.Sprintf("unsupported grant_type %q", gt),
					Status:      http.StatusBadRequest,
				}
			}
			if _, ok := seen[gt]; !ok {
				seen[gt] = struct{}{}
				dedup = append(dedup, gt)
			}
		}
		if !hasAuthCode {
			return OAuthClient{}, &OAuthError{
				Code:        "invalid_client_metadata",
				Description: "grant_types must include authorization_code",
				Status:      http.StatusBadRequest,
			}
		}
		grantTypes = dedup
	}

	// Validate response_types (default: code).
	responseTypes := req.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	} else {
		for _, rt := range responseTypes {
			if rt != "code" {
				return OAuthClient{}, &OAuthError{
					Code:        "invalid_client_metadata",
					Description: fmt.Sprintf("unsupported response_type %q", rt),
					Status:      http.StatusBadRequest,
				}
			}
		}
		responseTypes = []string{"code"}
	}

	// Validate redirect_uris strictly and deduplicate.
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > maxRedirectURIs {
		return OAuthClient{}, &OAuthError{
			Code:        "invalid_redirect_uri",
			Description: fmt.Sprintf("redirect_uris must contain between 1 and %d entries", maxRedirectURIs),
			Status:      http.StatusBadRequest,
		}
	}
	seenURIs := make(map[string]struct{}, len(req.RedirectURIs))
	redirectURIs := make([]string, 0, len(req.RedirectURIs))
	for _, raw := range req.RedirectURIs {
		if err := ValidateOAuthRedirectURI(raw); err != nil {
			return OAuthClient{}, err
		}
		if _, dup := seenURIs[raw]; !dup {
			seenURIs[raw] = struct{}{}
			redirectURIs = append(redirectURIs, raw)
		}
	}

	clientIDRand, err := randomBase64URL(18)
	if err != nil {
		return OAuthClient{}, err
	}
	now := s.now().UTC()
	client := OAuthClient{
		ClientID:                "blkc_" + clientIDRand,
		ClientName:              sanitizeClientName(req.ClientName),
		RedirectURIs:            redirectURIs,
		GrantTypes:              grantTypes,
		ResponseTypes:           responseTypes,
		TokenEndpointAuthMethod: "none",
		CreatedAt:               now,
		LastUsedAt:              now,
	}

	// Collect clients referenced by active unexpired grants or pending authorization codes before acquiring clientsMu.
	activeClients := s.protectedClientIDs(now)

	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()

	// Evict least-recently-used idle clients if at capacity; never evict clients with active grants.
	evicted := make([]OAuthClient, 0)
	for len(s.clients) >= s.maxClients {
		lruID, ok := findLRUClientID(s.clients, activeClients)
		if !ok {
			for _, c := range evicted {
				s.clients[c.ClientID] = c
			}
			return OAuthClient{}, &OAuthError{
				Code:        "server_error",
				Description: "client registration capacity reached",
				Status:      http.StatusServiceUnavailable,
			}
		}
		evicted = append(evicted, s.clients[lruID])
		delete(s.clients, lruID)
	}
	s.clients[client.ClientID] = client

	if err := s.persistClientsLocked(); err != nil && !errors.Is(err, store.ErrDirSync) {
		delete(s.clients, client.ClientID)
		for _, c := range evicted {
			s.clients[c.ClientID] = c
		}
		return OAuthClient{}, fmt.Errorf("persist oauth clients: %w", err)
	}
	s.clientsPersistedAt = now

	return cloneOAuthClient(client), nil
}

// GetClient looks up a registered OAuth client by client_id.
func (s *oauthService) GetClient(clientID string) (OAuthClient, bool) {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	c, ok := s.clients[clientID]
	if !ok {
		return OAuthClient{}, false
	}
	return cloneOAuthClient(c), true
}

// ValidateAuthorizeRequest validates /oauth/authorize parameters per OAuth 2.1, PKCE S256, and RFC 8707.
func (s *oauthService) ValidateAuthorizeRequest(params OAuthAuthorizeParams) (OAuthClient, OAuthAuthorizeParams, error) {
	// Verify client_id and exact redirect_uri BEFORE emitting any redirectable error.
	if strings.TrimSpace(params.ClientID) == "" {
		return OAuthClient{}, OAuthAuthorizeParams{}, &OAuthError{
			Code: "invalid_request", Description: "client_id is required", Status: http.StatusBadRequest, Direct: true,
		}
	}
	client, ok := s.GetClient(params.ClientID)
	if !ok {
		return OAuthClient{}, OAuthAuthorizeParams{}, &OAuthError{
			Code: "invalid_client", Description: "unknown client_id", Status: http.StatusBadRequest, Direct: true,
		}
	}
	if params.RedirectURI == "" || !slices.Contains(client.RedirectURIs, params.RedirectURI) {
		return OAuthClient{}, OAuthAuthorizeParams{}, &OAuthError{
			Code: "invalid_request", Description: "redirect_uri is missing or does not match client registration", Status: http.StatusBadRequest, Direct: true,
		}
	}

	if len(params.State) > maxOAuthStateLen {
		return client, params, &OAuthError{
			Code: "invalid_request", Description: "state exceeds maximum length", Status: http.StatusBadRequest,
		}
	}
	if params.ResponseType != "code" {
		return client, params, &OAuthError{
			Code: "unsupported_response_type", Description: "only response_type=code is supported", Status: http.StatusBadRequest,
		}
	}
	if params.CodeChallengeMethod != "S256" {
		return client, params, &OAuthError{
			Code: "invalid_request", Description: "code_challenge_method must be S256", Status: http.StatusBadRequest,
		}
	}
	if !isValidPKCEChallenge(params.CodeChallenge) {
		return client, params, &OAuthError{
			Code: "invalid_request", Description: "code_challenge is missing or invalid", Status: http.StatusBadRequest,
		}
	}

	scope, err := normalizeOAuthScope(params.Scope)
	if err != nil {
		return client, params, err
	}
	params.Scope = scope

	if params.Resource != "" && params.Resource != s.resource {
		return client, params, &OAuthError{
			Code: "invalid_target", Description: "resource does not match this MCP endpoint", Status: http.StatusBadRequest,
		}
	}

	s.touchClient(client.ClientID)
	return client, params, nil
}

// IssueCSRFToken mints a session- and parameter-bound HMAC CSRF token for the consent form.
func (s *oauthService) IssueCSRFToken(sessionCookie string, params OAuthAuthorizeParams) (string, error) {
	if sessionCookie == "" {
		return "", fmt.Errorf("session cookie is required")
	}
	nonce, err := randomBase64URL(16)
	if err != nil {
		return "", err
	}
	exp := s.now().Add(s.csrfTTL).Unix()
	meta := base64.RawURLEncoding.EncodeToString([]byte(nonce + "." + strconv.FormatInt(exp, 10)))
	sig := base64.RawURLEncoding.EncodeToString(s.computeCSRFMAC(sessionCookie, params, meta))
	return meta + "." + sig, nil
}

// VerifyCSRFToken validates a consent form CSRF token in constant time against session and params.
func (s *oauthService) VerifyCSRFToken(token, sessionCookie string, params OAuthAuthorizeParams) bool {
	if token == "" || sessionCookie == "" {
		return false
	}
	meta, sigB64, ok := strings.Cut(token, ".")
	if !ok || meta == "" || sigB64 == "" {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return false
	}
	expected := s.computeCSRFMAC(sessionCookie, params, meta)
	if !hmac.Equal(sig, expected) {
		return false
	}
	rawMeta, err := base64.RawURLEncoding.DecodeString(meta)
	if err != nil {
		return false
	}
	_, expStr, ok := strings.Cut(string(rawMeta), ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || s.now().Unix() >= exp {
		return false
	}
	return true
}

func (s *oauthService) computeCSRFMAC(sessionCookie string, params OAuthAuthorizeParams, meta string) []byte {
	msg := strings.Join([]string{
		oauthCSRFHMACDomain,
		sessionCookie,
		params.ClientID,
		params.RedirectURI,
		params.CodeChallenge,
		params.Scope,
		params.Resource,
		params.State,
		meta,
	}, "\x00")
	return computeHMAC(s.sessionKey, msg)
}

// CreateAuthorizationCode issues a single-use, RAM-only authorization code (60s TTL)
// bound to the verified session's UserID and AuthRevision.
func (s *oauthService) CreateAuthorizationCode(session VerifiedSession, params OAuthAuthorizeParams) (string, error) {
	if session.Username == "" || session.AuthRevision == 0 {
		return "", ErrSessionInvalid
	}
	_, auth, err := s.store.GetUser(session.Username)
	if err != nil || len(auth.WebAuthn.Passkeys) == 0 || auth.WebAuthn.UserID == "" {
		return "", ErrSessionInvalid
	}
	if session.UserID != "" && auth.WebAuthn.UserID != session.UserID {
		return "", ErrSessionInvalid
	}
	if auth.AuthRevision != session.AuthRevision {
		return "", ErrSessionInvalid
	}

	clientName := "MCP Client"
	allowRefresh := false
	if client, exists := s.GetClient(params.ClientID); exists {
		if client.ClientName != "" {
			clientName = client.ClientName
		}
		allowRefresh = slices.Contains(client.GrantTypes, "refresh_token")
	}

	code, err := randomBase64URL(32)
	if err != nil {
		return "", err
	}
	now := s.now().UTC()
	entry := oauthAuthCode{
		clientID:      params.ClientID,
		clientName:    clientName,
		allowRefresh:  allowRefresh,
		redirectURI:   params.RedirectURI,
		codeChallenge: params.CodeChallenge,
		username:      session.Username,
		userID:        auth.WebAuthn.UserID,
		authRevision:  auth.AuthRevision,
		scope:         params.Scope,
		resource:      params.Resource,
		createdAt:     now,
		expiresAt:     now.Add(s.codeTTL),
	}

	s.codesMu.Lock()
	s.pruneExpiredCodesLocked(now)
	for len(s.codes) >= maxOAuthPendingCodes {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, v := range s.codes {
			if first || v.createdAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.createdAt
				first = false
			}
		}
		if !first {
			delete(s.codes, oldestKey)
		} else {
			break
		}
	}
	s.codes[code] = entry
	s.codesMu.Unlock()

	return code, nil
}

// ExchangeAuthorizationCode atomically consumes a single-use code, verifies PKCE S256,
// persists the refresh grant in auth.yml, and mints an access + refresh token pair.
func (s *oauthService) ExchangeAuthorizationCode(clientID, redirectURI, code, codeVerifier, resource string) (OAuthTokenResponse, error) {
	if code == "" || clientID == "" || redirectURI == "" || codeVerifier == "" {
		return OAuthTokenResponse{}, &OAuthError{
			Code: "invalid_request", Description: "code, client_id, redirect_uri, and code_verifier are required", Status: http.StatusBadRequest,
		}
	}
	if resource != "" && resource != s.resource {
		return OAuthTokenResponse{}, &OAuthError{
			Code: "invalid_target", Description: "resource does not match this MCP endpoint", Status: http.StatusBadRequest,
		}
	}

	// Atomically pop the code before any checks so failed attempts cannot replay or brute-force it.
	now := s.now().UTC()
	s.codesMu.Lock()
	s.pruneExpiredCodesLocked(now)
	entry, ok := s.codes[code]
	if ok {
		delete(s.codes, code)
	}
	s.codesMu.Unlock()

	if !ok || !now.Before(entry.expiresAt) {
		return OAuthTokenResponse{}, &OAuthError{
			Code: "invalid_grant", Description: "authorization code is invalid or expired", Status: http.StatusBadRequest,
		}
	}
	if entry.clientID != clientID || entry.redirectURI != redirectURI {
		return OAuthTokenResponse{}, &OAuthError{
			Code: "invalid_grant", Description: "client_id or redirect_uri does not match authorization request", Status: http.StatusBadRequest,
		}
	}
	if entry.resource != "" && resource != "" && resource != entry.resource {
		return OAuthTokenResponse{}, &OAuthError{
			Code: "invalid_target", Description: "resource does not match authorization request", Status: http.StatusBadRequest,
		}
	}
	if !verifyPKCES256(codeVerifier, entry.codeChallenge) {
		return OAuthTokenResponse{}, &OAuthError{
			Code: "invalid_grant", Description: "PKCE code_verifier verification failed", Status: http.StatusBadRequest,
		}
	}

	grantIDHex, err := randomHex(12)
	if err != nil {
		return OAuthTokenResponse{}, err
	}
	grantID := "g_" + grantIDHex

	clientName := entry.clientName
	if clientName == "" {
		clientName = "MCP Client"
	}
	allowRefresh := entry.allowRefresh
	if client, exists := s.GetClient(clientID); exists {
		if client.ClientName != "" {
			clientName = client.ClientName
		}
		allowRefresh = slices.Contains(client.GrantTypes, "refresh_token")
		s.touchClient(clientID)
	}

	var refreshToken, refreshHash string
	grantExpiry := now.Add(s.accessTTL)
	if allowRefresh {
		refreshRand, err := randomBase64URL(32)
		if err != nil {
			return OAuthTokenResponse{}, err
		}
		refreshToken = "blkr_" + refreshRand
		refreshHash = store.HashMCPToken(refreshToken)
		grantExpiry = now.Add(s.refreshTTL)
	}

	grant := config.OAuthGrant{
		ID:               grantID,
		ClientID:         clientID,
		ClientName:       clientName,
		RefreshTokenHash: refreshHash,
		Scope:            entry.scope,
		CreatedAt:        now,
		ExpiresAt:        grantExpiry,
		LastUsedAt:       now,
	}
	// Atomically verify UserID and AuthRevision under entry.mu while persisting the grant.
	if err := s.store.AddOAuthGrant(entry.username, entry.userID, entry.authRevision, grant); err != nil && !errors.Is(err, store.ErrDirSync) {
		if errors.Is(err, store.ErrOAuthSessionStale) || errors.Is(err, store.ErrUserNotFound) {
			return OAuthTokenResponse{}, &OAuthError{
				Code: "invalid_grant", Description: "account session is no longer valid", Status: http.StatusBadRequest,
			}
		}
		return OAuthTokenResponse{}, fmt.Errorf("persist oauth grant: %w", err)
	}

	accessToken, err := s.signAccessToken(entry.username, entry.userID, entry.authRevision, grant.ID, clientID, grant.Scope, now)
	if err != nil {
		return OAuthTokenResponse{}, err
	}

	return OAuthTokenResponse{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresIn:    int64(s.accessTTL.Seconds()),
		RefreshToken: refreshToken,
		Scope:        grant.Scope,
	}, nil
}

// ExchangeRefreshToken atomically rotates a refresh token and mints a fresh access + refresh pair.
func (s *oauthService) ExchangeRefreshToken(clientID, refreshToken, resource string) (OAuthTokenResponse, error) {
	if clientID == "" || refreshToken == "" {
		return OAuthTokenResponse{}, &OAuthError{
			Code: "invalid_request", Description: "client_id and refresh_token are required", Status: http.StatusBadRequest,
		}
	}
	if resource != "" && resource != s.resource {
		return OAuthTokenResponse{}, &OAuthError{
			Code: "invalid_target", Description: "resource does not match this MCP endpoint", Status: http.StatusBadRequest,
		}
	}
	if client, exists := s.GetClient(clientID); exists && !slices.Contains(client.GrantTypes, "refresh_token") {
		return OAuthTokenResponse{}, &OAuthError{
			Code: "unauthorized_client", Description: "client is not authorized for refresh_token grant", Status: http.StatusBadRequest,
		}
	}

	refreshRand, err := randomBase64URL(32)
	if err != nil {
		return OAuthTokenResponse{}, err
	}
	newRefreshToken := "blkr_" + refreshRand
	now := s.now().UTC()

	username, auth, grant, err := s.store.RotateOAuthRefreshToken(clientID, refreshToken, newRefreshToken, now.Add(s.refreshTTL))
	if err != nil && !errors.Is(err, store.ErrDirSync) {
		switch {
		case errors.Is(err, store.ErrOAuthReplay):
			if err != store.ErrOAuthReplay {
				log.Printf("oauth: refresh replay revocation persistence warning for client %q: %v", clientID, err)
			}
			return OAuthTokenResponse{}, &OAuthError{
				Code: "invalid_grant", Description: "refresh token is invalid, expired, or revoked", Status: http.StatusBadRequest,
			}
		case errors.Is(err, store.ErrOAuthGrantNotFound),
			errors.Is(err, store.ErrOAuthGrantExpired),
			errors.Is(err, store.ErrOAuthClientMismatch):
			return OAuthTokenResponse{}, &OAuthError{
				Code: "invalid_grant", Description: "refresh token is invalid, expired, or revoked", Status: http.StatusBadRequest,
			}
		default:
			return OAuthTokenResponse{}, fmt.Errorf("rotate oauth refresh token: %w", err)
		}
	}

	s.touchClient(clientID)

	accessToken, err := s.signAccessToken(username, auth.WebAuthn.UserID, auth.AuthRevision, grant.ID, grant.ClientID, grant.Scope, now)
	if err != nil {
		return OAuthTokenResponse{}, err
	}

	return OAuthTokenResponse{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresIn:    int64(s.accessTTL.Seconds()),
		RefreshToken: newRefreshToken,
		Scope:        grant.Scope,
	}, nil
}

// VerifyAccessToken validates a stateless HMAC-SHA256 OAuth access token without disk writes.
func (s *oauthService) VerifyAccessToken(token string) (string, bool) {
	body, ok := strings.CutPrefix(token, oauthAccessTokenPrefix)
	if !ok || body == "" {
		return "", false
	}
	encoded, sigB64, ok := strings.Cut(body, ".")
	if !ok || encoded == "" || sigB64 == "" {
		return "", false
	}

	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return "", false
	}
	expected := computeHMAC(s.sessionKey, oauthAccessHMACDomain+encoded)
	if !hmac.Equal(sig, expected) {
		return "", false
	}

	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", false
	}
	var payload oauthAccessTokenPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", false
	}

	now := s.now().UTC()
	if payload.Username == "" || payload.UserID == "" || payload.GrantID == "" || payload.ClientID == "" {
		return "", false
	}
	if payload.ExpiresAt <= now.Unix() {
		return "", false
	}
	if payload.Audience != s.resource || payload.Scope != OAuthScopeMCP {
		return "", false
	}

	_, auth, err := s.store.GetUser(payload.Username)
	if err != nil || len(auth.WebAuthn.Passkeys) == 0 {
		return "", false
	}
	if auth.WebAuthn.UserID != payload.UserID || auth.AuthRevision != payload.AuthRevision {
		return "", false
	}

	// Confirm the referenced grant still exists and has not expired (instant revocation).
	for _, g := range auth.OAuth.Grants {
		if g.ID == payload.GrantID && g.ClientID == payload.ClientID {
			if !g.ExpiresAt.IsZero() && !now.Before(g.ExpiresAt) {
				return "", false
			}
			return payload.Username, true
		}
	}
	return "", false
}

func (s *oauthService) signAccessToken(username, userID string, authRevision uint64, grantID, clientID, scope string, now time.Time) (string, error) {
	payload := oauthAccessTokenPayload{
		Username:     username,
		UserID:       userID,
		AuthRevision: authRevision,
		GrantID:      grantID,
		ClientID:     clientID,
		Audience:     s.resource,
		Scope:        scope,
		IssuedAt:     now.Unix(),
		ExpiresAt:    now.Add(s.accessTTL).Unix(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal oauth access token: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	sig := base64.RawURLEncoding.EncodeToString(computeHMAC(s.sessionKey, oauthAccessHMACDomain+encoded))
	return oauthAccessTokenPrefix + encoded + "." + sig, nil
}

func (s *oauthService) pruneExpiredCodesLocked(now time.Time) {
	for k, c := range s.codes {
		if !now.Before(c.expiresAt) {
			delete(s.codes, k)
		}
	}
}

func (s *oauthService) touchClient(clientID string) {
	now := s.now().UTC()
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	c, ok := s.clients[clientID]
	if !ok {
		return
	}
	c.LastUsedAt = now
	s.clients[clientID] = c
	if s.clientsPersistedAt.IsZero() || now.Sub(s.clientsPersistedAt) >= time.Hour {
		if err := s.persistClientsLocked(); err != nil && !errors.Is(err, store.ErrDirSync) {
			log.Printf("oauth: failed to persist client last_used_at: %v", err)
			return
		}
		s.clientsPersistedAt = now
	}
}

func (s *oauthService) protectedClientIDs(now time.Time) map[string]struct{} {
	active := make(map[string]struct{})
	for _, u := range s.store.SnapshotUsers() {
		if u.Auth == nil {
			continue
		}
		for _, g := range u.Auth.OAuth.Grants {
			if g.ClientID == "" {
				continue
			}
			if g.ExpiresAt.IsZero() || now.Before(g.ExpiresAt) {
				active[g.ClientID] = struct{}{}
			}
		}
	}
	s.codesMu.Lock()
	s.pruneExpiredCodesLocked(now)
	for _, c := range s.codes {
		if c.clientID != "" {
			active[c.clientID] = struct{}{}
		}
	}
	s.codesMu.Unlock()
	return active
}

func (s *oauthService) loadClientsFromDisk() error {
	data, err := os.ReadFile(s.clientsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %q: %w", s.clientsPath, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	var file oauthClientsFile
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("parse %q: %w", s.clientsPath, err)
	}
	for _, c := range file.Clients {
		if c.ClientID == "" {
			continue
		}
		s.clients[c.ClientID] = c
	}
	s.clientsPersistedAt = s.now().UTC()
	return nil
}

func (s *oauthService) persistClientsLocked() error {
	list := make([]OAuthClient, 0, len(s.clients))
	for _, c := range s.clients {
		list = append(list, c)
	}
	slices.SortFunc(list, func(a, b OAuthClient) int {
		return strings.Compare(a.ClientID, b.ClientID)
	})
	data, err := json.MarshalIndent(oauthClientsFile{Clients: list}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return store.WriteFileAtomic(s.clientsPath, data, 0o600)
}

func findLRUClientID(clients map[string]OAuthClient, activeClients map[string]struct{}) (string, bool) {
	var oldestID string
	var oldest OAuthClient
	first := true
	for id, c := range clients {
		if _, protected := activeClients[id]; protected {
			continue
		}
		if first ||
			c.LastUsedAt.Before(oldest.LastUsedAt) ||
			(c.LastUsedAt.Equal(oldest.LastUsedAt) && c.CreatedAt.Before(oldest.CreatedAt)) ||
			(c.LastUsedAt.Equal(oldest.LastUsedAt) && c.CreatedAt.Equal(oldest.CreatedAt) && id < oldestID) {
			oldestID = id
			oldest = c
			first = false
		}
	}
	return oldestID, !first
}

func cloneOAuthClient(c OAuthClient) OAuthClient {
	c.RedirectURIs = slices.Clone(c.RedirectURIs)
	c.GrantTypes = slices.Clone(c.GrantTypes)
	c.ResponseTypes = slices.Clone(c.ResponseTypes)
	return c
}

func sanitizeClientName(raw string) string {
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return "MCP Client"
	}
	runes := []rune(clean)
	if len(runes) > maxClientNameLen {
		return string(runes[:maxClientNameLen])
	}
	return clean
}

func normalizeOAuthScope(raw string) (string, error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return OAuthScopeMCP, nil
	}
	for _, f := range fields {
		if f != OAuthScopeMCP {
			return "", &OAuthError{
				Code:        "invalid_scope",
				Description: fmt.Sprintf("unsupported scope %q", f),
				Status:      http.StatusBadRequest,
			}
		}
	}
	return OAuthScopeMCP, nil
}

func isValidPKCEChallenge(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func verifyPKCES256(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	for i := 0; i < len(verifier); i++ {
		c := verifier[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~') {
			return false
		}
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}
