package controllers

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/services"
)

type stubRootCAService struct {
	cert *x509.Certificate
}

func (s *stubRootCAService) CertificateForHost(string) (*tls.Certificate, error) {
	return nil, nil
}

func (s *stubRootCAService) RootCertificate() *x509.Certificate {
	return s.cert
}

func TestCAControllerDownloadCert(t *testing.T) {
	ca, err := services.NewRootCAService(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatalf("NewRootCAService failed: %v", err)
	}

	controller := NewCAController(ca)
	req := httptest.NewRequest(http.MethodGet, "/api/ca.cer", nil)
	w := httptest.NewRecorder()
	controller.DownloadCert(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if got := w.Header().Get("Content-Type"); got != "application/x-x509-ca-cert" {
		t.Errorf("Content-Type = %q, want %q", got, "application/x-x509-ca-cert")
	}
	if got := w.Header().Get("Content-Disposition"); got != `attachment; filename="blkhole-root-ca.cer"` {
		t.Errorf("Content-Disposition = %q, want attachment filename", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store")
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want %q", got, "nosniff")
	}

	block, rest := pem.Decode(w.Body.Bytes())
	if block == nil {
		t.Fatal("response body is not valid PEM")
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		t.Errorf("unexpected trailing data after PEM block: %d bytes", len(rest))
	}
	if block.Type != "CERTIFICATE" {
		t.Errorf("PEM block type = %q, want %q", block.Type, "CERTIFICATE")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("x509.ParseCertificate failed: %v", err)
	}
	if !cert.IsCA {
		t.Error("downloaded certificate is not marked as CA")
	}
	if !bytes.Equal(cert.Raw, ca.RootCertificate().Raw) {
		t.Error("downloaded certificate does not match active Root CA")
	}
}

func TestCAControllerDownloadCertUnavailable(t *testing.T) {
	tests := []struct {
		name string
		ca   services.RootCAService
	}{
		{name: "nil service", ca: nil},
		{name: "nil certificate", ca: &stubRootCAService{cert: nil}},
		{name: "empty raw certificate", ca: &stubRootCAService{cert: &x509.Certificate{}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			controller := NewCAController(tt.ca)
			req := httptest.NewRequest(http.MethodGet, "/api/ca.cer", nil)
			w := httptest.NewRecorder()
			controller.DownloadCert(w, req)

			if w.Code != http.StatusServiceUnavailable {
				t.Errorf("status = %d, want %d", w.Code, http.StatusServiceUnavailable)
			}
		})
	}
}
