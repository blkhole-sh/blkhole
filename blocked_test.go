package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	schema "github.com/blkhole-sh/blkhole/internal/db"
)

func TestPublicBlockedPage(t *testing.T) {
	db, err := schema.Open(filepath.Join(t.TempDir(), "blkhole.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Domain: "instance.example", UpstreamDNS: "127.0.0.1:53", Secret: []byte("test-secret")}
	initDependencies(cfg, db)
	router := initRouter(cfg)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://instance.example"+path, nil))
		return w
	}
	w := get("/blocked")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), `id="root"`) {
		t.Fatalf("expected the public SPA entry point, got %d %s", w.Code, w.Body.String())
	}
	w = get("/api/quote")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected a public JSON quote, got %d %s", w.Code, w.Body.String())
	}
}

func TestInstanceHostPolicy(t *testing.T) {
	policy := instanceHostPolicy("instance.example")
	for _, tc := range []struct {
		host    string
		allowed bool
	}{
		{"instance.example", true},
		{"device123.instance.example", true},
		{"nested.device123.instance.example", false},
		{"notinstance.example", false},
		{"unrelated.test", false},
	} {
		t.Run(tc.host, func(t *testing.T) {
			if err := policy(t.Context(), tc.host); (err == nil) != tc.allowed {
				t.Fatalf("certificate policy: got %v, want allowed=%t", err, tc.allowed)
			}
		})
	}
}
