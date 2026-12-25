package services

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/store"
)

func testPKCEPair(verifier string) (string, string) {
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func newTestOAuthService(t *testing.T, maxClients int, now func() time.Time) (*store.Store, OAuthService, AuthService) {
	t.Helper()
	paths, err := store.ResolvePaths(t.TempDir(), "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(paths, store.Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CompleteInviteRegistration(inv.Hash, "ari", "0102030405060708090a0b0c0d0e0f10", config.PasskeyRecord{
		ID: "cred-ari", Name: "Mac", PublicKey: "AQID",
	}); err != nil {
		t.Fatal(err)
	}

	key := bytes.Repeat([]byte{0x5a}, 32)
	oauthSvc, err := NewOAuthService(st, OAuthConfig{
		Domain:      "blkhole.example",
		ClientsPath: paths.OAuthClientsPath,
		SessionKey:  key,
		MaxClients:  maxClients,
		Now:         now,
	})
	if err != nil {
		t.Fatalf("NewOAuthService: %v", err)
	}
	authSvc, err := NewAuthService(st, AuthConfig{
		Domain:     "blkhole.example",
		SessionKey: key,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("NewAuthService: %v", err)
	}
	return st, oauthSvc, authSvc
}

func TestValidateOAuthRedirectURI(t *testing.T) {
	valid := []string{
		"https://claude.ai/api/mcp/auth_callback",
		"https://chatgpt.com/connector_platform_oauth_redirect",
		"http://127.0.0.1/callback",
		"http://127.0.0.1:8080/callback",
		"http://localhost/cb",
		"http://localhost:3000/oauth/cb?foo=bar",
	}
	for _, u := range valid {
		if err := ValidateOAuthRedirectURI(u); err != nil {
			t.Errorf("ValidateOAuthRedirectURI(%q) rejected: %v", u, err)
		}
	}

	invalid := []string{
		"",
		"http://example.com/cb",
		"http://192.168.1.10/cb",
		"https://example.com/cb#frag",
		"https://example.com/cb#",
		"https://*.example.com/cb",
		"https://example.com/*",
		"javascript:alert(1)",
		"myapp://callback",
		"https://user:pass@example.com/cb",
		"https://example.com/cb with space",
		"https:///no-host",
	}
	for _, u := range invalid {
		if err := ValidateOAuthRedirectURI(u); err == nil {
			t.Errorf("ValidateOAuthRedirectURI(%q) accepted, want error", u)
		}
	}
}

func TestOAuthDCRPersistenceAndLRUEviction(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	st, svc, _ := newTestOAuthService(t, 2, clock)

	// Reject confidential clients.
	if _, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:              "Bad",
		RedirectURIs:            []string{"https://claude.ai/cb"},
		TokenEndpointAuthMethod: "client_secret_basic",
	}); err == nil {
		t.Fatal("expected confidential client registration to fail")
	}

	c1, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Client 1",
		RedirectURIs: []string{"https://claude.ai/cb1"},
	})
	if err != nil {
		t.Fatalf("RegisterClient c1: %v", err)
	}
	now = now.Add(time.Minute)
	c2, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Client 2",
		RedirectURIs: []string{"https://claude.ai/cb2"},
	})
	if err != nil {
		t.Fatalf("RegisterClient c2: %v", err)
	}

	// File permissions must be 0600.
	info, err := os.Stat(st.Paths().OAuthClientsPath)
	if err != nil {
		t.Fatalf("stat oauth_clients.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("oauth_clients.json perm = %o, want 0600", perm)
	}

	// Touch c1 so c2 becomes the least-recently-used client.
	now = now.Add(time.Minute)
	_, challenge := testPKCEPair("verifier-touch-0123456789012345678901234567890123")
	if _, _, err := svc.ValidateAuthorizeRequest(OAuthAuthorizeParams{
		ClientID:            c1.ClientID,
		RedirectURI:         "https://claude.ai/cb1",
		ResponseType:        "code",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
	}); err != nil {
		t.Fatalf("ValidateAuthorizeRequest touch c1: %v", err)
	}

	// Register c3: c2 should be evicted, c1 and c3 retained.
	now = now.Add(time.Minute)
	c3, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Client 3",
		RedirectURIs: []string{"https://chatgpt.com/cb3"},
	})
	if err != nil {
		t.Fatalf("RegisterClient c3: %v", err)
	}
	if _, ok := svc.GetClient(c2.ClientID); ok {
		t.Fatalf("expected LRU client c2 to be evicted")
	}
	if _, ok := svc.GetClient(c1.ClientID); !ok {
		t.Fatalf("expected touched client c1 to survive eviction")
	}

	// Reload from disk and verify c1 and c3 survive restart.
	svc2, err := NewOAuthService(st, OAuthConfig{
		Domain:      "blkhole.example",
		ClientsPath: st.Paths().OAuthClientsPath,
		SessionKey:  bytes.Repeat([]byte{0x5a}, 32),
		MaxClients:  2,
		Now:         clock,
	})
	if err != nil {
		t.Fatalf("NewOAuthService reload: %v", err)
	}
	if _, ok := svc2.GetClient(c1.ClientID); !ok {
		t.Fatalf("c1 missing after restart")
	}
	if _, ok := svc2.GetClient(c3.ClientID); !ok {
		t.Fatalf("c3 missing after restart")
	}
}

