package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"path/filepath"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/services"
	"golang.org/x/crypto/acme"
)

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
	httpTLS, dnsTLS := initTLS("localhost")
	if httpTLS != nil || dnsTLS != nil {
		t.Fatalf("initTLS(localhost) = (%v, %v), want (nil, nil)", httpTLS, dnsTLS)
	}
	httpTLS, dnsTLS = initTLS("")
	if httpTLS != nil || dnsTLS != nil {
		t.Fatalf("initTLS(\"\") = (%v, %v), want (nil, nil)", httpTLS, dnsTLS)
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
