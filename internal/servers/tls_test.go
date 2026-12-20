package servers

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/services"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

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

func TestSplitTLSConfigsDispatch(t *testing.T) {
	const domain = "instance.example"

	ca, err := services.NewRootCAService(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatalf("NewRootCAService failed: %v", err)
	}

	policy := instanceHostPolicy(domain)
	autocertMarker := &tls.Certificate{}
	var autocertCalls []string

	baseTLS := &tls.Config{
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			autocertCalls = append(autocertCalls, hello.ServerName)
			if err := policy(t.Context(), hello.ServerName); err != nil {
				return nil, err
			}
			return autocertMarker, nil
		},
	}

	httpTLS, dnsTLS := splitTLSConfigs(domain, baseTLS, ca)

	// 1. :443 delegates <domain> and <device>.<domain> to autocert.
	for _, host := range []string{domain, "device123." + domain, "DEVICE123." + domain} {
		cert, err := httpTLS.GetCertificate(&tls.ClientHelloInfo{ServerName: host})
		if err != nil {
			t.Fatalf("httpTLS.GetCertificate(%q) error: %v", host, err)
		}
		if cert != autocertMarker {
			t.Fatalf("httpTLS.GetCertificate(%q) did not delegate to autocert", host)
		}
	}

	// 2. :443 delegates ACME TLS-ALPN-01 challenges to autocert.
	cert, err := httpTLS.GetCertificate(&tls.ClientHelloInfo{
		ServerName:      "other.example.org",
		SupportedProtos: []string{acme.ALPNProto},
	})
	if err == nil || cert != nil {
		t.Fatalf("expected ACME challenge for foreign domain to be rejected by autocert policy, got cert=%v err=%v", cert, err)
	}

	// 3. :443 does not sign unauthorized subdomains of <domain> with the Root CA.
	for _, host := range []string{"nested.device." + domain, "." + domain} {
		if cert, err := httpTLS.GetCertificate(&tls.ClientHelloInfo{ServerName: host}); err == nil || cert != nil {
			t.Fatalf("expected %q to be rejected by autocert policy, got cert=%v err=%v", host, cert, err)
		}
	}

	// 4. :443 mints a Root CA-signed leaf certificate for valid third-party hostnames.
	prevAutocertCount := len(autocertCalls)
	leafCert, err := httpTLS.GetCertificate(&tls.ClientHelloInfo{ServerName: "www.instagram.com"})
	if err != nil {
		t.Fatalf("httpTLS.GetCertificate(www.instagram.com) error: %v", err)
	}
	if len(autocertCalls) != prevAutocertCount {
		t.Fatal("third-party hostname should not call autocert")
	}
	if leafCert == autocertMarker || leafCert.Leaf == nil {
		t.Fatal("expected CA-signed leaf certificate for third-party hostname")
	}
	if len(leafCert.Leaf.DNSNames) != 1 || leafCert.Leaf.DNSNames[0] != "www.instagram.com" {
		t.Fatalf("leaf SANs = %v, want [www.instagram.com]", leafCert.Leaf.DNSNames)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.RootCertificate())
	if _, err := leafCert.Leaf.Verify(x509.VerifyOptions{
		DNSName:   "www.instagram.com",
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		t.Fatalf("leaf certificate did not verify against Root CA: %v", err)
	}

	// 5. :443 rejects empty, IP-literal, and malformed SNIs without calling autocert.
	prevAutocertCount = len(autocertCalls)
	for _, bad := range []string{"", "127.0.0.1", "::1", "bad..host", "localhost"} {
		if cert, err := httpTLS.GetCertificate(&tls.ClientHelloInfo{ServerName: bad}); err == nil || cert != nil {
			t.Fatalf("expected %q to be rejected, got cert=%v err=%v", bad, cert, err)
		}
	}
	if len(autocertCalls) != prevAutocertCount {
		t.Fatal("invalid third-party SNIs should not call autocert")
	}

	// 6. :853 (DoT/DoQ) uses autocert only and never issues Root CA certificates.
	dnsOwnCert, err := dnsTLS.GetCertificate(&tls.ClientHelloInfo{ServerName: "device123." + domain})
	if err != nil || dnsOwnCert != autocertMarker {
		t.Fatalf("dnsTLS.GetCertificate(own device) = (%v, %v), want autocert cert", dnsOwnCert, err)
	}
	dnsForeignCert, err := dnsTLS.GetCertificate(&tls.ClientHelloInfo{ServerName: "www.instagram.com"})
	if err == nil || dnsForeignCert != nil {
		t.Fatalf("dnsTLS.GetCertificate(third-party) = (%v, %v), want rejection", dnsForeignCert, err)
	}
}

