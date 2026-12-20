package services

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/asn1"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRootCAPersistenceAndReload(t *testing.T) {
	caDir := filepath.Join(t.TempDir(), "ca")

	svc1, err := NewRootCAService(caDir)
	if err != nil {
		t.Fatalf("NewRootCAService initial startup failed: %v", err)
	}

	dirInfo, err := os.Stat(caDir)
	if err != nil {
		t.Fatalf("stat ca dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("ca dir mode = %o, want 0700", got)
	}

	keyPath := filepath.Join(caDir, rootCAKeyFile)
	keyInfo, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat root CA key: %v", err)
	}
	if got := keyInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("root CA key mode = %o, want 0600", got)
	}

	cert1 := svc1.RootCertificate()
	if cert1 == nil {
		t.Fatal("RootCertificate returned nil")
	}
	if !cert1.IsCA || !cert1.BasicConstraintsValid {
		t.Fatalf("root CA constraints invalid: IsCA=%v BasicConstraintsValid=%v", cert1.IsCA, cert1.BasicConstraintsValid)
	}
	if cert1.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Fatalf("root CA missing KeyUsageCertSign: %v", cert1.KeyUsage)
	}
	if !cert1.MaxPathLenZero || cert1.MaxPathLen != 0 {
		t.Fatalf("root CA MaxPathLen = %d (zero=%v), want 0 (zero=true)", cert1.MaxPathLen, cert1.MaxPathLenZero)
	}
	pub, ok := cert1.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		t.Fatalf("root CA public key = %T, want ECDSA P-256", cert1.PublicKey)
	}

	// Second startup must reuse persisted CA.
	svc2, err := NewRootCAService(caDir)
	if err != nil {
		t.Fatalf("NewRootCAService reload failed: %v", err)
	}
	cert2 := svc2.RootCertificate()
	if !bytes.Equal(cert1.Raw, cert2.Raw) {
		t.Fatal("reloaded root CA certificate differs from initial certificate")
	}
}

func TestRootCAIncompleteStateFails(t *testing.T) {
	caDir := filepath.Join(t.TempDir(), "ca")
	if _, err := NewRootCAService(caDir); err != nil {
		t.Fatalf("initial setup failed: %v", err)
	}

	if err := os.Remove(filepath.Join(caDir, rootCAKeyFile)); err != nil {
		t.Fatalf("remove key file: %v", err)
	}
	if _, err := NewRootCAService(caDir); err == nil {
		t.Fatal("expected error when key file is missing while cert exists")
	}
}

func TestLeafCertificatePropertiesAndVerification(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc, err := newRootCAService(filepath.Join(t.TempDir(), "ca"), 16, func() time.Time { return now })
	if err != nil {
		t.Fatalf("newRootCAService failed: %v", err)
	}

	tlsCert, err := svc.CertificateForHost("WWW.Example.COM")
	if err != nil {
		t.Fatalf("CertificateForHost failed: %v", err)
	}
	if tlsCert == nil || tlsCert.Leaf == nil {
		t.Fatal("expected non-nil tls.Certificate with parsed Leaf")
	}

	leaf := tlsCert.Leaf
	if leaf.IsCA {
		t.Fatal("leaf certificate must not be a CA")
	}
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "www.example.com" {
		t.Fatalf("leaf DNSNames = %v, want [www.example.com]", leaf.DNSNames)
	}
	if len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatalf("leaf ExtKeyUsage = %v, want [ServerAuth]", leaf.ExtKeyUsage)
	}

	lifetime := leaf.NotAfter.Sub(leaf.NotBefore)
	if lifetime > 398*24*time.Hour {
		t.Fatalf("leaf validity %v exceeds Apple 398-day maximum", lifetime)
	}
	if !leaf.NotAfter.Equal(now.Add(leafCertValidity)) {
		t.Fatalf("leaf NotAfter = %v, want %v", leaf.NotAfter, now.Add(leafCertValidity))
	}

	roots := x509.NewCertPool()
	roots.AddCert(svc.RootCertificate())
	if _, err := leaf.Verify(x509.VerifyOptions{
		DNSName:     "www.example.com",
		Roots:       roots,
		CurrentTime: now,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		t.Fatalf("leaf certificate verification failed: %v", err)
	}

	// Second host should reuse the shared in-memory leaf key.
	otherCert, err := svc.CertificateForHost("other.example.org")
	if err != nil {
		t.Fatalf("CertificateForHost(other) failed: %v", err)
	}
	if tlsCert.PrivateKey != otherCert.PrivateKey {
		t.Fatal("expected leaf certificates to share the in-memory private key")
	}
}

