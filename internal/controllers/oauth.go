package controllers

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/views"
	"github.com/blkhole-sh/blkhole/internal/views/layouts"
	"github.com/blkhole-sh/blkhole/internal/views/pages"
)

const (
	maxOAuthBodyBytes     = 64 << 10
	maxRateLimiterEntries = 4096
)

// OAuthController serves RFC 9728 / RFC 8414 discovery, RFC 7591 DCR,
// OAuth 2.1 PKCE authorization + Passkey consent, and token exchange/refresh.
type OAuthController interface {
	ProtectedResourceMetadata(w http.ResponseWriter, r *http.Request)
	AuthorizationServerMetadata(w http.ResponseWriter, r *http.Request)
	RegisterClient(w http.ResponseWriter, r *http.Request)
	AuthorizeGet(w http.ResponseWriter, r *http.Request)
	AuthorizePost(w http.ResponseWriter, r *http.Request)
	Token(w http.ResponseWriter, r *http.Request)
}

// OAuthControllerConfig holds dependencies and optional rate-limit overrides.
type OAuthControllerConfig struct {
	Revision          string
	RegisterRateLimit float64 // requests per second per IP (default 10/60)
	RegisterBurst     int     // burst per IP (default 10)
	TokenRateLimit    float64 // requests per second per IP (default 30/60)
	TokenBurst        int     // burst per IP (default 30)
	Now               func() time.Time
}

type oauthController struct {
	oauth           services.OAuthService
	auth            services.AuthService
	revision        string
	registerLimiter *ipRateLimiter
	tokenLimiter    *ipRateLimiter
}

// NewOAuthController creates an OAuthController wired to OAuthService and AuthService.
func NewOAuthController(oauth services.OAuthService, auth services.AuthService, cfg OAuthControllerConfig) OAuthController {
	regRate := cfg.RegisterRateLimit
	if regRate <= 0 {
		regRate = 10.0 / 60.0
	}
	regBurst := cfg.RegisterBurst
	if regBurst <= 0 {
		regBurst = 10
	}
	tokRate := cfg.TokenRateLimit
	if tokRate <= 0 {
		tokRate = 30.0 / 60.0
	}
	tokBurst := cfg.TokenBurst
	if tokBurst <= 0 {
		tokBurst = 30
	}
	return &oauthController{
		oauth:           oauth,
		auth:            auth,
		revision:        cfg.Revision,
		registerLimiter: newIPRateLimiter(regRate, regBurst, cfg.Now),
		tokenLimiter:    newIPRateLimiter(tokRate, tokBurst, cfg.Now),
	}
}

type oauthErrorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description,omitempty"`
}

// ProtectedResourceMetadata serves RFC 9728 metadata at
// /.well-known/oauth-protected-resource and /.well-known/oauth-protected-resource/mcp.
func (c *oauthController) ProtectedResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"resource":                 c.oauth.Resource(),
		"authorization_servers":    []string{c.oauth.Issuer()},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{services.OAuthScopeMCP},
	})
}

// AuthorizationServerMetadata serves RFC 8414 metadata at
// /.well-known/oauth-authorization-server.
func (c *oauthController) AuthorizationServerMetadata(w http.ResponseWriter, _ *http.Request) {
	issuer := c.oauth.Issuer()
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"issuer":                                issuer,
		"authorization_endpoint":                issuer + "/oauth/authorize",
		"token_endpoint":                        issuer + "/oauth/token",
		"registration_endpoint":                 issuer + "/oauth/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{services.OAuthScopeMCP},
	})
}

// RegisterClient implements RFC 7591 Dynamic Client Registration for public clients.
func (c *oauthController) RegisterClient(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !c.registerLimiter.allow(clientIPFromRequest(r)) {
		w.Header().Set("Retry-After", "60")
		writeOAuthJSON(w, http.StatusTooManyRequests, oauthErrorResponse{
			Error:            "rate_limit_exceeded",
			ErrorDescription: "too many client registration requests",
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxOAuthBodyBytes)
	dec := json.NewDecoder(r.Body)
	var req services.OAuthClientRegistrationRequest
	if err := dec.Decode(&req); err != nil {
		writeOAuthJSON(w, http.StatusBadRequest, oauthErrorResponse{
			Error:            "invalid_client_metadata",
			ErrorDescription: "invalid JSON request body",
		})
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeOAuthJSON(w, http.StatusBadRequest, oauthErrorResponse{
			Error:            "invalid_client_metadata",
			ErrorDescription: "unexpected trailing JSON data",
		})
		return
	}

	client, err := c.oauth.RegisterClient(req)
	if err != nil {
		writeOAuthServiceError(w, err)
		return
	}

	writeOAuthJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  client.ClientID,
		"client_id_issued_at":        client.CreatedAt.Unix(),
		"client_name":                client.ClientName,
		"redirect_uris":              client.RedirectURIs,
		"grant_types":                client.GrantTypes,
		"response_types":             client.ResponseTypes,
		"token_endpoint_auth_method": client.TokenEndpointAuthMethod,
	})
}

