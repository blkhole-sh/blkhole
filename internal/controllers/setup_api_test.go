package controllers

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/miekg/dns"
)

// testAuthenticator generates valid WebAuthn Level 3 ECDSA P-256 attestations
// and assertions against the controller's Relying Party configuration.
type testAuthenticator struct {
	rpID       string
	origin     string
	credID     []byte
	privKey    *ecdsa.PrivateKey
	userHandle []byte
	signCount  uint32
}

func newTestAuthenticator(t *testing.T, rpID, origin string) *testAuthenticator {
	t.Helper()
	privKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credID := make([]byte, 16)
	_, _ = rand.Read(credID)
	return &testAuthenticator{
		rpID:    rpID,
		origin:  origin,
		credID:  credID,
		privKey: privKey,
	}
}

func (a *testAuthenticator) attest(t *testing.T, publicKey map[string]any) json.RawMessage {
	t.Helper()
	challengeB64 := publicKey["challenge"].(string)
	userObj := publicKey["user"].(map[string]any)
	userHandle, err := base64.RawURLEncoding.DecodeString(userObj["id"].(string))
	if err != nil {
		t.Fatalf("decode user.id: %v", err)
	}
	a.userHandle = userHandle

	clientData, _ := json.Marshal(map[string]any{
		"type":        "webauthn.create",
		"challenge":   challengeB64,
		"origin":      a.origin,
		"crossOrigin": false,
	})

	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	a.privKey.PublicKey.X.FillBytes(xBytes)
	a.privKey.PublicKey.Y.FillBytes(yBytes)
	coseKey, _ := webauthncbor.Marshal(map[int]any{
		1:  2,
		3:  -7,
		-1: 1,
		-2: xBytes,
		-3: yBytes,
	})

	rpHash := sha256.Sum256([]byte(a.rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x01|0x04|0x08|0x10|0x40) // UP | UV | BE | BS | AT
	authData = binary.BigEndian.AppendUint32(authData, a.signCount)
	authData = append(authData, make([]byte, 16)...)
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(a.credID)))
	authData = append(authData, a.credID...)
	authData = append(authData, coseKey...)

	attObj, _ := webauthncbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData,
	})

	credIDB64 := base64.RawURLEncoding.EncodeToString(a.credID)
	raw, _ := json.Marshal(map[string]any{
		"id":    credIDB64,
		"rawId": credIDB64,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"attestationObject": base64.RawURLEncoding.EncodeToString(attObj),
			"transports":        []string{"internal"},
		},
	})
	return raw
}

func (a *testAuthenticator) assert(t *testing.T, publicKey map[string]any) json.RawMessage {
	t.Helper()
	a.signCount++
	challengeB64 := publicKey["challenge"].(string)

	clientData, _ := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   challengeB64,
		"origin":      a.origin,
		"crossOrigin": false,
	})

	rpHash := sha256.Sum256([]byte(a.rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x01|0x04|0x08|0x10) // UP | UV | BE | BS
	authData = binary.BigEndian.AppendUint32(authData, a.signCount)

	cdHash := sha256.Sum256(clientData)
	signed := append(append([]byte(nil), authData...), cdHash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, a.privKey, digest[:])
	if err != nil {
		t.Fatal(err)
	}

	credIDB64 := base64.RawURLEncoding.EncodeToString(a.credID)
	raw, _ := json.Marshal(map[string]any{
		"id":    credIDB64,
		"rawId": credIDB64,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"authenticatorData": base64.RawURLEncoding.EncodeToString(authData),
			"signature":         base64.RawURLEncoding.EncodeToString(sig),
			"userHandle":        base64.RawURLEncoding.EncodeToString(a.userHandle),
		},
	})
	return raw
}

type setupTestHarness struct {
	store   *store.Store
	blocker services.ManagedContentBlocker
	router  *chi.Mux
	now     *time.Time
}

