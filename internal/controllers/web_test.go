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

	// Conditional GET on static assets handles exact, weak, repeated, and wildcard ETags.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/assets/app.css", nil))
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header on static asset")
	}
	for _, tc := range []struct {
		name    string
		headers []string
		want    int
	}{
		{"wildcard", []string{"*"}, http.StatusNotModified},
		{"weak", []string{"W/" + etag}, http.StatusNotModified},
		{"repeated", []string{`"other"`, etag}, http.StatusNotModified},
		{"substring_non_match", []string{etag + "extra"}, http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, "/assets/app.css", nil)
		for _, hv := range tc.headers {
			req.Header.Add("If-None-Match", hv)
		}
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("If-None-Match %s: status = %d, want %d", tc.name, w.Code, tc.want)
		}
	}

	// Landing page preserves non-default port from BaseURL when Domain is localhost.
	localWC := NewWebController(nil, nil, NewQuoteController(), WebControllerConfig{
		BaseURL: "http://localhost:8080",
		Domain:  "localhost",
	})
	w = httptest.NewRecorder()
	localWC.Home(w, httptest.NewRequest(http.MethodGet, "http://localhost:8080/", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "localhost:8080/") {
		t.Fatalf("local Home = %d body=%s", w.Code, w.Body.String())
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
	if strings.Contains(body, `\u003c`) || !strings.Contains(body, "Bearer &lt;YOUR_MCP_TOKEN&gt;") {
		t.Fatalf("GET / (auth) MCP snippet should not JSON-escape angle brackets")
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
