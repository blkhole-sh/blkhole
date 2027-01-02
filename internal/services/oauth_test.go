package services

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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

func verifiedSessionFor(t *testing.T, authSvc AuthService, username string) VerifiedSession {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := authSvc.SetSessionCookie(rec, username); err != nil {
		t.Fatalf("SetSessionCookie: %v", err)
	}
	sess, err := authSvc.VerifySessionTokenDetails(rec.Result().Cookies()[0].Value)
	if err != nil {
		t.Fatalf("VerifySessionTokenDetails: %v", err)
	}
	return sess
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

func TestOAuthDCRPersistenceActiveGrantProtectionAndLRUEviction(t *testing.T) {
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

	// Attach an active unexpired grant to older client c1; newer idle client c2 must be evicted instead!
	_, ariAuth, err := st.GetUser("ari")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddOAuthGrant("ari", ariAuth.WebAuthn.UserID, ariAuth.AuthRevision, config.OAuthGrant{
		ID:               "g_active_c1",
		ClientID:         c1.ClientID,
		ClientName:       c1.ClientName,
		RefreshTokenHash: store.HashMCPToken("blkr_active_c1"),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(24 * time.Hour),
		LastUsedAt:       now,
	}); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Minute)
	c3, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Client 3",
		RedirectURIs: []string{"https://chatgpt.com/cb3"},
	})
	if err != nil {
		t.Fatalf("RegisterClient c3: %v", err)
	}
	if _, ok := svc.GetClient(c2.ClientID); ok {
		t.Fatalf("expected idle client c2 to be evicted while c1 has active grant")
	}
	if _, ok := svc.GetClient(c1.ClientID); !ok {
		t.Fatalf("expected client c1 with active grant to survive eviction")
	}

	// Give c3 an active grant too: registering c4 must fail with 503 rather than evicting active clients.
	if err := st.AddOAuthGrant("ari", ariAuth.WebAuthn.UserID, ariAuth.AuthRevision, config.OAuthGrant{
		ID:               "g_active_c3",
		ClientID:         c3.ClientID,
		ClientName:       c3.ClientName,
		RefreshTokenHash: store.HashMCPToken("blkr_active_c3"),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(24 * time.Hour),
		LastUsedAt:       now,
	}); err != nil {
		t.Fatal(err)
	}
	var oaErr *OAuthError
	if _, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Client 4",
		RedirectURIs: []string{"https://chatgpt.com/cb4"},
	}); !errors.As(err, &oaErr) || oaErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("RegisterClient when all slots active = %v, want 503 OAuthError", err)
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

