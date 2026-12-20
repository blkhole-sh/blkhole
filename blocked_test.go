package main

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	schema "github.com/blkhole-sh/blkhole/internal/db"
	chimw "github.com/go-chi/chi/v5/middleware"
	"golang.org/x/crypto/acme/autocert"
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

func TestRouterForeignHostNotLogged(t *testing.T) {
	db, err := schema.Open(filepath.Join(t.TempDir(), "blkhole.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	prevLogger := chimw.DefaultLogger
	chimw.DefaultLogger = chimw.RequestLogger(&chimw.DefaultLogFormatter{
		Logger:  log.New(&logBuf, "", 0),
		NoColor: true,
	})
	t.Cleanup(func() { chimw.DefaultLogger = prevLogger })

	cfg := &Config{Domain: "instance.example", UpstreamDNS: "127.0.0.1:53", Secret: []byte("test-secret")}
	initDependencies(cfg, db)
	router := initRouter(cfg)

	// Foreign top-level navigation returns 302 and writes nothing to the request log.
	navReq := httptest.NewRequest(http.MethodGet, "https://www.instagram.com/reels/private?token=secret123", nil)
	navReq.Header.Set("Sec-Fetch-Mode", "navigate")
	navReq.Header.Set("Cookie", "session=topsecret")
	navRes := httptest.NewRecorder()
	router.ServeHTTP(navRes, navReq)

	if navRes.Code != http.StatusFound || navRes.Header().Get("Location") != "https://instance.example/blocked" || navRes.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("foreign navigation: status=%d location=%q cache=%q", navRes.Code, navRes.Header().Get("Location"), navRes.Header().Get("Cache-Control"))
	}
	if logBuf.Len() != 0 {
		t.Fatalf("foreign navigation leaked into request log: %q", logBuf.String())
	}

	// Foreign subresource returns 204 and writes nothing to the request log.
	subReq := httptest.NewRequest(http.MethodGet, "https://tracker.example/beacon.js?uid=secret456", nil)
	subReq.Header.Set("Sec-Fetch-Mode", "no-cors")
	subRes := httptest.NewRecorder()
	router.ServeHTTP(subRes, subReq)

	if subRes.Code != http.StatusNoContent || subRes.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("foreign subresource: status=%d cache=%q", subRes.Code, subRes.Header().Get("Cache-Control"))
	}
	if logBuf.Len() != 0 {
		t.Fatalf("foreign subresource leaked into request log: %q", logBuf.String())
	}

	// Own domain still routes normally and logs as before.
	ownReq := httptest.NewRequest(http.MethodGet, "https://instance.example/blocked", nil)
	ownRes := httptest.NewRecorder()
	router.ServeHTTP(ownRes, ownReq)
	if ownRes.Code != http.StatusOK {
		t.Fatalf("own domain status = %d, want 200", ownRes.Code)
	}
	if !strings.Contains(logBuf.String(), "/blocked") {
		t.Fatalf("expected own-domain request to be logged, got %q", logBuf.String())
	}
}

func TestACMEHTTPHandler(t *testing.T) {
	const domain = "instance.example"
	m := &autocert.Manager{
		Cache:      autocert.DirCache(t.TempDir()),
		HostPolicy: instanceHostPolicy(domain),
	}
	handler := acmeHTTPHandler(m, domain)

	// ACME HTTP-01 paths bypass BlockedHostRedirect and reach autocert directly.
	acmeReq := httptest.NewRequest(http.MethodGet, "http://instance.example/.well-known/acme-challenge/test-token", nil)
	acmeReq.Header.Set("Sec-Fetch-Mode", "navigate")
	acmeRes := httptest.NewRecorder()
	handler.ServeHTTP(acmeRes, acmeReq)
	if acmeRes.Header().Get("Location") != "" || acmeRes.Code == http.StatusFound || acmeRes.Code == http.StatusNoContent {
		t.Fatalf("ACME challenge was intercepted: status=%d location=%q", acmeRes.Code, acmeRes.Header().Get("Location"))
	}

	// Plain-HTTP foreign navigation redirects to https://<domain>/blocked.
	navReq := httptest.NewRequest(http.MethodGet, "http://www.instagram.com/reels", nil)
	navReq.Header.Set("Sec-Fetch-Mode", "navigate")
	navRes := httptest.NewRecorder()
	handler.ServeHTTP(navRes, navReq)
	if navRes.Code != http.StatusFound || navRes.Header().Get("Location") != "https://instance.example/blocked" || navRes.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("plain-HTTP foreign navigation: status=%d location=%q cache=%q", navRes.Code, navRes.Header().Get("Location"), navRes.Header().Get("Cache-Control"))
	}

	// Plain-HTTP foreign subresource returns 204 No Content.
	subReq := httptest.NewRequest(http.MethodGet, "http://tracker.example/ad.js", nil)
	subReq.Header.Set("Sec-Fetch-Mode", "no-cors")
	subRes := httptest.NewRecorder()
	handler.ServeHTTP(subRes, subReq)
	if subRes.Code != http.StatusNoContent || subRes.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("plain-HTTP foreign subresource: status=%d cache=%q", subRes.Code, subRes.Header().Get("Cache-Control"))
	}

	// Plain-HTTP own domain preserves autocert's HTTPS redirect.
	ownReq := httptest.NewRequest(http.MethodGet, "http://instance.example/dashboard", nil)
	ownReq.Header.Set("Sec-Fetch-Mode", "navigate")
	ownRes := httptest.NewRecorder()
	handler.ServeHTTP(ownRes, ownReq)
	if ownRes.Code != http.StatusFound || ownRes.Header().Get("Location") != "https://instance.example/dashboard" {
		t.Fatalf("plain-HTTP own domain: status=%d location=%q", ownRes.Code, ownRes.Header().Get("Location"))
	}
}