func TestOAuthPKCECSRFTokenSecurityAndCrossProtocolIsolation(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	st, svc, authSvc := newTestOAuthService(t, 10, clock)

	client, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Claude",
		RedirectURIs: []string{"https://claude.ai/cb"},
	})
	if err != nil {
		t.Fatal(err)
	}

	verifier, challenge := testPKCEPair("super-secret-pkce-verifier-0123456789-abcdefghijkl")
	baseParams := OAuthAuthorizeParams{
		ClientID:            client.ClientID,
		RedirectURI:         "https://claude.ai/cb",
		ResponseType:        "code",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Scope:               "mcp",
		State:               "state-1",
		Resource:            "https://blkhole.example/mcp",
	}

	// Reject plain PKCE, mismatched resource, and unregistered redirect_uri.
	plainParams := baseParams
	plainParams.CodeChallengeMethod = "plain"
	if _, _, err := svc.ValidateAuthorizeRequest(plainParams); err == nil {
		t.Fatal("plain PKCE should be rejected")
	}

	badRes := baseParams
	badRes.Resource = "https://other.example/mcp"
	var oaErr *OAuthError
	if _, _, err := svc.ValidateAuthorizeRequest(badRes); !errors.As(err, &oaErr) || oaErr.Code != "invalid_target" || oaErr.Direct {
		t.Fatalf("bad resource err = %v, want redirectable invalid_target", err)
	}

	badRedirect := baseParams
	badRedirect.RedirectURI = "https://evil.example/cb"
	if _, _, err := svc.ValidateAuthorizeRequest(badRedirect); !errors.As(err, &oaErr) || !oaErr.Direct {
		t.Fatalf("mismatched redirect_uri err = %v, want Direct error", err)
	}

	// CSRF token binding: valid for same session & params, invalid if tampered or expired.
	csrf, err := svc.IssueCSRFToken("sess-cookie-1", baseParams)
	if err != nil {
		t.Fatal(err)
	}
	if !svc.VerifyCSRFToken(csrf, "sess-cookie-1", baseParams) {
		t.Fatal("valid CSRF token rejected")
	}
	if svc.VerifyCSRFToken(csrf, "sess-cookie-2", baseParams) {
		t.Fatal("CSRF token accepted for different session")
	}
	tampered := baseParams
	tampered.State = "tampered"
	if svc.VerifyCSRFToken(csrf, "sess-cookie-1", tampered) {
		t.Fatal("CSRF token accepted for tampered params")
	}

	// Bad verifier consumes the single-use code (cannot replay with real verifier).
	codeBad, err := svc.CreateAuthorizationCode("ari", baseParams)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ExchangeAuthorizationCode(client.ClientID, baseParams.RedirectURI, codeBad, "wrong-verifier-0123456789-abcdefghijklmnopqrstuvwxyz", ""); err == nil {
		t.Fatal("expected bad code_verifier to fail")
	}
	if _, err := svc.ExchangeAuthorizationCode(client.ClientID, baseParams.RedirectURI, codeBad, verifier, ""); err == nil {
		t.Fatal("code must be single-use even after failed verification")
	}

	// Expired code (61s) fails.
	codeExp, err := svc.CreateAuthorizationCode("ari", baseParams)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(61 * time.Second)
	if _, err := svc.ExchangeAuthorizationCode(client.ClientID, baseParams.RedirectURI, codeExp, verifier, ""); err == nil {
		t.Fatal("expected expired authorization code to fail")
	}

	// Happy path token issuance + verification.
	codeOK, err := svc.CreateAuthorizationCode("ari", baseParams)
	if err != nil {
		t.Fatal(err)
	}
	tokResp, err := svc.ExchangeAuthorizationCode(client.ClientID, baseParams.RedirectURI, codeOK, verifier, baseParams.Resource)
	if err != nil {
		t.Fatalf("ExchangeAuthorizationCode: %v", err)
	}
	if tokResp.TokenType != "Bearer" || tokResp.ExpiresIn != 3600 || tokResp.Scope != "mcp" {
		t.Fatalf("unexpected token response: %+v", tokResp)
	}
	if u, ok := svc.VerifyAccessToken(tokResp.AccessToken); !ok || u != "ari" {
		t.Fatalf("VerifyAccessToken = (%q, %v), want (ari, true)", u, ok)
	}

	// Cross-protocol isolation: OAuth access token cannot be used as session cookie, and vice versa.
	if _, err := authSvc.VerifySessionToken(tokResp.AccessToken); err == nil {
		t.Fatal("OAuth access token must not verify as a browser session token")
	}
	rec := httptest.NewRecorder()
	if err := authSvc.SetSessionCookie(rec, "ari"); err != nil {
		t.Fatal(err)
	}
	sessCookie := rec.Result().Cookies()[0].Value
	if _, ok := svc.VerifyAccessToken(sessCookie); ok {
		t.Fatal("browser session cookie must not verify as an OAuth access token")
	}

	// Access token expires after 1 hour.
	now = now.Add(time.Hour)
	if _, ok := svc.VerifyAccessToken(tokResp.AccessToken); ok {
		t.Fatal("expired access token should fail")
	}

	// Refresh gives a fresh access token; revoking grant invalidates it immediately.
	refreshed, err := svc.ExchangeRefreshToken(client.ClientID, tokResp.RefreshToken, baseParams.Resource)
	if err != nil {
		t.Fatalf("ExchangeRefreshToken: %v", err)
	}
	if u, ok := svc.VerifyAccessToken(refreshed.AccessToken); !ok || u != "ari" {
		t.Fatalf("refreshed VerifyAccessToken = (%q, %v), want (ari, true)", u, ok)
	}
	_, userAuth, _ := st.GetUser("ari")
	if err := st.RevokeOAuthGrant("ari", userAuth.OAuth.Grants[0].ID); err != nil {
		t.Fatalf("RevokeOAuthGrant: %v", err)
	}
	if _, ok := svc.VerifyAccessToken(refreshed.AccessToken); ok {
		t.Fatal("access token must fail immediately after grant revocation")
	}
}