func TestOAuthTouchClientThrottleAndRetryOnPersistError(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	st, svc, _ := newTestOAuthService(t, 10, clock)

	c1, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Claude",
		RedirectURIs: []string{"https://claude.ai/cb"},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, challenge := testPKCEPair("verifier-touch-0123456789012345678901234567890123")
	touch := func() {
		if _, _, err := svc.ValidateAuthorizeRequest(OAuthAuthorizeParams{
			ClientID:            c1.ClientID,
			RedirectURI:         "https://claude.ai/cb",
			ResponseType:        "code",
			CodeChallenge:       challenge,
			CodeChallengeMethod: "S256",
		}); err != nil {
			t.Fatalf("ValidateAuthorizeRequest: %v", err)
		}
	}

	// Touch at t+30m (throttled on disk), then t+60m (must persist even though delta since last touch is 30m).
	now = now.Add(30 * time.Minute)
	touch()
	now = now.Add(30 * time.Minute)
	wantPersisted := now
	touch()

	reloaded, err := NewOAuthService(st, OAuthConfig{
		Domain:      "blkhole.example",
		ClientsPath: st.Paths().OAuthClientsPath,
		SessionKey:  bytes.Repeat([]byte{0x5a}, 32),
		Now:         clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reloaded.GetClient(c1.ClientID)
	if !ok || !got.LastUsedAt.Equal(wantPersisted) {
		t.Fatalf("persisted LastUsedAt = %v, want %v", got.LastUsedAt, wantPersisted)
	}

	// If disk persistence fails at t+120m, clientsPersistedAt must NOT advance, so a touch 1m later persists once writable.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		dir := filepath.Dir(st.Paths().OAuthClientsPath)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

		now = now.Add(time.Hour)
		touch() // disk write fails

		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
		wantRetry := now
		touch() // must persist immediately on retry

		reloaded2, err := NewOAuthService(st, OAuthConfig{
			Domain:      "blkhole.example",
			ClientsPath: st.Paths().OAuthClientsPath,
			SessionKey:  bytes.Repeat([]byte{0x5a}, 32),
			Now:         clock,
		})
		if err != nil {
			t.Fatal(err)
		}
		got2, _ := reloaded2.GetClient(c1.ClientID)
		if !got2.LastUsedAt.Equal(wantRetry) {
			t.Fatalf("retried LastUsedAt = %v, want %v", got2.LastUsedAt, wantRetry)
		}
	}
}

func TestOAuthSessionRevisionGuardsAndGrantTypesConsistency(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	st, svc, authSvc := newTestOAuthService(t, 10, clock)

	// 1. Session AuthRevision guard on CreateAuthorizationCode after ResetUserAuth + recovery.
	client, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Claude",
		RedirectURIs: []string{"https://claude.ai/cb"},
	})
	if err != nil {
		t.Fatal(err)
	}
	verifier, challenge := testPKCEPair("rev-guard-verifier-0123456789-abcdefghijklmnopqrs")
	params := OAuthAuthorizeParams{
		ClientID:            client.ClientID,
		RedirectURI:         "https://claude.ai/cb",
		ResponseType:        "code",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Scope:               "mcp",
	}

	staleSession := verifiedSessionFor(t, authSvc, "ari")
	// Issue a code BEFORE reset to also verify ExchangeAuthorizationCode rejects it after reset+recovery.
	preResetCode, err := svc.CreateAuthorizationCode(staleSession, params)
	if err != nil {
		t.Fatal(err)
	}

	recInv, err := st.ResetUserAuth("ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CompleteInviteRegistration(recInv.Hash, "ari", "", config.PasskeyRecord{
		ID: "cred-ari-recovered", Name: "Mac2", PublicKey: "BAUG",
	}); err != nil {
		t.Fatal(err)
	}

	// CreateAuthorizationCode with stale session AuthRevision MUST fail with ErrSessionInvalid.
	if _, err := svc.CreateAuthorizationCode(staleSession, params); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("CreateAuthorizationCode with stale revision = %v, want ErrSessionInvalid", err)
	}

	// ExchangeAuthorizationCode for pre-reset code MUST fail with invalid_grant and persist 0 grants.
	var oaErr *OAuthError
	if _, err := svc.ExchangeAuthorizationCode(client.ClientID, params.RedirectURI, preResetCode, verifier, ""); !errors.As(err, &oaErr) || oaErr.Code != "invalid_grant" {
		t.Fatalf("ExchangeAuthorizationCode after reset+recovery = %v, want invalid_grant", err)
	}
	_, userAuth, _ := st.GetUser("ari")
	if len(userAuth.OAuth.Grants) != 0 {
		t.Fatalf("expected 0 grants after rejected stale exchange, got %d", len(userAuth.OAuth.Grants))
	}

	// 2. grant_types consistency: client registered without refresh_token gets no refresh_token and cannot refresh.
	noRefClient, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "NoRefresh",
		RedirectURIs: []string{"https://claude.ai/no-ref"},
		GrantTypes:   []string{"authorization_code"},
	})
	if err != nil {
		t.Fatal(err)
	}
	freshSession := verifiedSessionFor(t, authSvc, "ari")
	noRefParams := params
	noRefParams.ClientID = noRefClient.ClientID
	noRefParams.RedirectURI = "https://claude.ai/no-ref"
	code, err := svc.CreateAuthorizationCode(freshSession, noRefParams)
	if err != nil {
		t.Fatal(err)
	}
	tokResp, err := svc.ExchangeAuthorizationCode(noRefClient.ClientID, noRefParams.RedirectURI, code, verifier, "")
	if err != nil {
		t.Fatalf("ExchangeAuthorizationCode (no refresh): %v", err)
	}
	if tokResp.RefreshToken != "" {
		t.Fatalf("expected empty refresh_token for authorization_code-only client, got %q", tokResp.RefreshToken)
	}
	if u, ok := svc.VerifyAccessToken(tokResp.AccessToken); !ok || u != "ari" {
		t.Fatalf("VerifyAccessToken = (%q, %v), want (ari, true)", u, ok)
	}
	if _, err := svc.ExchangeRefreshToken(noRefClient.ClientID, "blkr_anything", ""); !errors.As(err, &oaErr) || oaErr.Code != "unauthorized_client" {
		t.Fatalf("ExchangeRefreshToken for non-refresh client = %v, want unauthorized_client", err)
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

	sess := verifiedSessionFor(t, authSvc, "ari")

	// Bad verifier consumes the single-use code (cannot replay with real verifier).
	codeBad, err := svc.CreateAuthorizationCode(sess, baseParams)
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
	codeExp, err := svc.CreateAuthorizationCode(sess, baseParams)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(61 * time.Second)
	if _, err := svc.ExchangeAuthorizationCode(client.ClientID, baseParams.RedirectURI, codeExp, verifier, ""); err == nil {
		t.Fatal("expected expired authorization code to fail")
	}

	// Happy path token issuance + verification.
	codeOK, err := svc.CreateAuthorizationCode(sess, baseParams)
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

func TestOAuthPendingCodeProtectsEvictionAndNoRefreshLeak(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	st, svc, authSvc := newTestOAuthService(t, 2, func() time.Time { return now })

	// Register an authorization_code-only client and issue a pending authorization code.
	codeOnly, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "CodeOnly",
		RedirectURIs: []string{"https://claude.ai/cb"},
		GrantTypes:   []string{"authorization_code"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Register an idle second client so the registry is at capacity (2/2).
	now = now.Add(time.Second)
	idle, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Idle",
		RedirectURIs: []string{"https://chatgpt.com/cb"},
	})
	if err != nil {
		t.Fatal(err)
	}

	verifier, challenge := testPKCEPair("pending-code-verifier-0123456789-abcdefghijklmnopqrstuvwxyz")
	session := verifiedSessionFor(t, authSvc, "ari")
	params := OAuthAuthorizeParams{
		ClientID:            codeOnly.ClientID,
		RedirectURI:         "https://claude.ai/cb",
		ResponseType:        "code",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Scope:               OAuthScopeMCP,
	}
	code, err := svc.CreateAuthorizationCode(session, params)
	if err != nil {
		t.Fatal(err)
	}

	// Register a third client; eviction must evict the idle client, not codeOnly with a pending code.
	now = now.Add(time.Second)
	if _, err := svc.RegisterClient(OAuthClientRegistrationRequest{
		ClientName:   "Third",
		RedirectURIs: []string{"https://claude.ai/cb2"},
	}); err != nil {
		t.Fatalf("RegisterClient(third): %v", err)
	}
	if _, ok := svc.GetClient(codeOnly.ClientID); !ok {
		t.Fatal("client referenced by a pending authorization code was evicted")
	}
	if _, ok := svc.GetClient(idle.ClientID); ok {
		t.Fatal("expected idle client to be evicted first")
	}

	// Even if the client record disappears before exchange, authorization_code-only must never gain refresh_token.
	osvc := svc.(*oauthService)
	osvc.clientsMu.Lock()
	delete(osvc.clients, codeOnly.ClientID)
	osvc.clientsMu.Unlock()

	tokResp, err := svc.ExchangeAuthorizationCode(codeOnly.ClientID, params.RedirectURI, code, verifier, "")
	if err != nil {
		t.Fatalf("ExchangeAuthorizationCode: %v", err)
	}
	if tokResp.RefreshToken != "" {
		t.Fatalf("authorization_code-only client received unexpected refresh_token: %q", tokResp.RefreshToken)
	}
	_, userAuth, _ := st.GetUser("ari")
	if len(userAuth.OAuth.Grants) != 1 || userAuth.OAuth.Grants[0].ClientName != "CodeOnly" || userAuth.OAuth.Grants[0].RefreshTokenHash != "" {
		t.Fatalf("unexpected persisted grant: %+v", userAuth.OAuth.Grants)
	}
}