func TestInitTLSLocalMode(t *testing.T) {
	ca, err := services.NewRootCAService(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatalf("NewRootCAService failed: %v", err)
	}
	httpTLS, dnsTLS := InitTLS("localhost", "", ca)
	if httpTLS != nil || dnsTLS != nil {
		t.Fatalf("InitTLS(localhost) = (%v, %v), want (nil, nil)", httpTLS, dnsTLS)
	}
	httpTLS, dnsTLS = InitTLS("", "", nil)
	if httpTLS != nil || dnsTLS != nil {
		t.Fatalf("InitTLS(\"\") = (%v, %v), want (nil, nil)", httpTLS, dnsTLS)
	}
}

func TestInitRootCA(t *testing.T) {
	for _, domain := range []string{"", "localhost", "LOCALHOST."} {
		caDir := filepath.Join(t.TempDir(), "ca")
		if ca := InitRootCA(domain, caDir); ca != nil {
			t.Fatalf("InitRootCA(%q) = %v, want nil in local mode", domain, ca)
		}
		if _, err := os.Stat(caDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("InitRootCA(%q) created %s unexpectedly: %v", domain, caDir, err)
		}
	}

	caDir := filepath.Join(t.TempDir(), "ca")
	ca := InitRootCA("instance.example", caDir)
	if ca == nil || ca.RootCertificate() == nil {
		t.Fatal("InitRootCA(instance.example) returned nil CA")
	}
}

func TestSplitTLSConfigsPropagatesAutocertError(t *testing.T) {
	ca, err := services.NewRootCAService(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatalf("NewRootCAService failed: %v", err)
	}
	wantErr := errors.New("acme lookup failed")
	baseTLS := &tls.Config{
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return nil, wantErr
		},
	}

	httpTLS, _ := splitTLSConfigs("instance.example", baseTLS, ca)
	_, err = httpTLS.GetCertificate(&tls.ClientHelloInfo{ServerName: "instance.example"})
	if !errors.Is(err, wantErr) {
		t.Fatalf("got error %v, want %v (must not fall back to Root CA on autocert error)", err, wantErr)
	}
}

func TestSplitTLSConfigsCanonicalDomainAndMixedALPN(t *testing.T) {
	ca, err := services.NewRootCAService(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatalf("NewRootCAService failed: %v", err)
	}

	policy := instanceHostPolicy("instance.example.")
	autocertMarker := &tls.Certificate{}
	baseTLS := &tls.Config{
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if err := policy(t.Context(), hello.ServerName); err != nil {
				return nil, err
			}
			return autocertMarker, nil
		},
	}

	httpTLS, _ := splitTLSConfigs("instance.example.", baseTLS, ca)

	// Dotless client SNIs match a configured domain with trailing root dot.
	for _, host := range []string{"instance.example", "device123.instance.example"} {
		cert, err := httpTLS.GetCertificate(&tls.ClientHelloInfo{ServerName: host})
		if err != nil || cert != autocertMarker {
			t.Fatalf("host %q: got (%v, %v), want autocert marker", host, cert, err)
		}
	}

	// Trailing dot on the wire SNI remains rejected.
	if cert, err := httpTLS.GetCertificate(&tls.ClientHelloInfo{ServerName: "instance.example."}); err == nil || cert != nil {
		t.Fatalf("wire SNI with trailing dot: got (%v, %v), want error", cert, err)
	}

	// Mixed ALPN offers (h2 + acme-tls/1) for third-party hosts use the private CA.
	leaf, err := httpTLS.GetCertificate(&tls.ClientHelloInfo{
		ServerName:      "www.instagram.com",
		SupportedProtos: []string{"h2", acme.ALPNProto},
	})
	if err != nil || leaf == autocertMarker || leaf.Leaf == nil {
		t.Fatalf("mixed ALPN offer for third-party host: got (%v, %v), want CA-signed leaf", leaf, err)
	}

	// Nil Root CA falls back cleanly to autocert-only without panicking.
	httpNoCA, _ := splitTLSConfigs("instance.example", baseTLS, nil)
	if cert, err := httpNoCA.GetCertificate(&tls.ClientHelloInfo{ServerName: "instance.example"}); err != nil || cert != autocertMarker {
		t.Fatalf("nil CA own domain: got (%v, %v), want autocert marker", cert, err)
	}
	if cert, err := httpNoCA.GetCertificate(&tls.ClientHelloInfo{ServerName: "www.instagram.com"}); err == nil || cert != nil {
		t.Fatalf("nil CA third-party host: got (%v, %v), want rejection", cert, err)
	}
}
