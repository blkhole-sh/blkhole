package app

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	schema "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/services"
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
	ca, err := services.NewRootCAService(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Domain: "instance.example", UpstreamDNS: "127.0.0.1:53", Secret: []byte("test-secret"), RootCA: ca}
	router := newApp(cfg, db, testWebFS(), "false").router()
	request := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, "https://instance.example"+path, nil))
		return w
	}
	w := request(http.MethodGet, "/blocked")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), `id="root"`) {
		t.Fatalf("expected the public SPA entry point, got %d %s", w.Code, w.Body.String())
	}
	w = request(http.MethodGet, "/api/quote")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected a public JSON quote, got %d %s", w.Code, w.Body.String())
	}
	w = request(http.MethodHead, "/api/ca.cer")
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Fatalf("HEAD /api/ca.cer: status=%d bodyLen=%d", w.Code, w.Body.Len())
	}
	w = request(http.MethodGet, "/api/ca.cer")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/x-x509-ca-cert" {
		t.Fatalf("expected public Root CA cert, got %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	if got := w.Header().Get("Content-Disposition"); got != `attachment; filename="blkhole-root-ca.cer"` {
		t.Fatalf("unexpected Content-Disposition: %q", got)
	}
	block, _ := pem.Decode(w.Body.Bytes())
	if block == nil {
		t.Fatal("expected PEM certificate from /api/ca.cer")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !bytes.Equal(cert.Raw, ca.RootCertificate().Raw) {
		t.Fatalf("unexpected certificate from /api/ca.cer: err=%v", err)
	}

	noCACfg := &Config{Domain: "localhost", Port: "8080", UpstreamDNS: "127.0.0.1:53", Secret: []byte("test-secret")}
	noCARouter := newApp(noCACfg, db, testWebFS(), "false").router()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := httptest.NewRecorder()
		noCARouter.ServeHTTP(rec, httptest.NewRequest(method, "http://localhost:8080/api/ca.cer", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s /api/ca.cer without Root CA = %d, want 503", method, rec.Code)
		}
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
