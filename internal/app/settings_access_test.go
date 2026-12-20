package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	schema "github.com/blkhole-sh/blkhole/internal/db"
)

func TestSettingsAccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.db")
	db, err := schema.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{UpstreamDNS: "9.9.9.9:53", Secret: []byte("test-secret")}
	a := newApp(cfg, db, testWebFS(), "false")
	r := a.router()
	admin, err := a.authService.Register("one@example.test", "test password", "")
	if err != nil {
		t.Fatal(err)
	}
	member, err := a.authService.Register("two@example.test", "test password", "")
	if err != nil {
		t.Fatal(err)
	}
	if admin.User.ID != 1 || member.User.ID != 2 {
		t.Fatal("unexpected IDs on fresh instance")
	}
	request := func(method, path, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.AddCookie(&http.Cookie{Name: "access_token", Value: token})
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	for _, method := range []string{"GET", "PATCH"} {
		for _, token := range []string{"", "invalid"} {
			request(method, "/api/settings", token, "", http.StatusUnauthorized)
		}
		request(method, "/api/settings", member.AccessToken, `{"upstreamDns":"8.8.8.8:53"}`, http.StatusForbidden)
	}
	readDNS := func(want string) {
		t.Helper()
		w := request("GET", "/api/settings", admin.AccessToken, "", http.StatusOK)
		var got struct {
			UpstreamDNS string `json:"upstreamDns"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.UpstreamDNS != want {
			t.Fatalf("upstream: %s", w.Body.String())
		}
	}
	readDNS("9.9.9.9:53")
	request("PATCH", "/api/settings", admin.AccessToken, `{"upstreamDns":"1.1.1.1:53"}`, http.StatusOK)
	readDNS("1.1.1.1:53")
	assertRole := func(w *httptest.ResponseRecorder, want bool) {
		t.Helper()
		var user struct {
			IsAdmin *bool `json:"isAdmin"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &user); err != nil || user.IsAdmin == nil || *user.IsAdmin != want {
			t.Fatalf("want isAdmin=%t: %s", want, w.Body.String())
		}
	}
	assertRole(request("GET", "/api/auth/me", admin.AccessToken, "", http.StatusOK), true)
	assertRole(request("PATCH", "/api/users/2", member.AccessToken, `{"email":"changed@example.test","id":1,"isAdmin":true}`, http.StatusOK), false)
	if _, err := a.users.FindByEmail("changed@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := a.users.Delete(1); err != nil {
		t.Fatal(err)
	}
	assertRole(request("GET", "/api/auth/me", member.AccessToken, "", http.StatusOK), false)
	for _, method := range []string{"GET", "PATCH"} {
		request(method, "/api/settings", admin.AccessToken, "", http.StatusUnauthorized)
		request(method, "/api/settings", member.AccessToken, `{"upstreamDns":"8.8.8.8:53"}`, http.StatusForbidden)
	}

	// Deregister the last remaining account and start again with the same DB.
	request("DELETE", "/api/users/2", member.AccessToken, "", http.StatusNoContent)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := schema.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := schema.Init(reopened); err != nil {
		t.Fatal(err)
	}
	a = newApp(cfg, reopened, testWebFS(), "false")
	r = a.router()
	next, err := a.authService.Register("new@example.test", "test password", "")
	if err != nil {
		t.Fatal(err)
	}
	if next.User.ID <= member.User.ID {
		t.Errorf("signup after restart got ID %d, want >%d", next.User.ID, member.User.ID)
	}
	assertRole(request("GET", "/api/auth/me", next.AccessToken, "", http.StatusOK), false)
	request("GET", "/api/settings", next.AccessToken, "", http.StatusForbidden)
	request("PATCH", "/api/settings", next.AccessToken, `{"upstreamDns":"8.8.8.8:53"}`, http.StatusForbidden)
}