func newSetupTestHarness(t *testing.T) *setupTestHarness {
	t.Helper()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	paths, err := store.ResolvePaths(t.TempDir(), "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	// Write a minimal empty config.yml so Init() does not hit external network URLs.
	if err := os.MkdirAll(paths.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ConfigPath, []byte("settings:\n  domain: blkhole.example\nlists: {}\nbaseline: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(paths, store.Options{Now: clock})
	if err != nil {
		t.Fatal(err)
	}

	blocker := services.NewContentBlocker(st, nil)
	if err := blocker.Init(context.Background()); err != nil {
		t.Fatalf("blocker.Init: %v", err)
	}
	st.SetOnChange(func() {
		if err := blocker.Reload(context.Background()); err != nil {
			t.Errorf("blocker.Reload: %v", err)
		}
	})

	key := bytes.Repeat([]byte{0x77}, 32)
	auth, err := services.NewAuthService(st, services.AuthConfig{
		Domain:     "blkhole.example",
		SessionKey: key,
		Now:        clock,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctrl := NewSetupController(st, auth, SetupControllerConfig{
		BaseURL: "https://blkhole.example",
		Domain:  "blkhole.example",
	})

	r := chi.NewRouter()
	r.Route("/api", func(r chi.Router) {
		r.Use(middleware.JSONMiddleware)
		r.Get("/invites/{hash}", ctrl.GetInvite)
		r.Post("/invites/{hash}/begin", ctrl.BeginInvite)
		r.Post("/invites/{hash}/finish", ctrl.FinishInvite)
		r.Get("/login/{username}", ctrl.CheckLoginUser)
		r.Post("/login/{username}/begin", ctrl.BeginLogin)
		r.Post("/login/{username}/finish", ctrl.FinishLogin)
		r.Group(func(r chi.Router) {
			r.Use(middleware.SessionMiddleware(auth))
			r.Get("/me", ctrl.Me)
			r.Post("/logout", ctrl.Logout)
			r.Post("/mcp/regenerate", ctrl.RegenerateMCPToken)
			r.Post("/passkeys/begin", ctrl.BeginAddPasskey)
			r.Post("/passkeys/finish", ctrl.FinishAddPasskey)
			r.Delete("/passkeys/{id}", ctrl.DeletePasskey)
			r.Delete("/devices/{name}", ctrl.DeleteDevice)
			r.Put("/logging", ctrl.SetLogging)
			r.Delete("/logs", ctrl.DeleteLogs)
			r.Post("/account/delete/begin", ctrl.BeginDeleteAccount)
			r.Post("/account/delete/finish", ctrl.FinishDeleteAccount)
		})
	})

	return &setupTestHarness{
		store:   st,
		blocker: blocker,
		router:  r,
		now:     &now,
	}
}

func (h *setupTestHarness) doJSON(t *testing.T, method, path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "https://blkhole.example"+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func TestSetupAPIEndToEndLifecycle(t *testing.T) {
	h := newSetupTestHarness(t)
	pk1 := newTestAuthenticator(t, "blkhole.example", "https://blkhole.example")

	// 1. Unknown invite returns 404; valid open invite returns mode="open".
	if rec := h.doJSON(t, http.MethodGet, "/api/invites/missing", nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown invite status = %d, want 404", rec.Code)
	}

	inv, err := h.store.CreateInvite(store.InviteNew, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	infoRec := h.doJSON(t, http.MethodGet, "/api/invites/"+inv.Hash, nil, nil)
	if infoRec.Code != http.StatusOK {
		t.Fatalf("GET invite status = %d, want 200", infoRec.Code)
	}
	var info map[string]string
	_ = json.Unmarshal(infoRec.Body.Bytes(), &info)
	if info["mode"] != "open" || info["domain"] != "blkhole.example" {
		t.Fatalf("unexpected invite info: %+v", info)
	}

	// 2. Begin + finish open invite registration.
	beginRec := h.doJSON(t, http.MethodPost, "/api/invites/"+inv.Hash+"/begin", map[string]string{"username": "ari"}, nil)
	if beginRec.Code != http.StatusOK {
		t.Fatalf("POST invite/begin status = %d body=%s", beginRec.Code, beginRec.Body.String())
	}
	var beginResp struct {
		ChallengeID string         `json:"challenge_id"`
		PublicKey   map[string]any `json:"publicKey"`
	}
	_ = json.Unmarshal(beginRec.Body.Bytes(), &beginResp)

	finishRec := h.doJSON(t, http.MethodPost, "/api/invites/"+inv.Hash+"/finish", map[string]any{
		"challenge_id": beginResp.ChallengeID,
		"name":         "MacBook Pro",
		"credential":   pk1.attest(t, beginResp.PublicKey),
	}, nil)
	if finishRec.Code != http.StatusOK {
		t.Fatalf("POST invite/finish status = %d body=%s", finishRec.Code, finishRec.Body.String())
	}
	var finishResp struct {
		Username string `json:"username"`
		MCPURL   string `json:"mcp_url"`
		MCPToken string `json:"mcp_token"`
	}
	_ = json.Unmarshal(finishRec.Body.Bytes(), &finishResp)
	if finishResp.Username != "ari" || finishResp.MCPURL != "https://blkhole.example/mcp" || finishResp.MCPToken == "" {
		t.Fatalf("unexpected invite finish response: %+v", finishResp)
	}
	sessionCookie := finishRec.Result().Cookies()[0]

	// 3. Login check + login ceremony updates sign_count.
	if rec := h.doJSON(t, http.MethodGet, "/api/login/ghost", nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown login user status = %d, want 404", rec.Code)
	}
	if rec := h.doJSON(t, http.MethodGet, "/api/login/ari", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("existing login user status = %d, want 200", rec.Code)
	}

	loginBegin := h.doJSON(t, http.MethodPost, "/api/login/ari/begin", nil, nil)
	if loginBegin.Code != http.StatusOK {
		t.Fatalf("login begin status = %d body=%s", loginBegin.Code, loginBegin.Body.String())
	}
	var loginBeginResp struct {
		ChallengeID string         `json:"challenge_id"`
		PublicKey   map[string]any `json:"publicKey"`
	}
	_ = json.Unmarshal(loginBegin.Body.Bytes(), &loginBeginResp)

	loginFinish := h.doJSON(t, http.MethodPost, "/api/login/ari/finish", map[string]any{
		"challenge_id": loginBeginResp.ChallengeID,
		"credential":   pk1.assert(t, loginBeginResp.PublicKey),
	}, nil)
	if loginFinish.Code != http.StatusOK {
		t.Fatalf("login finish status = %d body=%s", loginFinish.Code, loginFinish.Body.String())
	}
	sessionCookie = loginFinish.Result().Cookies()[0]
	_, userAuth, _ := h.store.GetUser("ari")
	if userAuth.WebAuthn.Passkeys[0].SignCount != 1 {
		t.Fatalf("sign_count = %d, want 1", userAuth.WebAuthn.Passkeys[0].SignCount)
	}

	// 4. Regenerate MCP token immediately invalidates the previous token.
	regenRec := h.doJSON(t, http.MethodPost, "/api/mcp/regenerate", nil, sessionCookie)
	if regenRec.Code != http.StatusOK {
		t.Fatalf("regenerate status = %d", regenRec.Code)
	}
	var regenResp struct {
		MCPToken string `json:"mcp_token"`
	}
	_ = json.Unmarshal(regenRec.Body.Bytes(), &regenResp)
	if _, ok := h.store.AuthenticateMCPToken(finishResp.MCPToken); ok {
		t.Fatal("previous MCP token should be invalid immediately after regenerate")
	}
	if u, ok := h.store.AuthenticateMCPToken(regenResp.MCPToken); !ok || u != "ari" {
		t.Fatalf("new MCP token auth = (%q, %v), want (ari, true)", u, ok)
	}

	// 5. Passkeys: cannot delete last passkey, can add second and then delete first.
	firstPasskeyID := userAuth.WebAuthn.Passkeys[0].ID
	if rec := h.doJSON(t, http.MethodDelete, "/api/passkeys/"+firstPasskeyID, nil, sessionCookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("delete last passkey status = %d, want 400", rec.Code)
	}

	addBegin := h.doJSON(t, http.MethodPost, "/api/passkeys/begin", nil, sessionCookie)
	var addBeginResp struct {
		ChallengeID string         `json:"challenge_id"`
		PublicKey   map[string]any `json:"publicKey"`
	}
	_ = json.Unmarshal(addBegin.Body.Bytes(), &addBeginResp)
	pk2 := newTestAuthenticator(t, "blkhole.example", "https://blkhole.example")
	addFinish := h.doJSON(t, http.MethodPost, "/api/passkeys/finish", map[string]any{
		"challenge_id": addBeginResp.ChallengeID,
		"name":         "iPhone",
		"credential":   pk2.attest(t, addBeginResp.PublicKey),
	}, sessionCookie)
	if addFinish.Code != http.StatusCreated {
		t.Fatalf("add passkey status = %d body=%s", addFinish.Code, addFinish.Body.String())
	}
	if rec := h.doJSON(t, http.MethodDelete, "/api/passkeys/"+firstPasskeyID, nil, sessionCookie); rec.Code != http.StatusOK {
		t.Fatalf("delete passkey when 2 exist status = %d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Device deletion removes hash, cleans schedules, and makes DNS immediately return REFUSED.
	devHash, err := h.store.AddDevice("ari", "iphone", config.OSIOS)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpdateUserConfig("ari", func(cfg *config.UserConfig) error {
		cfg.Lists = map[string]config.ListDef{"custom": {Block: []string{"ads.example"}}}
		cfg.Schedules = map[string]config.ScheduleDef{
			"focus": {
				Devices: config.DeviceTargets{Names: []string{"iphone"}},
				Lists:   []string{"custom"},
				When:    map[string]string{"weekdays": "09:00-17:00"},
			},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Before deletion, the device hash is known to the live DNS snapshot.
	if _, ok := h.blocker.Snapshot().ByDeviceHash[devHash]; !ok {
		t.Fatal("expected device hash to be active in DNS snapshot before DELETE")
	}

	// GET /api/me reflects devices, passkeys, and logging.
	meRec := h.doJSON(t, http.MethodGet, "/api/me", nil, sessionCookie)
	if meRec.Code != http.StatusOK {
		t.Fatalf("GET /api/me status = %d", meRec.Code)
	}
	var me meResponse
	_ = json.Unmarshal(meRec.Body.Bytes(), &me)
	if me.Username != "ari" || len(me.Devices) != 1 || me.Devices[0].Name != "iphone" || len(me.Passkeys) != 1 || !me.Logging {
		t.Fatalf("unexpected /api/me response: %+v", me)
	}

	if rec := h.doJSON(t, http.MethodDelete, "/api/devices/iphone", nil, sessionCookie); rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/devices/iphone status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Verify schedule cleanup and immediate DNS REFUSED on resolver.
	userCfg, userAuth, _ := h.store.GetUser("ari")
	if len(userCfg.Devices) != 0 || len(userCfg.Schedules) != 0 || len(userAuth.Devices) != 0 {
		t.Fatalf("expected device and single-device schedule removed, got devices=%v schedules=%v auth=%v", userCfg.Devices, userCfg.Schedules, userAuth.Devices)
	}
	resolver := services.NewResolver(h.blocker, nil, services.BlockIPs{})
	query := new(dns.Msg)
	query.SetQuestion("example.com.", dns.TypeA)
	resp, err := resolver.Resolve(query, devHash)
	if err != nil {
		t.Fatalf("resolver.Resolve error: %v", err)
	}
	if resp.Rcode != dns.RcodeRefused {
		t.Fatalf("DNS Rcode after device deletion = %s, want REFUSED", dns.RcodeToString[resp.Rcode])
	}

	// 7. Toggle logging and delete logs.
	if rec := h.doJSON(t, http.MethodPut, "/api/logging", map[string]bool{"enabled": false}, sessionCookie); rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/logging status = %d body=%s", rec.Code, rec.Body.String())
	}
	userCfg, _, _ = h.store.GetUser("ari")
	if userCfg.Settings.LoggingEnabled() {
		t.Fatal("expected logging to be disabled after PUT /api/logging")
	}

	logFile := filepath.Join(h.store.Paths().UserLogsDir("ari"), "2026-12-21.parquet")
	if err := os.MkdirAll(filepath.Dir(logFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logFile, []byte("dummy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := h.doJSON(t, http.MethodDelete, "/api/logs", nil, sessionCookie); rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/logs status = %d", rec.Code)
	}
	if _, err := os.Stat(logFile); !os.IsNotExist(err) {
		t.Fatalf("expected log file deleted, stat err=%v", err)
	}

	// Verify POST /api/logout clears the session cookie cleanly.
	logoutRec := h.doJSON(t, http.MethodPost, "/api/logout", nil, sessionCookie)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("POST /api/logout status = %d", logoutRec.Code)
	}
	if cookies := logoutRec.Result().Cookies(); len(cookies) != 1 || cookies[0].MaxAge != -1 {
		t.Fatalf("expected MaxAge=-1 cleared cookie from /api/logout, got %+v", cookies)
	}

	// 8. Delete account requires fresh passkey assertion and removes all user files.
	if rec := h.doJSON(t, http.MethodPost, "/api/account/delete/finish", map[string]any{
		"challenge_id": "invalid",
		"credential":   json.RawMessage(`{}`),
	}, sessionCookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("delete account with invalid challenge = %d, want 400", rec.Code)
	}

	delBegin := h.doJSON(t, http.MethodPost, "/api/account/delete/begin", nil, sessionCookie)
	if delBegin.Code != http.StatusOK {
		t.Fatalf("delete account begin status = %d", delBegin.Code)
	}
	var delBeginResp struct {
		ChallengeID string         `json:"challenge_id"`
		PublicKey   map[string]any `json:"publicKey"`
	}
	_ = json.Unmarshal(delBegin.Body.Bytes(), &delBeginResp)

	delFinish := h.doJSON(t, http.MethodPost, "/api/account/delete/finish", map[string]any{
		"challenge_id": delBeginResp.ChallengeID,
		"credential":   pk2.assert(t, delBeginResp.PublicKey),
	}, sessionCookie)
	if delFinish.Code != http.StatusOK {
		t.Fatalf("delete account finish status = %d body=%s", delFinish.Code, delFinish.Body.String())
	}
	if h.store.UserExists("ari") {
		t.Fatal("user should be deleted after POST /api/account/delete/finish")
	}
	// Session cookie should now be rejected by /api/me.
	if rec := h.doJSON(t, http.MethodGet, "/api/me", nil, sessionCookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/me after account deletion = %d, want 401", rec.Code)
	}
}
