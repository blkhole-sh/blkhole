package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/store"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type oauthBearerTransport struct {
	base  http.RoundTripper
	token string
	host  string
}

func (t *oauthBearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if t.host != "" {
		clone.Host = t.host
	}
	if t.token != "" {
		clone.Header.Set("Authorization", "Bearer "+t.token)
	}
	return t.base.RoundTrip(clone)
}

func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func extractHiddenInput(t *testing.T, body, name string) string {
	t.Helper()
	re := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `"\s+value="([^"]*)"`)
	m := re.FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("missing hidden input %q in HTML:\n%s", name, body)
	}
	return html.UnescapeString(m[1])
}

func extractDataAttr(t *testing.T, body, attr string) string {
	t.Helper()
	re := regexp.MustCompile(regexp.QuoteMeta(attr) + `="([^"]*)"`)
	m := re.FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("missing attribute %q in HTML:\n%s", attr, body)
	}
	return html.UnescapeString(m[1])
}

func openOAuthTestApp(t *testing.T, dataDir string, cfg *Config) (*store.Store, *App) {
	t.Helper()
	paths, err := store.ResolvePaths(dataDir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	// Seed a self-contained offline config.yml so contentBlocker.Init needs no network.
	if _, err := os.Stat(paths.ConfigPath); os.IsNotExist(err) {
		if err := os.MkdirAll(paths.ConfigDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cfgYAML := "settings:\n  domain: blkhole.example\nlists:\n  ads:\n    block:\n      - ad.example\nbaseline:\n  - ads\n"
		if err := os.WriteFile(paths.ConfigPath, []byte(cfgYAML), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(paths, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Paths = paths
	if len(cfg.SessionKey) == 0 {
		cfg.SessionKey = testSessionKey()
	}
	a, err := newApp(cfg, st)
	if err != nil {
		t.Fatalf("newApp: %v", err)
	}
	if err := a.contentBlocker.Init(context.Background()); err != nil {
		t.Fatalf("contentBlocker.Init: %v", err)
	}
	return st, a
}

func callMCPGetConfig(t *testing.T, srv *httptest.Server, host, token string) error {
	t.Helper()
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "claude-test", Version: "1.0.0"}, nil)
	httpClient := &http.Client{
		Transport: &oauthBearerTransport{
			base:  srv.Client().Transport,
			token: token,
			host:  host,
		},
	}
	session, err := client.Connect(context.Background(), &sdkmcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: httpClient,
	}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	res, err := session.CallTool(context.Background(), &sdkmcp.CallToolParams{Name: "get_config"})
	if err != nil {
		return err
	}
	if res.IsError {
		t.Fatalf("get_config tool returned error result: %+v", res)
	}
	return nil
}

func TestOAuthEndToEndFlowRestartAndRevocation(t *testing.T) {
	dataDir := t.TempDir()
	st, a := openOAuthTestApp(t, dataDir, &Config{Domain: "blkhole.example"})

	// Seed user "ari" and static MCP token.
	inv, err := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, staticMCPToken, err := st.CompleteInviteRegistration(inv.Hash, "ari", "0102030405060708090a0b0c0d0e0f10", config.PasskeyRecord{
		ID: "cred-ari", Name: "MacBook Touch ID", PublicKey: "AQID",
	})
	if err != nil {
		t.Fatal(err)
	}

	router := a.router()

	// 1. Discovery endpoints (RFC 9728 both paths + RFC 8414).
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://blkhole.example"+path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, w.Code)
		}
		var meta map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if meta["resource"] != "https://blkhole.example/mcp" {
			t.Fatalf("%s resource = %v", path, meta["resource"])
		}
	}
	{
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://blkhole.example/.well-known/oauth-authorization-server", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET oauth-authorization-server = %d", w.Code)
		}
		var meta map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil {
			t.Fatal(err)
		}
		if meta["issuer"] != "https://blkhole.example" || meta["token_endpoint"] != "https://blkhole.example/oauth/token" {
			t.Fatalf("unexpected AS metadata: %+v", meta)
		}
	}

	// 2. Unauthenticated /mcp emits RFC 9728 WWW-Authenticate challenge.
	{
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "https://blkhole.example/mcp", nil))
		wantChallenge := `Bearer realm="blkhole", resource_metadata="https://blkhole.example/.well-known/oauth-protected-resource"`
		if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != wantChallenge {
			t.Fatalf("unauth /mcp = %d WWW-Authenticate=%q", w.Code, w.Header().Get("WWW-Authenticate"))
		}
	}

	// 3. Dynamic Client Registration (RFC 7591).
	regBody := `{"client_name":"Claude","redirect_uris":["https://claude.ai/api/mcp/auth_callback"],"token_endpoint_auth_method":"none"}`
	regReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/register", strings.NewReader(regBody))
	regReq.Header.Set("Content-Type", "application/json")
	regReq.RemoteAddr = "198.51.100.1:12345"
	regRec := httptest.NewRecorder()
	router.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("POST /oauth/register = %d body=%s", regRec.Code, regRec.Body.String())
	}
	var regResp struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(regRec.Body.Bytes(), &regResp); err != nil || regResp.ClientID == "" {
		t.Fatalf("invalid DCR response: %s", regRec.Body.String())
	}

	// Helper to run an authenticated authorize + token exchange.
	authorizeAndExchange := func(t *testing.T, r http.Handler, sessionCookie *http.Cookie) (string, string) {
		t.Helper()
		verifier := "end-to-end-pkce-verifier-0123456789-abcdefghijklmnop"
		challenge := pkceS256(verifier)
		q := url.Values{
			"response_type":         {"code"},
			"client_id":             {regResp.ClientID},
			"redirect_uri":          {"https://claude.ai/api/mcp/auth_callback"},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
			"scope":                 {"mcp"},
			"state":                 {"xyz-state"},
			"resource":              {"https://blkhole.example/mcp"},
		}
		authURL := "https://blkhole.example/oauth/authorize?" + q.Encode()

		// Unauthenticated GET renders inline Passkey login preserving original query params.
		unauthRec := httptest.NewRecorder()
		r.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, authURL, nil))
		if unauthRec.Code != http.StatusOK || !strings.Contains(unauthRec.Body.String(), "/api/login/{username}/begin") {
			t.Fatalf("unauth GET /oauth/authorize = %d body=%s", unauthRec.Code, unauthRec.Body.String())
		}
		returnURL := extractDataAttr(t, unauthRec.Body.String(), "data-redirect")
		if !strings.HasPrefix(returnURL, "/oauth/authorize?") || !strings.Contains(returnURL, "state=xyz-state") || !strings.Contains(returnURL, "code_challenge="+challenge) {
			t.Fatalf("data-redirect did not preserve OAuth query params: %q", returnURL)
		}

		// Authenticated GET renders consent screen with validated redirect host, unverified client name, and CSRF token.
		authReq := httptest.NewRequest(http.MethodGet, "https://blkhole.example"+returnURL, nil)
		authReq.AddCookie(sessionCookie)
		consentRec := httptest.NewRecorder()
		r.ServeHTTP(consentRec, authReq)
		if consentRec.Code != http.StatusOK || !strings.Contains(consentRec.Body.String(), "Allow claude.ai?") || !strings.Contains(consentRec.Body.String(), "Claude") || !strings.Contains(consentRec.Body.String(), "unverified") || !strings.Contains(consentRec.Body.String(), "ari") {
			t.Fatalf("auth GET /oauth/authorize = %d body=%s", consentRec.Code, consentRec.Body.String())
		}
		csrf := extractHiddenInput(t, consentRec.Body.String(), "csrf_token")

		// Bad CSRF is rejected with 403.
		badForm := url.Values{
			"csrf_token":            {"forged.csrf"},
			"client_id":             {regResp.ClientID},
			"redirect_uri":          {"https://claude.ai/api/mcp/auth_callback"},
			"response_type":         {"code"},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
			"scope":                 {"mcp"},
			"state":                 {"xyz-state"},
			"resource":              {"https://blkhole.example/mcp"},
			"decision":              {"approve"},
		}
		badReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/authorize", strings.NewReader(badForm.Encode()))
		badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		badReq.AddCookie(sessionCookie)
		badRec := httptest.NewRecorder()
		r.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusForbidden {
			t.Fatalf("bad CSRF POST /oauth/authorize = %d, want 403", badRec.Code)
		}

		// Deny redirects with error=access_denied&state=xyz-state.
		denyForm := url.Values{}
		for k, v := range badForm {
			denyForm[k] = v
		}
		denyForm.Set("csrf_token", csrf)
		denyForm.Set("decision", "deny")
		denyReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/authorize", strings.NewReader(denyForm.Encode()))
		denyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		denyReq.AddCookie(sessionCookie)
		denyRec := httptest.NewRecorder()
		r.ServeHTTP(denyRec, denyReq)
		if denyRec.Code != http.StatusFound || !strings.Contains(denyRec.Header().Get("Location"), "error=access_denied") || !strings.Contains(denyRec.Header().Get("Location"), "state=xyz-state") {
			t.Fatalf("Deny POST /oauth/authorize = %d Location=%q", denyRec.Code, denyRec.Header().Get("Location"))
		}

		// Approve redirects with authorization code.
		approveForm := url.Values{}
		for k, v := range denyForm {
			approveForm[k] = v
		}
		approveForm.Set("decision", "approve")
		approveReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/authorize", strings.NewReader(approveForm.Encode()))
		approveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		approveReq.AddCookie(sessionCookie)
		approveRec := httptest.NewRecorder()
		r.ServeHTTP(approveRec, approveReq)
		if approveRec.Code != http.StatusFound {
			t.Fatalf("Approve POST /oauth/authorize = %d body=%s", approveRec.Code, approveRec.Body.String())
		}
		redirURL, err := url.Parse(approveRec.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		code := redirURL.Query().Get("code")
		if code == "" || redirURL.Query().Get("state") != "xyz-state" {
			t.Fatalf("unexpected approve redirect: %q", redirURL.String())
		}

		// Exchange authorization code for access + refresh tokens.
		tokForm := url.Values{
			"grant_type":    {"authorization_code"},
			"client_id":     {regResp.ClientID},
			"redirect_uri":  {"https://claude.ai/api/mcp/auth_callback"},
			"code":          {code},
			"code_verifier": {verifier},
			"resource":      {"https://blkhole.example/mcp"},
		}

		// Duplicate singleton parameters on POST /oauth/token must return 400 invalid_request without consuming code.
		dupBody := tokForm.Encode() + "&grant_type=refresh_token"
		dupReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/token", strings.NewReader(dupBody))
		dupReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		dupReq.RemoteAddr = "198.51.100.2:12345"
		dupRec := httptest.NewRecorder()
		r.ServeHTTP(dupRec, dupReq)
		if dupRec.Code != http.StatusBadRequest || !strings.Contains(dupRec.Body.String(), `"invalid_request"`) {
			t.Fatalf("duplicate token param = %d body=%s", dupRec.Code, dupRec.Body.String())
		}
		tokReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/token", strings.NewReader(tokForm.Encode()))
		tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		tokReq.RemoteAddr = "198.51.100.2:12345"
		tokRec := httptest.NewRecorder()
		r.ServeHTTP(tokRec, tokReq)
		if tokRec.Code != http.StatusOK {
			t.Fatalf("POST /oauth/token = %d body=%s", tokRec.Code, tokRec.Body.String())
		}
		var tokResp struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			TokenType    string `json:"token_type"`
			ExpiresIn    int64  `json:"expires_in"`
			Scope        string `json:"scope"`
		}
		if err := json.Unmarshal(tokRec.Body.Bytes(), &tokResp); err != nil {
			t.Fatal(err)
		}
		if tokResp.AccessToken == "" || tokResp.RefreshToken == "" || tokResp.TokenType != "Bearer" || tokResp.ExpiresIn != 3600 || tokResp.Scope != "mcp" {
			t.Fatalf("unexpected token response: %+v", tokResp)
		}

		// Replaying the same authorization code must fail with invalid_grant.
		replayReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/token", strings.NewReader(tokForm.Encode()))
		replayReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		replayReq.RemoteAddr = "198.51.100.2:12345"
		replayRec := httptest.NewRecorder()
		r.ServeHTTP(replayRec, replayReq)
		if replayRec.Code != http.StatusBadRequest || !strings.Contains(replayRec.Body.String(), `"invalid_grant"`) {
			t.Fatalf("code replay = %d body=%s", replayRec.Code, replayRec.Body.String())
		}

		return tokResp.AccessToken, tokResp.RefreshToken
	}

	// Mint a signed browser session cookie (equivalent to completing Passkey /api/login/ari/finish).
	cookieRec := httptest.NewRecorder()
	if err := a.authService.SetSessionCookie(cookieRec, "ari"); err != nil {
		t.Fatal(err)
	}
	sessionCookie := cookieRec.Result().Cookies()[0]

	access1, refresh1 := authorizeAndExchange(t, router, sessionCookie)

	// 4. Call live MCP tool with BOTH OAuth access token and static Bearer token.
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	if err := callMCPGetConfig(t, srv, "blkhole.example", access1); err != nil {
		t.Fatalf("MCP get_config with OAuth access token failed: %v", err)
	}
	if err := callMCPGetConfig(t, srv, "blkhole.example", staticMCPToken); err != nil {
		t.Fatalf("MCP get_config with static Bearer token failed: %v", err)
	}

	// 5. Simulate server + store restart on the same data directory and session key.
	st2, a2 := openOAuthTestApp(t, dataDir, &Config{Domain: "blkhole.example"})
	router2 := a2.router()
	srv2 := httptest.NewServer(router2)
	t.Cleanup(srv2.Close)

	// Existing access token still works after restart.
	if err := callMCPGetConfig(t, srv2, "blkhole.example", access1); err != nil {
		t.Fatalf("MCP get_config after restart failed: %v", err)
	}

	// Rotate refresh1 -> refresh2 after restart.
	refForm := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {regResp.ClientID},
		"refresh_token": {refresh1},
	}
	refReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/token", strings.NewReader(refForm.Encode()))
	refReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	refReq.RemoteAddr = "198.51.100.3:12345"
	refRec := httptest.NewRecorder()
	router2.ServeHTTP(refRec, refReq)
	if refRec.Code != http.StatusOK {
		t.Fatalf("refresh after restart = %d body=%s", refRec.Code, refRec.Body.String())
	}
	var refResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(refRec.Body.Bytes(), &refResp); err != nil {
		t.Fatal(err)
	}
	if err := callMCPGetConfig(t, srv2, "blkhole.example", refResp.AccessToken); err != nil {
		t.Fatalf("MCP get_config with refreshed access token failed: %v", err)
	}

	// Replaying old refresh1 fails with invalid_grant and revokes the grant.
	replayRefReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/token", strings.NewReader(refForm.Encode()))
	replayRefReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	replayRefReq.RemoteAddr = "198.51.100.3:12345"
	replayRefRec := httptest.NewRecorder()
	router2.ServeHTTP(replayRefRec, replayRefReq)
	if replayRefRec.Code != http.StatusBadRequest || !strings.Contains(replayRefRec.Body.String(), `"invalid_grant"`) {
		t.Fatalf("refresh replay = %d body=%s", replayRefRec.Code, replayRefRec.Body.String())
	}
	if err := callMCPGetConfig(t, srv2, "blkhole.example", refResp.AccessToken); err == nil {
		t.Fatal("access token must fail immediately after refresh replay revokes grant")
	}

	// 6. Re-authorize, inspect on web setup UI, and revoke via DELETE /setup/oauth/{grantID}.
	access3, _ := authorizeAndExchange(t, router2, sessionCookie)
	homeReq := httptest.NewRequest(http.MethodGet, "https://blkhole.example/", nil)
	homeReq.AddCookie(sessionCookie)
	homeRec := httptest.NewRecorder()
	router2.ServeHTTP(homeRec, homeReq)
	if homeRec.Code != http.StatusOK || !strings.Contains(homeRec.Body.String(), "Claude") {
		t.Fatalf("GET / missing connected client: %d", homeRec.Code)
	}
	_, userAuth, err := st2.GetUser("ari")
	if err != nil || len(userAuth.OAuth.Grants) != 1 {
		t.Fatalf("expected 1 active grant, got %d (err=%v)", len(userAuth.OAuth.Grants), err)
	}
	grantID := userAuth.OAuth.Grants[0].ID

	revReq := httptest.NewRequest(http.MethodDelete, "https://blkhole.example/setup/oauth/"+grantID, nil)
	revReq.AddCookie(sessionCookie)
	revRec := httptest.NewRecorder()
	router2.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK || !strings.Contains(revRec.Body.String(), "No connected OAuth clients.") {
		t.Fatalf("DELETE /setup/oauth/%s = %d body=%s", grantID, revRec.Code, revRec.Body.String())
	}
	if err := callMCPGetConfig(t, srv2, "blkhole.example", access3); err == nil {
		t.Fatal("revoked OAuth access token must be rejected on /mcp")
	}

	// 7. Re-authorize and verify ResetUserAuth invalidates both access and refresh tokens.
	access4, refresh4 := authorizeAndExchange(t, router2, sessionCookie)
	if _, err := st2.ResetUserAuth("ari", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := callMCPGetConfig(t, srv2, "blkhole.example", access4); err == nil {
		t.Fatal("OAuth access token must fail after ResetUserAuth")
	}
	resetRefForm := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {regResp.ClientID},
		"refresh_token": {refresh4},
	}
	resetRefReq := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/token", strings.NewReader(resetRefForm.Encode()))
	resetRefReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resetRefReq.RemoteAddr = "198.51.100.4:12345"
	resetRefRec := httptest.NewRecorder()
	router2.ServeHTTP(resetRefRec, resetRefReq)
	if resetRefRec.Code != http.StatusBadRequest || !strings.Contains(resetRefRec.Body.String(), `"invalid_grant"`) {
		t.Fatalf("refresh after ResetUserAuth = %d body=%s", resetRefRec.Code, resetRefRec.Body.String())
	}

	// 8. Verify DCR rate limiting returns 429 after burst (10) from one IP.
	hit429 := false
	for i := 0; i < 12; i++ {
		r := httptest.NewRequest(http.MethodPost, "https://blkhole.example/oauth/register", bytes.NewBufferString(regBody))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = "203.0.113.9:5555"
		rec := httptest.NewRecorder()
		router2.ServeHTTP(rec, r)
		if rec.Code == http.StatusTooManyRequests {
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatal("expected POST /oauth/register to rate-limit burst with 429")
	}
}

