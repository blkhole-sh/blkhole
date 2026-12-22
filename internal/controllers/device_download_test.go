package controllers

import (
	"encoding/base64"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-chi/chi/v5"
)

func TestDeviceDownloadProfileAndQR(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	paths, err := store.ResolvePaths(t.TempDir(), "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(paths, store.Options{Now: clock})
	if err != nil {
		t.Fatal(err)
	}

	// Register a user and a macOS device.
	inv, err := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CompleteInviteRegistration(inv.Hash, "ari", "", config.PasskeyRecord{
		ID: "cred1", Name: "Mac", PublicKey: "pk1",
	}); err != nil {
		t.Fatal(err)
	}
	devHash, err := st.AddDevice("ari", "macbook", config.OSMacOS)
	if err != nil {
		t.Fatal(err)
	}

	ca, err := services.NewRootCAService(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatalf("NewRootCAService: %v", err)
	}

	ctrl := NewDeviceDownloadController(st, ca, DeviceDownloadConfig{
		BaseURL: "https://blkhole.example",
		Domain:  "blkhole.example",
	})
	r := chi.NewRouter()
	r.Get("/d/{token}", ctrl.DownloadProfile)
	r.Get("/d/{token}/qr", ctrl.QRPage)

	dl, err := st.CreateDownloadToken("ari", "macbook", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreateDownloadToken: %v", err)
	}

	// 1. Download .mobileconfig twice (verifying non-consuming TTL behavior for Safari preview).
	for attempt := 1; attempt <= 2; attempt++ {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://blkhole.example/d/"+dl.Token, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d: GET /d/{token} = %d, want 200", attempt, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/x-apple-aspen-config" {
			t.Fatalf("Content-Type = %q, want application/x-apple-aspen-config", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
		body := rec.Body.String()
		expectedDoH := "https://" + devHash + ".blkhole.example/dns-query"
		if !strings.Contains(body, expectedDoH) {
			t.Fatalf(".mobileconfig missing DoH URL %q", expectedDoH)
		}
		expectedCA := base64.StdEncoding.EncodeToString(ca.RootCertificate().Raw)
		if !strings.Contains(body, expectedCA) {
			t.Fatal(".mobileconfig missing embedded Root CA certificate")
		}
		// Ensure output is well-formed XML.
		var parsed any
		if err := xml.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			t.Fatalf(".mobileconfig is not valid XML: %v", err)
		}
	}

	// 2. QR page renders self-contained HTML with crisp inline SVG QR code.
	qrRec := httptest.NewRecorder()
	r.ServeHTTP(qrRec, httptest.NewRequest(http.MethodGet, "https://blkhole.example/d/"+dl.Token+"/qr", nil))
	if qrRec.Code != http.StatusOK {
		t.Fatalf("GET /d/{token}/qr = %d, want 200", qrRec.Code)
	}
	if got := qrRec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("QR Content-Type = %q, want text/html", got)
	}
	if got := qrRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("QR Cache-Control = %q, want no-store", got)
	}
	if got := qrRec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("QR Referrer-Policy = %q, want no-referrer", got)
	}
	qrBody := qrRec.Body.String()
	if !strings.Contains(qrBody, "<svg ") || !strings.Contains(qrBody, "/d/"+dl.Token) || !strings.Contains(qrBody, "macbook") {
		t.Fatalf("QR page missing expected SVG or download link: %s", qrBody)
	}
	if strings.Contains(qrBody, "fonts.googleapis.com") || strings.Contains(qrBody, "<script") {
		t.Fatalf("QR page should remain self-contained without third-party fonts or JS")
	}

	// 3. After 5-minute TTL expires, both /d/{token} and /d/{token}/qr return 404.
	now = now.Add(5*time.Minute + time.Second)
	for _, p := range []string{"/d/" + dl.Token, "/d/" + dl.Token + "/qr"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://blkhole.example"+p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expired GET %s = %d, want 404", p, rec.Code)
		}
	}

	// 4. Without Root CA configured, .mobileconfig still renders valid DNS-only XML.
	noCACtrl := NewDeviceDownloadController(st, nil, DeviceDownloadConfig{
		BaseURL: "https://blkhole.example",
		Domain:  "blkhole.example",
	})
	noCARouter := chi.NewRouter()
	noCARouter.Get("/d/{token}", noCACtrl.DownloadProfile)
	dl2, err := st.CreateDownloadToken("ari", "macbook", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	noCARouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://blkhole.example/d/"+dl2.Token, nil))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "com.apple.security.root") {
		t.Fatalf("expected valid DNS-only mobileconfig without Root CA, status=%d", rec.Code)
	}

	// 5. Removing and recreating a device under the same name MUST NOT revive the old download token.
	if err := st.RemoveDevice("ari", "macbook"); err != nil {
		t.Fatal(err)
	}
	recAfter := httptest.NewRecorder()
	noCARouter.ServeHTTP(recAfter, httptest.NewRequest(http.MethodGet, "https://blkhole.example/d/"+dl2.Token, nil))
	if recAfter.Code != http.StatusNotFound {
		t.Fatalf("GET /d/{token} after device removal = %d, want 404", recAfter.Code)
	}
	if _, err := st.AddDevice("ari", "macbook", config.OSMacOS); err != nil {
		t.Fatal(err)
	}
	recRecreated := httptest.NewRecorder()
	noCARouter.ServeHTTP(recRecreated, httptest.NewRequest(http.MethodGet, "https://blkhole.example/d/"+dl2.Token, nil))
	if recRecreated.Code != http.StatusNotFound {
		t.Fatalf("GET /d/{token} after same-name device recreation = %d, want 404", recRecreated.Code)
	}

	// 6. Local port mode / localhost rejects .mobileconfig generation (requires public HTTPS domain).
	localCtrl := NewDeviceDownloadController(st, nil, DeviceDownloadConfig{
		BaseURL: "http://localhost:8080",
		Domain:  "localhost",
		Port:    "8080",
	})
	localRouter := chi.NewRouter()
	localRouter.Get("/d/{token}", localCtrl.DownloadProfile)
	dl3, err := st.CreateDownloadToken("ari", "macbook", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	recLocal := httptest.NewRecorder()
	localRouter.ServeHTTP(recLocal, httptest.NewRequest(http.MethodGet, "http://localhost:8080/d/"+dl3.Token, nil))
	if recLocal.Code != http.StatusBadRequest {
		t.Fatalf("GET /d/{token} in local port mode = %d, want 400", recLocal.Code)
	}
}
