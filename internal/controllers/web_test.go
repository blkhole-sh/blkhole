package controllers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-chi/chi/v5"
)

func newTestWebRouter(t *testing.T) (*store.Store, services.AuthService, *chi.Mux, *bool) {
	t.Helper()
	paths, err := store.ResolvePaths(t.TempDir(), "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	st, err := store.Open(paths, store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	authSvc, err := services.NewAuthService(st, services.AuthConfig{
		Domain:     "blkhole.example",
		SessionKey: bytes.Repeat([]byte{0x42}, 32),
	})
	if err != nil {
		t.Fatalf("NewAuthService: %v", err)
	}
	var logsDeleted bool
	wc := NewWebController(st, authSvc, NewQuoteController(), WebControllerConfig{
		BaseURL:  "https://blkhole.example",
		Domain:   "blkhole.example",
		Revision: "abc1234",
		DeleteLogs: func(username string) error {
			logsDeleted = true
			return nil
		},
	})

	r := chi.NewRouter()
	r.Get("/favicon.svg", wc.Favicon)
	r.Get("/assets/{file}", wc.Asset)
	r.Get("/", wc.Home)
	r.Get("/blocked", wc.Blocked)
	r.Get("/i/{hash}", wc.Invite)
	r.Route("/setup", func(r chi.Router) {
		r.Use(middleware.WebSessionMiddleware(authSvc))
		r.Post("/logout", wc.Logout)
		r.Post("/mcp/regenerate", wc.RegenerateMCPToken)
		r.Get("/mcp/client/{client}", wc.MCPClientPartial)
		r.Get("/mcp/download/{client}/{file}", wc.DownloadMCPClientFile)
		r.Delete("/oauth/{grantID}", wc.RevokeOAuthGrant)
		r.Get("/passkeys", wc.PasskeysPartial)
		r.Delete("/passkeys/{id}", wc.DeletePasskey)
		r.Delete("/devices/{name}", wc.DeleteDevice)
		r.Put("/logging", wc.SetLogging)
		r.Delete("/logs", wc.DeleteLogs)
	})
	r.Get("/{username}", wc.Login)
	return st, authSvc, r, &logsDeleted
}

func seedAuthenticatedUser(t *testing.T, st *store.Store, authSvc services.AuthService, username string) *http.Cookie {
	t.Helper()
	inv, err := st.CreateInvite(store.InviteNew, username, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	pk := config.PasskeyRecord{
		ID:        "cred-1",
		Name:      "MacBook Touch ID",
		PublicKey: "AQID",
	}
	if _, _, err := st.CompleteInviteRegistration(inv.Hash, username, "0102030405060708090a0b0c0d0e0f10", pk); err != nil {
		t.Fatalf("CompleteInviteRegistration: %v", err)
	}
	if _, err := st.AddDevice(username, "macbook", config.OSMacOS); err != nil {
		t.Fatalf("AddDevice: %v", err)
	}

	rec := httptest.NewRecorder()
	if err := authSvc.SetSessionCookie(rec, username); err != nil {
		t.Fatalf("SetSessionCookie: %v", err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie")
	}
	return cookies[0]
}

func TestWebPublicPagesAndStaticAssets(t *testing.T) {
	st, _, r, _ := newTestWebRouter(t)

	// Landing page (unauthenticated, host-prefixed username input + server fallback redirect).
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "blkhole.example/") || !strings.Contains(w.Body.String(), `id="landing-username"`) {
		t.Fatalf("GET / = %d, body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `content="abc1234"`) {
		t.Fatalf("expected revision meta tag in landing page")
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/?username=ari", nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ari" {
		t.Fatalf("GET /?username=ari = %d location=%q", w.Code, w.Header().Get("Location"))
	}

	// Blocked page (server-rendered, zero JS, stoic quote).
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/blocked", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "THIS PAGE HAS BEEN BLOCKED.") {
		t.Fatalf("GET /blocked = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "<script") {
		t.Fatalf("blocked page should not include scripts")
	}

	// Static assets served from embedded FS.
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/favicon.svg", "image/svg+xml"},
		{"/assets/app.css", "text/css"},
		{"/assets/htmx.min.js", "application/javascript"},
		{"/assets/webauthn.js", "application/javascript"},
	} {
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), tc.want) || w.Body.Len() == 0 {
			t.Fatalf("GET %s = %d ct=%q len=%d", tc.path, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
	}

	// Missing asset returns 404.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/assets/missing.js", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET /assets/missing.js = %d, want 404", w.Code)
	}

	// Invite pages: expired (404) vs open (200).
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/i/expired1", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Too late. That invite is gone.") {
		t.Fatalf("GET /i/expired1 = %d", w.Code)
	}

	inv, err := st.CreateInvite(store.InviteNew, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/i/"+inv.Hash, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `data-wa="registration"`) || !strings.Contains(w.Body.String(), "/assets/webauthn.js") || !strings.Contains(w.Body.String(), "Streamable HTTP") {
		t.Fatalf("GET /i/%s = %d", inv.Hash, w.Code)
	}

	// Named invite renders fixed username without username input.
	namedInv, err := st.CreateInvite(store.InviteNew, "maya", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/i/"+namedInv.Hash, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<h1>Hi, maya. You’ve been invited by admin. ") || !strings.Contains(w.Body.String(), ">Continue</button></h1>") {
		t.Fatalf("GET /i/%s (named) = %d", namedInv.Hash, w.Code)
	}

	// Recovery invite renders recovery copy for an existing user.
	if _, _, err := st.CompleteInviteRegistration(namedInv.Hash, "maya", "0102030405060708090a0b0c0d0e0f10", config.PasskeyRecord{
		ID:        "cred-maya",
		Name:      "Maya Passkey",
		PublicKey: "AQID",
	}); err != nil {
		t.Fatal(err)
	}
	recoveryInv, err := st.CreateInvite(store.InviteResetAuth, "maya", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/i/"+recoveryInv.Hash, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<h1>Welcome back, maya. Your devices and rules are still here. ") || !strings.Contains(w.Body.String(), ">Continue</button></h1>") {
		t.Fatalf("GET /i/%s (recovery) = %d", recoveryInv.Hash, w.Code)
	}

	// Login page for unknown user returns 404.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ghost", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Sorry. I don’t know you.") || strings.Contains(w.Body.String(), "BACK") {
		t.Fatalf("GET /ghost = %d body=%s", w.Code, w.Body.String())
	}
}