// AuthorizeGet validates an OAuth 2.1 authorization request and renders either
// an inline Passkey sign-in step (when unauthenticated) or the consent screen.
func (c *oauthController) AuthorizeGet(w http.ResponseWriter, r *http.Request) {
	setAuthorizeSecurityHeaders(w)

	params, dupErr := extractAuthorizeParams(r.URL.Query())
	if dupErr != nil {
		c.renderAuthorizeError(w, r, http.StatusBadRequest, dupErr.Error())
		return
	}

	client, normalized, err := c.oauth.ValidateAuthorizeRequest(params)
	if err != nil {
		c.handleAuthorizeValidationError(w, r, params, err)
		return
	}

	session, sessionCookie, authed := c.authenticatedSession(r)
	if !authed {
		views.Render(w, r, http.StatusOK, pages.OAuthAuthorize(pages.OAuthAuthorizeData{
			Page:        layouts.PageProps{Revision: c.revision, NeedsJS: true},
			Step:        "login",
			ClientName:  client.ClientName,
			LoginPrefix: c.loginPrefix(r),
			ReturnURL:   canonicalAuthorizeURL(normalized),
		}))
		return
	}

	csrfToken, err := c.oauth.IssueCSRFToken(sessionCookie, normalized)
	if err != nil {
		c.renderAuthorizeError(w, r, http.StatusInternalServerError, "failed to prepare authorization form")
		return
	}

	views.Render(w, r, http.StatusOK, pages.OAuthAuthorize(pages.OAuthAuthorizeData{
		Page:         layouts.PageProps{Revision: c.revision, NeedsJS: false},
		Step:         "consent",
		ClientName:   client.ClientName,
		RedirectHost: redirectHostDisplay(normalized.RedirectURI),
		Username:     session.Username,
		CSRFToken:    csrfToken,
		Params: pages.OAuthAuthorizeParams{
			ClientID:            normalized.ClientID,
			RedirectURI:         normalized.RedirectURI,
			ResponseType:        normalized.ResponseType,
			CodeChallenge:       normalized.CodeChallenge,
			CodeChallengeMethod: normalized.CodeChallengeMethod,
			Scope:               normalized.Scope,
			State:               normalized.State,
			Resource:            normalized.Resource,
		},
	}))
}

// AuthorizePost verifies the session and CSRF token, then issues a single-use
// authorization code on Approve or redirects with access_denied on Deny.
func (c *oauthController) AuthorizePost(w http.ResponseWriter, r *http.Request) {
	setAuthorizeSecurityHeaders(w)

	r.Body = http.MaxBytesReader(w, r.Body, maxOAuthBodyBytes)
	if err := r.ParseForm(); err != nil {
		c.renderAuthorizeError(w, r, http.StatusBadRequest, "invalid form submission")
		return
	}

	session, sessionCookie, authed := c.authenticatedSession(r)
	if !authed {
		c.renderAuthorizeError(w, r, http.StatusUnauthorized, "Your session expired. Restart authorization from your client.")
		return
	}

	params, dupErr := extractAuthorizeParams(r.PostForm)
	if dupErr != nil {
		c.renderAuthorizeError(w, r, http.StatusBadRequest, dupErr.Error())
		return
	}

	_, normalized, err := c.oauth.ValidateAuthorizeRequest(params)
	if err != nil {
		c.handleAuthorizeValidationError(w, r, params, err)
		return
	}

	if !c.oauth.VerifyCSRFToken(r.PostFormValue("csrf_token"), sessionCookie, normalized) {
		c.renderAuthorizeError(w, r, http.StatusForbidden, "Invalid or expired consent request. Restart authorization from your client.")
		return
	}

	if r.PostFormValue("decision") != "approve" {
		http.Redirect(w, r, buildRedirectWithError(normalized.RedirectURI, "access_denied", "user denied authorization", normalized.State), http.StatusFound)
		return
	}

	code, err := c.oauth.CreateAuthorizationCode(session, normalized)
	if err != nil {
		c.renderAuthorizeError(w, r, http.StatusUnauthorized, "Your session is no longer valid. Restart authorization from your client.")
		return
	}

	http.Redirect(w, r, buildRedirectWithCode(normalized.RedirectURI, code, normalized.State), http.StatusFound)
}