func TestOAuthDisabledInLocalHTTPMode(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
		host string
	}{
		{name: "port mode", cfg: &Config{Domain: "localhost", Port: "8080"}, host: "localhost:8080"},
		{name: "localhost domain", cfg: &Config{Domain: "localhost"}, host: "localhost"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, a := openOAuthTestApp(t, t.TempDir(), tc.cfg)
			inv, err := st.CreateInvite(store.InviteNew, "ari", time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			_, staticToken, err := st.CompleteInviteRegistration(inv.Hash, "ari", "", config.PasskeyRecord{
				ID: "cred-ari", Name: "Mac", PublicKey: "AQID",
			})
			if err != nil {
				t.Fatal(err)
			}

			router := a.router()

			// All OAuth discovery and protocol endpoints return 404 in local HTTP mode.
			for _, ep := range []struct {
				method string
				path   string
			}{
				{http.MethodGet, "/.well-known/oauth-protected-resource"},
				{http.MethodGet, "/.well-known/oauth-protected-resource/mcp"},
				{http.MethodGet, "/.well-known/oauth-authorization-server"},
				{http.MethodPost, "/oauth/register"},
				{http.MethodGet, "/oauth/authorize"},
				{http.MethodPost, "/oauth/token"},
			} {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(ep.method, "http://"+tc.host+ep.path, nil))
				if w.Code != http.StatusNotFound {
					t.Errorf("%s %s = %d, want 404 in local HTTP mode", ep.method, ep.path, w.Code)
				}
			}

			// Unauthenticated /mcp returns plain Bearer challenge (no resource_metadata).
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "http://"+tc.host+"/mcp", nil))
			if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != `Bearer realm="blkhole"` {
				t.Fatalf("unauth /mcp in HTTP mode = %d WWW-Authenticate=%q", w.Code, w.Header().Get("WWW-Authenticate"))
			}

			// Static Bearer token still works on /mcp in local HTTP mode.
			srv := httptest.NewServer(router)
			t.Cleanup(srv.Close)
			if err := callMCPGetConfig(t, srv, tc.host, staticToken); err != nil {
				t.Fatalf("MCP get_config with static token in HTTP mode failed: %v", err)
			}
		})
	}
}