func TestWebAuthenticatedHomeAndHTMXPartials(t *testing.T) {
	st, authSvc, r, logsDeleted := newTestWebRouter(t)
	cookie := seedAuthenticatedUser(t, st, authSvc, "ari")

	// Login page for existing user renders inline link-styled passkey confirm button.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ari", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<h1>Hi, ari. Please ") || !strings.Contains(w.Body.String(), `data-wa="assertion"`) || !strings.Contains(w.Body.String(), ">confirm</button> it’s you.</h1>") {
		t.Fatalf("GET /ari = %d body=%s", w.Code, w.Body.String())
	}

	// Unauthenticated HTMX request receives 401 + HX-Redirect.
	req := httptest.NewRequest(http.MethodPost, "/setup/mcp/regenerate", nil)
	req.Header.Set("HX-Request", "true")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized || w.Header().Get("HX-Redirect") != "/" {
		t.Fatalf("unauth HTMX = %d HX-Redirect=%q", w.Code, w.Header().Get("HX-Redirect"))
	}

	// Authenticated GET / renders setup home directly (no /api/me roundtrip).
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "macbook (macos)") || !strings.Contains(body, "MacBook Touch ID") || !strings.Contains(body, "https://blkhole.example/mcp") || !strings.Contains(body, "streamable-http") {
		t.Fatalf("GET / (auth) = %d missing expected setup sections", w.Code)
	}

	// Regenerate MCP token returns plaintext token once inside partial-mcp.
	req = httptest.NewRequest(http.MethodPost, "/setup/mcp/regenerate", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Bearer token") || !strings.Contains(w.Body.String(), "Shown once") {
		t.Fatalf("POST /setup/mcp/regenerate = %d body=%s", w.Code, w.Body.String())
	}

	// Deleting the last passkey fails gracefully with an inline alert.
	req = httptest.NewRequest(http.MethodDelete, "/setup/passkeys/cred-1", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `role="alert"`) || !strings.Contains(w.Body.String(), "MacBook Touch ID") {
		t.Fatalf("DELETE last passkey = %d body=%s", w.Code, w.Body.String())
	}

	// Add a second passkey and verify GET /setup/passkeys + DELETE work.
	if err := st.UpdatePasskeys("ari", func(wa *config.WebAuthnAuth) error {
		wa.Passkeys = append(wa.Passkeys, config.PasskeyRecord{ID: "cred-2", Name: "YubiKey 5C", PublicKey: "BAUG"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/setup/passkeys", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "YubiKey 5C") {
		t.Fatalf("GET /setup/passkeys = %d", w.Code)
	}
	req = httptest.NewRequest(http.MethodDelete, "/setup/passkeys/cred-2", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "YubiKey 5C") || strings.Contains(w.Body.String(), "cred-2") {
		t.Fatalf("DELETE cred-2 = %d body=%s", w.Code, w.Body.String())
	}

	// Toggle logging OFF then ON via PUT /setup/logging.
	req = httptest.NewRequest(http.MethodPut, "/setup/logging", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Logging is off.") || !strings.Contains(w.Body.String(), ">Turn on</button>") {
		t.Fatalf("PUT /setup/logging OFF = %d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodPut, "/setup/logging", strings.NewReader("enabled=true"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Logging is on.") || !strings.Contains(w.Body.String(), ">Turn off</button>") {
		t.Fatalf("PUT /setup/logging ON = %d body=%s", w.Code, w.Body.String())
	}

	// Delete logs via DELETE /setup/logs.
	req = httptest.NewRequest(http.MethodDelete, "/setup/logs", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !*logsDeleted || !strings.Contains(w.Body.String(), "All stored query logs deleted.") {
		t.Fatalf("DELETE /setup/logs = %d deleted=%v", w.Code, *logsDeleted)
	}

	// Remove device via DELETE /setup/devices/macbook.
	req = httptest.NewRequest(http.MethodDelete, "/setup/devices/macbook", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "No devices yet.") {
		t.Fatalf("DELETE /setup/devices/macbook = %d body=%s", w.Code, w.Body.String())
	}

	// Connected OAuth clients appear on GET / and can be revoked via DELETE /setup/oauth/{grantID}.
	now := time.Now().UTC()
	_, ariAuth, err := st.GetUser("ari")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddOAuthGrant("ari", ariAuth.WebAuthn.UserID, ariAuth.AuthRevision, config.OAuthGrant{
		ID:               "g_claude_1",
		ClientID:         "blkc_claude",
		ClientName:       "Claude Desktop",
		RefreshTokenHash: store.HashMCPToken("blkr_secret"),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(30 * 24 * time.Hour),
		LastUsedAt:       now,
	}); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Claude Desktop") || !strings.Contains(w.Body.String(), "/setup/oauth/g_claude_1") {
		t.Fatalf("GET / missing connected OAuth client: status=%d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodDelete, "/setup/oauth/g_claude_1", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Claude Desktop") || !strings.Contains(w.Body.String(), "No connected OAuth clients.") {
		t.Fatalf("DELETE /setup/oauth/g_claude_1 = %d body=%s", w.Code, w.Body.String())
	}

	// Unauthenticated POST /setup/logout does not clear cookies.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/setup/logout", nil))
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) != 0 {
		t.Fatalf("unauth POST /setup/logout = %d cookies=%d, want 303 and 0 cookies", w.Code, len(w.Result().Cookies()))
	}

	// Logout clears cookie and sends HX-Redirect when called via HTMX.
	req = httptest.NewRequest(http.MethodPost, "/setup/logout", nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("HX-Redirect") != "/" {
		t.Fatalf("POST /setup/logout = %d HX-Redirect=%q", w.Code, w.Header().Get("HX-Redirect"))
	}
}

func TestWebLoginSessionRedirect(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	paths, err := store.ResolvePaths(t.TempDir(), "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	st, err := store.Open(paths, store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	authSvc, err := services.NewAuthService(st, services.AuthConfig{
		Domain:     "blkhole.example",
		SessionKey: bytes.Repeat([]byte{0x42}, 32),
		SessionTTL: time.Hour,
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewAuthService: %v", err)
	}
	wc := NewWebController(st, authSvc, NewQuoteController(), WebControllerConfig{
		BaseURL:  "https://blkhole.example",
		Domain:   "blkhole.example",
		Revision: "abc1234",
	})
	r := chi.NewRouter()
	r.Get("/{username}", wc.Login)

	ariCookie := seedAuthenticatedUser(t, st, authSvc, "ari")
	_ = seedAuthenticatedUser(t, st, authSvc, "maya")

	// Signed-in user visiting own /{username} redirects to / with 303 and no-store.
	req := httptest.NewRequest(http.MethodGet, "/ari", nil)
	req.AddCookie(ariCookie)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /ari (own session) = %d location=%q cache-control=%q, want 303 / no-store",
			w.Code, w.Header().Get("Location"), w.Header().Get("Cache-Control"))
	}

	// Signed-in user visiting another existing user's /{username} still renders 200 login page.
	req = httptest.NewRequest(http.MethodGet, "/maya", nil)
	req.AddCookie(ariCookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "<h1>Hi, maya. Please ") || !strings.Contains(w.Body.String(), `data-wa="assertion"`) {
		t.Fatalf("GET /maya (ari session) = %d cache-control=%q body=%s",
			w.Code, w.Header().Get("Cache-Control"), w.Body.String())
	}

	// Unknown username returns 404 even when signed in.
	req = httptest.NewRequest(http.MethodGet, "/ghost", nil)
	req.AddCookie(ariCookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "Sorry. I don’t know you.") {
		t.Fatalf("GET /ghost (ari session) = %d cache-control=%q body=%s",
			w.Code, w.Header().Get("Cache-Control"), w.Body.String())
	}

	// Unauthenticated request renders 200 login page.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ari", nil))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "<h1>Hi, ari. Please ") {
		t.Fatalf("GET /ari (unauth) = %d cache-control=%q", w.Code, w.Header().Get("Cache-Control"))
	}

	// Tampered session cookie renders 200 login page.
	tampered := *ariCookie
	tampered.Value += "tampered"
	req = httptest.NewRequest(http.MethodGet, "/ari", nil)
	req.AddCookie(&tampered)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "<h1>Hi, ari. Please ") {
		t.Fatalf("GET /ari (tampered) = %d cache-control=%q", w.Code, w.Header().Get("Cache-Control"))
	}

	// Expired session cookie renders 200 login page.
	now = now.Add(2 * time.Hour)
	req = httptest.NewRequest(http.MethodGet, "/ari", nil)
	req.AddCookie(ariCookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "<h1>Hi, ari. Please ") {
		t.Fatalf("GET /ari (expired) = %d cache-control=%q", w.Code, w.Header().Get("Cache-Control"))
	}
}