// Token handles POST /oauth/token for authorization_code and refresh_token grants.
func (c *oauthController) Token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	if !c.tokenLimiter.allow(clientIPFromRequest(r)) {
		w.Header().Set("Retry-After", "60")
		writeOAuthJSON(w, http.StatusTooManyRequests, oauthErrorResponse{
			Error:            "rate_limit_exceeded",
			ErrorDescription: "too many token requests",
		})
		return
	}

	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/x-www-form-urlencoded" {
			writeOAuthJSON(w, http.StatusBadRequest, oauthErrorResponse{
				Error:            "invalid_request",
				ErrorDescription: "Content-Type must be application/x-www-form-urlencoded",
			})
			return
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxOAuthBodyBytes)
	if err := r.ParseForm(); err != nil {
		writeOAuthJSON(w, http.StatusBadRequest, oauthErrorResponse{
			Error:            "invalid_request",
			ErrorDescription: "invalid form body",
		})
		return
	}

	// RFC 6749 §5.2: reject duplicate singleton parameters on the token endpoint.
	for _, key := range []string{
		"grant_type", "code", "redirect_uri", "client_id",
		"code_verifier", "refresh_token", "resource",
	} {
		if len(r.PostForm[key]) > 1 {
			writeOAuthJSON(w, http.StatusBadRequest, oauthErrorResponse{
				Error:            "invalid_request",
				ErrorDescription: "duplicate parameter: " + key,
			})
			return
		}
	}

	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		resp, err := c.oauth.ExchangeAuthorizationCode(
			r.PostFormValue("client_id"),
			r.PostFormValue("redirect_uri"),
			r.PostFormValue("code"),
			r.PostFormValue("code_verifier"),
			r.PostFormValue("resource"),
		)
		if err != nil {
			writeOAuthServiceError(w, err)
			return
		}
		writeOAuthJSON(w, http.StatusOK, resp)

	case "refresh_token":
		resp, err := c.oauth.ExchangeRefreshToken(
			r.PostFormValue("client_id"),
			r.PostFormValue("refresh_token"),
			r.PostFormValue("resource"),
		)
		if err != nil {
			writeOAuthServiceError(w, err)
			return
		}
		writeOAuthJSON(w, http.StatusOK, resp)

	default:
		writeOAuthJSON(w, http.StatusBadRequest, oauthErrorResponse{
			Error:            "unsupported_grant_type",
			ErrorDescription: "grant_type must be authorization_code or refresh_token",
		})
	}
}

func (c *oauthController) authenticatedSession(r *http.Request) (services.VerifiedSession, string, bool) {
	if c.auth == nil {
		return services.VerifiedSession{}, "", false
	}
	cookie, err := r.Cookie(services.SessionCookieName)
	if err != nil || cookie.Value == "" {
		return services.VerifiedSession{}, "", false
	}
	sess, err := c.auth.VerifySessionTokenDetails(cookie.Value)
	if err != nil || sess.Username == "" {
		return services.VerifiedSession{}, "", false
	}
	return sess, cookie.Value, true
}

func (c *oauthController) handleAuthorizeValidationError(w http.ResponseWriter, r *http.Request, params services.OAuthAuthorizeParams, err error) {
	var oaErr *services.OAuthError
	if errors.As(err, &oaErr) {
		if oaErr.Direct || params.RedirectURI == "" {
			c.renderAuthorizeError(w, r, http.StatusBadRequest, oaErr.Description)
			return
		}
		http.Redirect(w, r, buildRedirectWithError(params.RedirectURI, oaErr.Code, oaErr.Description, params.State), http.StatusFound)
		return
	}
	c.renderAuthorizeError(w, r, http.StatusBadRequest, "invalid authorization request")
}

func (c *oauthController) renderAuthorizeError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	views.Render(w, r, status, pages.OAuthAuthorize(pages.OAuthAuthorizeData{
		Page:  layouts.PageProps{Revision: c.revision, NeedsJS: false},
		Step:  "error",
		Error: msg,
	}))
}

func (c *oauthController) loginPrefix(r *http.Request) string {
	if issuer := strings.TrimSpace(c.oauth.Issuer()); issuer != "" {
		if u, err := url.Parse(issuer); err == nil && u.Host != "" {
			return u.Host + "/"
		}
	}
	if r != nil && r.Host != "" {
		return r.Host + "/"
	}
	return "/"
}

