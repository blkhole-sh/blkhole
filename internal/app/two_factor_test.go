package app

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	schema "github.com/blkhole-sh/blkhole/internal/db"
)

const factorPassword = "fixture-only password"

type factorClient struct {
	app    *App
	router http.Handler
	email  string
}

func newFactorClient(t *testing.T) factorClient {
	t.Helper()
	db, err := schema.Open(filepath.Join(t.TempDir(), "two-factor.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Secret: bytes.Repeat([]byte{'x'}, 32), UpstreamDNS: "127.0.0.1:53"}
	a := newApp(cfg, db, testWebFS(), "false")
	c := factorClient{app: a, router: a.router(), email: "factor@example.test"}
	// Seed without the public registration handler's external breach check or list downloads.
	if _, err := a.authService.Register(c.email, factorPassword, "Asia/Kathmandu"); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c factorClient) call(path string, body map[string]string, cookies []*http.Cookie, addr string) *httptest.ResponseRecorder {
	data, _ := json.Marshal(body) // string-only map
	method := http.MethodPost
	if path == "me" {
		method = http.MethodGet
	}
	r := httptest.NewRequest(method, "/api/auth/"+path, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	if addr != "" {
		r.RemoteAddr = addr
	}
	for _, cookie := range cookies {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	c.router.ServeHTTP(w, r)
	return w
}

func (c factorClient) login(code, addr string) *httptest.ResponseRecorder {
	body := map[string]string{"email": c.email, "password": factorPassword}
	if code != "" {
		body["code"] = code
	}
	return c.call("login", body, nil, addr)
}

func factorStatus(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("HTTP status = %d, want %d", w.Code, want)
	}
}

func factorCookies(t *testing.T, w *httptest.ResponseRecorder, cleared bool) []*http.Cookie {
	t.Helper()
	cookies := w.Result().Cookies()
	for _, name := range []string{"access_token", "refresh_token"} {
		found := false
		for _, cookie := range cookies {
			if cookie.Name == name {
				found = cookie.HttpOnly && cookie.Path == "/"
				if cleared {
					found = found && cookie.Value == "" && (cookie.MaxAge < 0 || (!cookie.Expires.IsZero() && cookie.Expires.Before(time.Now())))
				} else {
					found = found && cookie.Value != ""
				}
			}
		}
		if !found {
			t.Fatalf("expected %s cookie (cleared=%t)", name, cleared)
		}
	}
	return cookies
}

func noFactorCookies(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if len(w.Header().Values("Set-Cookie")) != 0 {
		t.Fatal("unexpected Set-Cookie")
	}
}

// Check the raw response and the readable JWT claims, not just the typed DTO.
func noFactorLeak(t *testing.T, w *httptest.ResponseRecorder, sensitive ...string) {
	t.Helper()
	text := w.Body.String()
	for _, cookie := range w.Result().Cookies() {
		if parts := strings.Split(cookie.Value, "."); len(parts) == 3 {
			claims, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				t.Fatal(err)
			}
			text += string(claims)
		}
	}
	for _, value := range sensitive {
		if value != "" && strings.Contains(text, value) {
			t.Fatal("response exposed a factor credential")
		}
	}
}

func factorEnabled(t *testing.T, w *httptest.ResponseRecorder, want bool) {
	t.Helper()
	factorStatus(t, w, http.StatusOK)
	var dto struct {
		TwoFactorEnabled                              *bool `json:"twoFactorEnabled"`
		Code, Seed, Secret, OtpauthURL, RecoveryCodes json.RawMessage
	}
	if err := json.Unmarshal(w.Body.Bytes(), &dto); err != nil || dto.TwoFactorEnabled == nil || *dto.TwoFactorEnabled != want {
		t.Fatalf("expected twoFactorEnabled=%t in user DTO", want)
	}
	if dto.Code != nil || dto.Seed != nil || dto.Secret != nil || dto.OtpauthURL != nil || dto.RecoveryCodes != nil {
		t.Fatal("user DTO includes a factor credential field")
	}
}

// Independent RFC 6238 SHA-1 / 6-digit / 30-second authenticator.
func factorCode(t *testing.T, secret string, step int64) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(secret, "="))
	if err != nil {
		t.Fatal("setup did not return a base32 secret")
	}
	mac := hmac.New(sha1.New, key)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(step)))
	hash := mac.Sum(nil)
	offset := int(hash[len(hash)-1] & 15)
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(hash[offset:])&0x7fffffff)%1000000)
}

