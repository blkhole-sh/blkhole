package app

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	schema "github.com/blkhole-sh/blkhole/internal/db"
	chimw "github.com/go-chi/chi/v5/middleware"
)

func testWebFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html": {Data: []byte(`<!doctype html><html><body><div id="root"></div></body></html>`)},
	}
}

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
	router := newApp(cfg, db, testWebFS(), "false").router()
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
	router := newApp(cfg, db, testWebFS(), "false").router()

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