func TestWebMCPClientSelectorDownloadsAndTokenSecurity(t *testing.T) {
	st, authSvc, r, _ := newTestWebRouter(t)
	cookie := seedAuthenticatedUser(t, st, authSvc, "ari")

	// Invite page includes compact client selector and data-mcp-snippet without secrets.
	inv, err := st.CreateInvite(store.InviteNew, "newuser", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/i/"+inv.Hash, nil))
	inviteBody := w.Body.String()
	for _, want := range []string{"Raw MCP", "fx", "Claude", "ChatGPT", "Gemini", "data-mcp-snippet", "&lt;YOUR_MCP_TOKEN&gt;"} {
		if !strings.Contains(inviteBody, want) {
			t.Fatalf("GET /i/%s missing %q", inv.Hash, want)
		}
	}

	// Regenerate token to obtain a real live Bearer token, then confirm subsequent
	// page loads, HTMX client tab switches, and downloads NEVER leak it.
	req := httptest.NewRequest(http.MethodPost, "/setup/mcp/regenerate", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	regenBody := w.Body.String()
	tokenMarker := `id="mcp-token"`
	idx := strings.Index(regenBody, tokenMarker)
	if idx == -1 {
		t.Fatalf("POST /setup/mcp/regenerate missing revealed token: %s", regenBody)
	}
	_, afterOpen, okOpen := strings.Cut(regenBody[idx:], ">")
	if !okOpen {
		t.Fatalf("failed to find end of mcp-token tag in %q", regenBody)
	}
	revealedToken, _, found := strings.Cut(afterOpen, "</code>")
	if !found || revealedToken == "" {
		t.Fatalf("failed to extract revealed token from %q", regenBody)
	}

	// Reloading GET / never shows the revealed token again and renders all 5 client tabs.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	homeBody := w.Body.String()
	if strings.Contains(homeBody, revealedToken) {
		t.Fatal("GET / leaked previously revealed MCP token")
	}
	for _, want := range []string{"Raw MCP", "fx", "Claude", "ChatGPT", "Gemini", "&lt;YOUR_MCP_TOKEN&gt;"} {
		if !strings.Contains(homeBody, want) {
			t.Fatalf("GET / missing %q", want)
		}
	}

	// Unauthenticated HTMX tab switch and download are rejected.
	unauthTab := httptest.NewRequest(http.MethodGet, "/setup/mcp/client/claude", nil)
	unauthTab.Header.Set("HX-Request", "true")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, unauthTab)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET /setup/mcp/client/claude = %d, want 401", w.Code)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/setup/mcp/download/claude/mcp.json", nil))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("unauth GET /setup/mcp/download/claude/mcp.json = %d, want 303", w.Code)
	}

	// Authenticated HTMX client tab switches pre-fill MCPURL and use placeholder token only.
	for _, tc := range []struct {
		client string
		wants  []string
	}{
		{"raw", []string{"https://blkhole.example/mcp", "&lt;YOUR_MCP_TOKEN&gt;"}},
		{"fx", []string{"https://blkhole.example/mcp", "&lt;YOUR_MCP_TOKEN&gt;", "/setup/mcp/download/fx/mcp.json", "/setup/mcp/download/fx/profile.json", "/setup/mcp/download/fx/prompt.md"}},
		{"claude", []string{"https://blkhole.example/mcp", "&lt;YOUR_MCP_TOKEN&gt;", "/setup/mcp/download/claude/mcp.json", "/setup/mcp/download/claude/project-instructions.md"}},
		{"chatgpt", []string{"https://blkhole.example/mcp", "OAuth 2.1", "/setup/mcp/download/chatgpt/instructions.md"}},
		{"gemini", []string{"https://blkhole.example/mcp", "&lt;YOUR_MCP_TOKEN&gt;", "/setup/mcp/download/gemini/gemini-extension.json", "/setup/mcp/download/gemini/gem-instructions.md"}},
	} {
		req := httptest.NewRequest(http.MethodGet, "/setup/mcp/client/"+tc.client, nil)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		body := w.Body.String()
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET /setup/mcp/client/%s = %d cache=%q", tc.client, w.Code, w.Header().Get("Cache-Control"))
		}
		if strings.Contains(body, revealedToken) {
			t.Fatalf("GET /setup/mcp/client/%s leaked revealed token", tc.client)
		}
		for _, want := range tc.wants {
			if !strings.Contains(body, want) {
				t.Fatalf("GET /setup/mcp/client/%s missing %q", tc.client, want)
			}
		}
	}

	// Unknown client returns 404.
	req = httptest.NewRequest(http.MethodGet, "/setup/mcp/client/unknown", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET /setup/mcp/client/unknown = %d, want 404", w.Code)
	}

	// Allowlisted downloads include MCPURL, placeholder token (where applicable), and never leak real token.
	for _, tc := range []struct {
		path     string
		wantFile string
		wantURL  bool
		wantTok  bool
	}{
		{"/setup/mcp/download/fx/mcp.json", `filename="mcp.json"`, true, true},
		{"/setup/mcp/download/fx/profile.json", `filename="profile.json"`, false, false},
		{"/setup/mcp/download/fx/prompt.md", `filename="prompt.md"`, false, false},
		{"/setup/mcp/download/claude/mcp.json", `filename=".mcp.json"`, true, true},
		{"/setup/mcp/download/claude/project-instructions.md", `filename="project-instructions.md"`, false, false},
		{"/setup/mcp/download/chatgpt/instructions.md", `filename="instructions.md"`, false, false},
		{"/setup/mcp/download/gemini/gemini-extension.json", `filename="gemini-extension.json"`, true, true},
		{"/setup/mcp/download/gemini/gem-instructions.md", `filename="gem-instructions.md"`, false, false},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		body := w.Body.String()
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Disposition"), tc.wantFile) {
			t.Fatalf("GET %s = %d cd=%q cache=%q", tc.path, w.Code, w.Header().Get("Content-Disposition"), w.Header().Get("Cache-Control"))
		}
		if strings.Contains(body, revealedToken) {
			t.Fatalf("GET %s leaked revealed token", tc.path)
		}
		if tc.wantURL && !strings.Contains(body, "https://blkhole.example/mcp") {
			t.Fatalf("GET %s missing MCPURL", tc.path)
		}
		if tc.wantTok && !strings.Contains(body, "<YOUR_MCP_TOKEN>") {
			t.Fatalf("GET %s missing placeholder token", tc.path)
		}
	}

	// Unknown download file returns 404.
	req = httptest.NewRequest(http.MethodGet, "/setup/mcp/download/claude/nonexistent.txt", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET unknown download = %d, want 404", w.Code)
	}
}