func redirectHostDisplay(redirectURI string) string {
	if u, err := url.Parse(redirectURI); err == nil && u.Host != "" {
		return u.Host
	}
	return redirectURI
}

func setAuthorizeSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
}

func extractAuthorizeParams(vals url.Values) (services.OAuthAuthorizeParams, error) {
	keys := []string{
		"client_id", "redirect_uri", "response_type",
		"code_challenge", "code_challenge_method",
		"scope", "state", "resource",
	}
	for _, k := range keys {
		if len(vals[k]) > 1 {
			return services.OAuthAuthorizeParams{}, errors.New("duplicate parameter: " + k)
		}
	}
	return services.OAuthAuthorizeParams{
		ClientID:            vals.Get("client_id"),
		RedirectURI:         vals.Get("redirect_uri"),
		ResponseType:        vals.Get("response_type"),
		CodeChallenge:       vals.Get("code_challenge"),
		CodeChallengeMethod: vals.Get("code_challenge_method"),
		Scope:               vals.Get("scope"),
		State:               vals.Get("state"),
		Resource:            vals.Get("resource"),
	}, nil
}

func canonicalAuthorizeURL(p services.OAuthAuthorizeParams) string {
	q := url.Values{}
	q.Set("response_type", p.ResponseType)
	q.Set("client_id", p.ClientID)
	q.Set("redirect_uri", p.RedirectURI)
	q.Set("code_challenge", p.CodeChallenge)
	q.Set("code_challenge_method", p.CodeChallengeMethod)
	if p.Scope != "" {
		q.Set("scope", p.Scope)
	}
	if p.State != "" {
		q.Set("state", p.State)
	}
	if p.Resource != "" {
		q.Set("resource", p.Resource)
	}
	return "/oauth/authorize?" + q.Encode()
}

func buildRedirectWithCode(redirectURI, code, state string) string {
	u, err := url.Parse(redirectURI)
	if err != nil {
		return redirectURI
	}
	q := u.Query()
	q.Set("code", code)
	if state != "" {
		q.Set("state", state)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func buildRedirectWithError(redirectURI, code, description, state string) string {
	u, err := url.Parse(redirectURI)
	if err != nil {
		return redirectURI
	}
	q := u.Query()
	q.Set("error", code)
	if description != "" {
		q.Set("error_description", description)
	}
	if state != "" {
		q.Set("state", state)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func writeOAuthJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOAuthServiceError(w http.ResponseWriter, err error) {
	var oaErr *services.OAuthError
	if errors.As(err, &oaErr) {
		status := oaErr.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		writeOAuthJSON(w, status, oauthErrorResponse{
			Error:            oaErr.Code,
			ErrorDescription: oaErr.Description,
		})
		return
	}
	writeOAuthJSON(w, http.StatusInternalServerError, oauthErrorResponse{
		Error:            "server_error",
		ErrorDescription: "internal server error",
	})
}

func clientIPFromRequest(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// ipRateLimiter is a minimal bounded per-IP token bucket limiter using only the stdlib.
type ipRateLimiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	now     func() time.Time
	buckets map[string]*tokenBucket
}

type tokenBucket struct {
	tokens   float64
	lastSeen time.Time
}

func newIPRateLimiter(rate float64, burst int, now func() time.Time) *ipRateLimiter {
	if now == nil {
		now = time.Now
	}
	return &ipRateLimiter{
		rate:    rate,
		burst:   float64(burst),
		now:     now,
		buckets: make(map[string]*tokenBucket),
	}
}

func (l *ipRateLimiter) allow(ip string) bool {
	if ip == "" {
		ip = "unknown"
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.buckets[ip]
	if !ok {
		if len(l.buckets) >= maxRateLimiterEntries {
			// Prune oldest entry so an IP flood cannot grow RAM unbounded.
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, v := range l.buckets {
				if first || v.lastSeen.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.lastSeen
					first = false
				}
			}
			if !first {
				delete(l.buckets, oldestKey)
			}
		}
		l.buckets[ip] = &tokenBucket{
			tokens:   l.burst - 1,
			lastSeen: now,
		}
		return true
	}

	elapsed := now.Sub(b.lastSeen).Seconds()
	if elapsed > 0 {
		b.tokens = math.Min(l.burst, b.tokens+elapsed*l.rate)
	}
	b.lastSeen = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