func TestLeafCacheReuseEvictionAndNearExpiry(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc, err := newRootCAService(filepath.Join(t.TempDir(), "ca"), 2, func() time.Time { return now })
	if err != nil {
		t.Fatalf("newRootCAService failed: %v", err)
	}

	certA1, err := svc.CertificateForHost("a.example.com")
	if err != nil {
		t.Fatalf("sign a: %v", err)
	}
	certA2, err := svc.CertificateForHost("A.EXAMPLE.COM")
	if err != nil {
		t.Fatalf("sign a again: %v", err)
	}
	if certA1 != certA2 {
		t.Fatal("expected cache hit to return the exact cached certificate")
	}

	certB1, err := svc.CertificateForHost("b.example.com")
	if err != nil {
		t.Fatalf("sign b: %v", err)
	}

	// Promote a.example.com so b.example.com becomes least recently used.
	if _, err := svc.CertificateForHost("a.example.com"); err != nil {
		t.Fatalf("touch a: %v", err)
	}

	// Inserting c.example.com should evict b.example.com, keeping a.example.com.
	if _, err := svc.CertificateForHost("c.example.com"); err != nil {
		t.Fatalf("sign c: %v", err)
	}

	certA3, err := svc.CertificateForHost("a.example.com")
	if err != nil {
		t.Fatalf("fetch a after eviction: %v", err)
	}
	if certA3 != certA1 {
		t.Fatal("expected a.example.com to remain cached after LRU promotion")
	}

	certB2, err := svc.CertificateForHost("b.example.com")
	if err != nil {
		t.Fatalf("re-sign b after eviction: %v", err)
	}
	if certB2.Leaf.SerialNumber.Cmp(certB1.Leaf.SerialNumber) == 0 {
		t.Fatal("expected evicted b.example.com to be re-signed with a new serial")
	}

	// Advance clock into the renewal window (within leafCertRenewBefore of expiry).
	now = now.Add(leafCertValidity - leafCertRenewBefore + time.Minute)
	certB3, err := svc.CertificateForHost("b.example.com")
	if err != nil {
		t.Fatalf("re-sign b near expiry: %v", err)
	}
	if certB3.Leaf.SerialNumber.Cmp(certB2.Leaf.SerialNumber) == 0 {
		t.Fatal("expected certificate near expiry to be re-signed")
	}
	if !certB3.Leaf.NotAfter.Equal(now.Add(leafCertValidity)) {
		t.Fatalf("renewed NotAfter = %v, want %v", certB3.Leaf.NotAfter, now.Add(leafCertValidity))
	}
}

func TestValidateSNI(t *testing.T) {
	svc, err := NewRootCAService(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatalf("NewRootCAService failed: %v", err)
	}

	valid := []string{
		"example.com",
		"www.instagram.com",
		"a-b.c1.example.co.uk",
		"xn--bcher-kva.example",
		"UPPER.Example.ORG",
	}
	for _, host := range valid {
		t.Run("valid/"+host, func(t *testing.T) {
			cert, err := svc.CertificateForHost(host)
			if err != nil {
				t.Fatalf("expected %q to succeed, got error: %v", host, err)
			}
			if cert.Leaf.DNSNames[0] != strings.ToLower(host) {
				t.Fatalf("SAN = %q, want %q", cert.Leaf.DNSNames[0], strings.ToLower(host))
			}
		})
	}

	invalid := []string{
		"",
		"localhost",
		"127.0.0.1",
		"192.168.1.1",
		"::1",
		"[::1]",
		"2001:db8::1",
		".example.com",
		"example.com.",
		"a..example.com",
		"-bad.example.com",
		"bad-.example.com",
		"*.example.com",
		"bad_host.example.com",
		"bad host.example.com",
		"bad/path.example.com",
		"999.999.999.999",
		strings.Repeat("a", 64) + ".com",
		strings.Repeat("a.", 128) + "com",
	}
	for _, host := range invalid {
		t.Run("invalid/"+host, func(t *testing.T) {
			if cert, err := svc.CertificateForHost(host); err == nil || cert != nil {
				t.Fatalf("expected %q to be rejected, got cert=%v err=%v", host, cert, err)
			}
		})
	}
}

func TestCertificateForHostConcurrent(t *testing.T) {
	svc, err := newRootCAService(filepath.Join(t.TempDir(), "ca"), 8, time.Now)
	if err != nil {
		t.Fatalf("newRootCAService failed: %v", err)
	}

	hosts := []string{
		"one.example.com",
		"two.example.com",
		"three.example.com",
		"four.example.com",
		"five.example.com",
		"six.example.com",
	}

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			host := hosts[idx%len(hosts)]
			cert, err := svc.CertificateForHost(host)
			if err != nil {
				t.Errorf("CertificateForHost(%q): %v", host, err)
				return
			}
			if cert.Leaf.DNSNames[0] != host {
				t.Errorf("SAN = %q, want %q", cert.Leaf.DNSNames[0], host)
			}
		}(i)
	}
	wg.Wait()
}