func wrongFactorCode(t *testing.T, secret string) string {
	t.Helper()
	step := time.Now().Unix() / 30
	valid := []string{factorCode(t, secret, step-1), factorCode(t, secret, step), factorCode(t, secret, step+1)}
	for i := 0; ; i++ {
		code := fmt.Sprintf("%06d", i)
		if code != valid[0] && code != valid[1] && code != valid[2] {
			return code
		}
	}
}

func (c factorClient) setup(t *testing.T, cookies []*http.Cookie) string {
	t.Helper()
	w := c.call("2fa/setup", map[string]string{"password": factorPassword}, cookies, "")
	factorStatus(t, w, http.StatusOK)
	var setup struct{ Secret, OtpauthURL string }
	if err := json.Unmarshal(w.Body.Bytes(), &setup); err != nil || setup.Secret == "" {
		t.Fatal("missing enrollment secret")
	}
	u, err := url.Parse(setup.OtpauthURL)
	if err != nil || u.Scheme != "otpauth" || u.Host != "totp" || u.Query().Get("secret") != setup.Secret {
		t.Fatal("invalid authenticator enrollment URI")
	}
	return setup.Secret
}

func (c factorClient) confirm(t *testing.T, cookies []*http.Cookie, secret string) []string {
	t.Helper()
	prior := factorCode(t, secret, time.Now().Unix()/30-1)
	w := c.call("2fa/confirm", map[string]string{"code": prior}, cookies, "")
	factorStatus(t, w, http.StatusOK)
	factorCookies(t, w, true)
	noFactorLeak(t, w, secret)
	var enrollment struct {
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &enrollment); err != nil || len(enrollment.RecoveryCodes) < 2 {
		t.Fatal("expected distinct recovery codes")
	}
	seen := map[string]bool{}
	for _, code := range enrollment.RecoveryCodes {
		if code == "" || seen[code] {
			t.Fatal("empty or duplicate recovery code")
		}
		seen[code] = true
	}
	return enrollment.RecoveryCodes
}

func (c factorClient) revoked(t *testing.T, cookies []*http.Cookie) {
	t.Helper()
	factorStatus(t, c.call("me", nil, cookies, ""), http.StatusUnauthorized)
	factorStatus(t, c.call("refresh", nil, cookies, ""), http.StatusUnauthorized)
}

// Release two login requests together. Exactly one may spend this factor.
func (c factorClient) spendOnce(t *testing.T, code string, sensitive []string) []*http.Cookie {
	t.Helper()
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-start
			results <- c.login(code, "")
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.Code != http.StatusOK {
		a, b = b, a
	}
	factorStatus(t, a, http.StatusOK)
	factorStatus(t, b, http.StatusUnauthorized)
	noFactorCookies(t, b)
	noFactorLeak(t, a, sensitive...)
	noFactorLeak(t, b, sensitive...)
	return factorCookies(t, a, false)
}

func TestTwoFactorLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newFactorClient(t)
		login := c.login("", "")
		factorStatus(t, login, http.StatusOK)
		old := factorCookies(t, login, false)
		factorStatus(t, c.call("2fa/setup", map[string]string{"password": factorPassword}, nil, ""), http.StatusUnauthorized)
		factorStatus(t, c.call("2fa/setup", map[string]string{"password": "wrong-password"}, old, ""), http.StatusForbidden)
		factorStatus(t, c.call("2fa/confirm", map[string]string{"code": "123456"}, old, ""), http.StatusConflict)
		secret := c.setup(t, old)
		wrongCode := wrongFactorCode(t, secret)
		factorStatus(t, c.call("2fa/confirm", map[string]string{"code": wrongCode}, old, ""), http.StatusForbidden)
		before := c.call("me", nil, old, "")
		factorEnabled(t, before, false)
		noFactorLeak(t, before, secret)
		time.Sleep(time.Second) // distinct JWT issuance times on the virtual clock
		pendingLogin := c.login("", "")
		factorStatus(t, pendingLogin, http.StatusOK)
		pendingSession := factorCookies(t, pendingLogin, false)
		noFactorLeak(t, pendingLogin, secret)

		recovery := c.confirm(t, old, secret)
		sensitive := append([]string{secret}, recovery...)
		c.revoked(t, old)
		c.revoked(t, pendingSession)
		challenge := c.login("", "")
		factorStatus(t, challenge, http.StatusOK)
		noFactorCookies(t, challenge)
		noFactorLeak(t, challenge, sensitive...)
		var result struct {
			RequiresTwoFactor bool `json:"requiresTwoFactor"`
		}
		if err := json.Unmarshal(challenge.Body.Bytes(), &result); err != nil || !result.RequiresTwoFactor {
			t.Fatal("password-only login did not return a factor challenge")
		}
		invalid := c.login(wrongCode, "")
		factorStatus(t, invalid, http.StatusUnauthorized)
		noFactorCookies(t, invalid)
		noFactorLeak(t, invalid, sensitive...)

		session := c.spendOnce(t, factorCode(t, secret, time.Now().Unix()/30), sensitive)
		time.Sleep(time.Second)
		other := c.spendOnce(t, recovery[0], sensitive)
		me := c.call("me", nil, session, "")
		factorEnabled(t, me, true)
		noFactorLeak(t, me, sensitive...)

		// The profile PATCH constructs a separate User for its response DTO.
		patch := httptest.NewRequest(http.MethodPatch, "/api/users/1", strings.NewReader(`{"name":"Updated profile"}`))
		patch.Header.Set("Content-Type", "application/json")
		for _, cookie := range session {
			patch.AddCookie(cookie)
		}
		profile := httptest.NewRecorder()
		c.router.ServeHTTP(profile, patch)
		factorEnabled(t, profile, true)
		for _, w := range []*httptest.ResponseRecorder{me, profile} {
			var account struct {
				Timezone string `json:"timezone"`
				IsAdmin  bool   `json:"isAdmin"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &account); err != nil || account.Timezone != "Asia/Kathmandu" || !account.IsAdmin {
				t.Fatalf("enrolled account missing timezone or admin status: %s", w.Body.String())
			}
		}
		noFactorLeak(t, profile, sensitive...)

		factorStatus(t, c.call("2fa/setup", map[string]string{"password": factorPassword}, session, ""), http.StatusConflict)
		// Test disable's authorization independently of earlier invalid guesses.
		time.Sleep(6 * time.Minute)
		wrongCode = wrongFactorCode(t, secret)
		for _, body := range []map[string]string{
			{"password": "wrong-password", "code": recovery[1]},
			{"password": factorPassword, "code": wrongCode},
		} {
			w := c.call("2fa/disable", body, session, "")
			factorStatus(t, w, http.StatusForbidden)
			noFactorLeak(t, w, sensitive...)
		}
		disabled := c.call("2fa/disable", map[string]string{"password": factorPassword, "code": recovery[1]}, session, "")
		factorStatus(t, disabled, http.StatusNoContent)
		factorCookies(t, disabled, true)
		c.revoked(t, session)
		c.revoked(t, other)
		c.revoked(t, old) // disabling must not revive a pre-enrollment session
		fresh := c.login("", "")
		factorStatus(t, fresh, http.StatusOK)
		noFactorLeak(t, fresh, sensitive...)
		factorEnabled(t, c.call("me", nil, factorCookies(t, fresh, false), ""), false)
	})
}

func TestTwoFactorExpiredEnrollment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newFactorClient(t)
		old := factorCookies(t, c.login("", ""), false)
		secret := c.setup(t, old)
		time.Sleep(24 * time.Hour) // virtual time; reauthenticate to isolate pending enrollment expiry
		fresh := factorCookies(t, c.login("", ""), false)
		code := factorCode(t, secret, time.Now().Unix()/30)
		factorStatus(t, c.call("2fa/confirm", map[string]string{"code": code}, fresh, ""), http.StatusConflict)
		factorEnabled(t, c.call("me", nil, fresh, ""), false)
	})
}

func TestTwoFactorAccountThrottle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newFactorClient(t)
		old := factorCookies(t, c.login("", ""), false)
		secret := c.setup(t, old)
		c.confirm(t, old, secret)
		other := factorClient{app: c.app, router: c.router, email: "independent@example.test"}
		if _, err := c.app.authService.Register(other.email, factorPassword, ""); err != nil {
			t.Fatal(err)
		}
		otherSession := factorCookies(t, other.login("", ""), false)
		otherSecret := other.setup(t, otherSession)
		other.confirm(t, otherSession, otherSecret)

		wrong := wrongFactorCode(t, secret)
		for i := 1; i <= 6; i++ { // five failed proofs per account in the window
			w := c.login(wrong, fmt.Sprintf("192.0.2.%d:5000", i))
			noFactorCookies(t, w)
			if w.Code == http.StatusTooManyRequests {
				// A fresh address cannot use even a valid factor while this account is throttled.
				blocked := c.login(factorCode(t, secret, time.Now().Unix()/30), "198.51.100.1:5000")
				factorStatus(t, blocked, http.StatusTooManyRequests)
				noFactorCookies(t, blocked)
				independent := other.login(factorCode(t, otherSecret, time.Now().Unix()/30), "198.51.100.1:5000")
				factorStatus(t, independent, http.StatusOK)
				factorCookies(t, independent, false)
				return
			}
			factorStatus(t, w, http.StatusUnauthorized)
		}
		t.Fatal("account was not throttled across distinct client addresses")
	})
}