func TestLeafLongHostnameOmitsCommonName(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc, err := newRootCAService(filepath.Join(t.TempDir(), "ca"), 8, func() time.Time { return now })
	if err != nil {
		t.Fatalf("newRootCAService failed: %v", err)
	}

	host := strings.Repeat("a", 63) + ".example.com"
	tlsCert, err := svc.CertificateForHost(host)
	if err != nil {
		t.Fatalf("CertificateForHost(%q) failed: %v", host, err)
	}
	leaf := tlsCert.Leaf
	if leaf.Subject.CommonName != "" {
		t.Fatalf("CommonName = %q, want empty for >64-char hostname", leaf.Subject.CommonName)
	}
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != host {
		t.Fatalf("DNSNames = %v, want [%s]", leaf.DNSNames, host)
	}

	sanOID := asn1.ObjectIdentifier{2, 5, 29, 17}
	sanCritical := false
	for _, ext := range leaf.Extensions {
		if ext.Id.Equal(sanOID) {
			sanCritical = ext.Critical
		}
	}
	if !sanCritical {
		t.Fatal("expected SAN extension to be critical when Subject is empty")
	}

	roots := x509.NewCertPool()
	roots.AddCert(svc.RootCertificate())
	if _, err := leaf.Verify(x509.VerifyOptions{
		DNSName:     host,
		Roots:       roots,
		CurrentTime: now,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		t.Fatalf("long-hostname leaf failed verification: %v", err)
	}
}

func TestExpiredRootCARejected(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc, err := newRootCAService(filepath.Join(t.TempDir(), "ca"), 8, func() time.Time { return now })
	if err != nil {
		t.Fatalf("newRootCAService failed: %v", err)
	}
	if _, err := svc.CertificateForHost("cached.example.com"); err != nil {
		t.Fatalf("initial sign failed: %v", err)
	}

	now = now.Add(rootCAValidity + time.Hour)
	if cert, err := svc.CertificateForHost("cached.example.com"); err == nil || cert != nil {
		t.Fatalf("expected error for expired root CA, got cert=%v err=%v", cert, err)
	}
}

func TestLeafCacheMissBeforeNotBefore(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc, err := newRootCAService(filepath.Join(t.TempDir(), "ca"), 8, func() time.Time { return now })
	if err != nil {
		t.Fatalf("newRootCAService failed: %v", err)
	}

	// Simulate signing while the server clock is running 15 minutes fast, then
	// stepping the clock back to the true time (still well within Root CA validity).
	now = now.Add(time.Hour)
	cert1, err := svc.CertificateForHost("clock.example.com")
	if err != nil {
		t.Fatalf("initial sign failed: %v", err)
	}

	now = now.Add(-15 * time.Minute)
	cert2, err := svc.CertificateForHost("clock.example.com")
	if err != nil {
		t.Fatalf("re-sign after clock step failed: %v", err)
	}
	if cert2.Leaf.SerialNumber.Cmp(cert1.Leaf.SerialNumber) == 0 {
		t.Fatal("expected cache miss when now is before leaf NotBefore")
	}
	if now.Before(cert2.Leaf.NotBefore) {
		t.Fatalf("re-signed leaf NotBefore %v is still after now %v", cert2.Leaf.NotBefore, now)
	}
}

func TestPersistRootCANoPartialFilesOnFailure(t *testing.T) {
	caDir := filepath.Join(t.TempDir(), "ca")
	if err := os.MkdirAll(caDir, 0o700); err != nil {
		t.Fatalf("mkdir caDir: %v", err)
	}
	// Block publishing certPath with a non-empty directory so the second rename fails.
	certPath := filepath.Join(caDir, rootCACertFile)
	keyPath := filepath.Join(caDir, rootCAKeyFile)
	if err := os.MkdirAll(filepath.Join(certPath, "blocker"), 0o700); err != nil {
		t.Fatalf("create blocker dir: %v", err)
	}

	cert, key, err := generateRootCA(time.Now())
	if err != nil {
		t.Fatalf("generateRootCA: %v", err)
	}
	if err := persistRootCA(caDir, certPath, keyPath, cert, key); err == nil {
		t.Fatal("expected persistRootCA to fail when certPath is a non-empty directory")
	}

	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("keyPath should be cleaned up on failed publish, stat err=%v", err)
	}
	entries, err := os.ReadDir(caDir)
	if err != nil {
		t.Fatalf("readdir caDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("stray temp file left behind: %s", e.Name())
		}
	}
}
