package services

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	rootCACertFile       = "rootCA.pem"
	rootCAKeyFile        = "rootCA-key.pem"
	rootCAValidity       = 10 * 365 * 24 * time.Hour
	leafCertValidity     = 30 * 24 * time.Hour // Well below Apple's 398-day TLS limit.
	leafCertRenewBefore  = 24 * time.Hour
	certClockSkewGrace   = 5 * time.Minute // Absorbs minor client clock skew on fresh certs.
	defaultLeafCacheSize = 4096
)

// RootCAService manages the private Root CA and mints short-lived leaf TLS
// certificates for intercepted third-party hostnames.
type RootCAService interface {
	CertificateForHost(serverName string) (*tls.Certificate, error)
	RootCertificate() *x509.Certificate
}

// rootCAService implements RootCAService using a persisted ECDSA P-256 Root CA
// and a shared in-memory leaf key to avoid per-handshake key generation.
type rootCAService struct {
	rootCert *x509.Certificate
	rootKey  *ecdsa.PrivateKey
	leafKey  *ecdsa.PrivateKey
	leafSKI  []byte
	now      func() time.Time
	cache    *leafCertCache
}

// NewRootCAService loads an existing Root CA from caDir or creates and persists
// a new one on first startup.
func NewRootCAService(caDir string) (RootCAService, error) {
	return newRootCAService(caDir, defaultLeafCacheSize, time.Now)
}

func newRootCAService(caDir string, cacheSize int, now func() time.Time) (*rootCAService, error) {
	if caDir == "" {
		return nil, errors.New("ca directory must not be empty")
	}
	if cacheSize <= 0 {
		cacheSize = defaultLeafCacheSize
	}
	if now == nil {
		now = time.Now
	}

	rootCert, rootKey, err := loadOrCreateRootCA(caDir, now())
	if err != nil {
		return nil, err
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate leaf private key: %w", err)
	}
	leafSKI, err := subjectKeyID(leafKey.Public())
	if err != nil {
		return nil, fmt.Errorf("compute leaf subject key id: %w", err)
	}

	return &rootCAService{
		rootCert: rootCert,
		rootKey:  rootKey,
		leafKey:  leafKey,
		leafSKI:  leafSKI,
		now:      now,
		cache:    newLeafCertCache(cacheSize, leafCertRenewBefore),
	}, nil
}

// RootCertificate returns the active private Root CA X.509 certificate.
func (s *rootCAService) RootCertificate() *x509.Certificate {
	return s.rootCert
}

// CertificateForHost returns a cached or freshly signed leaf certificate for a
// valid third-party DNS hostname.
func (s *rootCAService) CertificateForHost(serverName string) (*tls.Certificate, error) {
	host, err := validateSNI(serverName)
	if err != nil {
		return nil, err
	}

	now := s.now()
	return s.cache.getOrCreate(host, now, func() (*tls.Certificate, time.Time, error) {
		return s.signLeaf(host, now)
	})
}

// signLeaf mints a short-lived server leaf certificate for host signed by the Root CA.
func (s *rootCAService) signLeaf(host string, now time.Time) (*tls.Certificate, time.Time, error) {
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("generate leaf serial: %w", err)
	}

	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: host},
		DNSNames:              []string{host},
		NotBefore:             now.Add(-certClockSkewGrace),
		NotAfter:              now.Add(leafCertValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		SubjectKeyId:          s.leafSKI,
		AuthorityKeyId:        s.rootCert.SubjectKeyId,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, s.rootCert, s.leafKey.Public(), s.rootKey)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("sign leaf certificate for %q: %w", host, err)
	}

	// Pre-populate tls.Certificate.Leaf so crypto/tls does not reparse DER per handshake.
	leafCert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("parse leaf certificate for %q: %w", host, err)
	}

	tlsCert := &tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  s.leafKey,
		Leaf:        leafCert,
	}
	return tlsCert, leafCert.NotAfter, nil
}

// validateSNI normalizes a TLS ServerName and rejects empty, IP-literal, or malformed hostnames.
func validateSNI(serverName string) (string, error) {
	host := strings.ToLower(serverName)
	if !validDNSName(host, false) {
		return "", fmt.Errorf("invalid SNI %q", serverName)
	}
	return host, nil
}

// loadOrCreateRootCA loads an existing CA pair, fails on partial state so an
// existing CA is never silently overwritten, or generates a new CA on first run.
func loadOrCreateRootCA(caDir string, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certPath := filepath.Join(caDir, rootCACertFile)
	keyPath := filepath.Join(caDir, rootCAKeyFile)

	certExists, err := fileExists(certPath)
	if err != nil {
		return nil, nil, err
	}
	keyExists, err := fileExists(keyPath)
	if err != nil {
		return nil, nil, err
	}

	switch {
	case certExists && keyExists:
		return loadRootCA(certPath, keyPath)
	case certExists || keyExists:
		return nil, nil, fmt.Errorf("incomplete root CA state in %s: both %s and %s must exist", caDir, rootCACertFile, rootCAKeyFile)
	default:
		return createAndPersistRootCA(caDir, certPath, keyPath, now)
	}
}

// loadRootCA reads and verifies the persisted Root CA certificate and ECDSA private key.
func loadRootCA(certPath, keyPath string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certDER, err := readPEMBlock(certPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read root CA cert: %w", err)
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, nil, fmt.Errorf("parse root CA cert: %w", err)
	}
	if !cert.IsCA {
		return nil, nil, fmt.Errorf("certificate in %s is not a CA", certPath)
	}

	keyDER, err := readPEMBlock(keyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read root CA key: %w", err)
	}
	key, err := x509.ParseECPrivateKey(keyDER)
	if err != nil {
		return nil, nil, fmt.Errorf("parse root CA key: %w", err)
	}

	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(key.Public()) {
		return nil, nil, errors.New("root CA certificate and private key do not match")
	}
	return cert, key, nil
}

func createAndPersistRootCA(caDir, certPath, keyPath string, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cert, key, err := generateRootCA(now)
	if err != nil {
		return nil, nil, err
	}
	if err := persistRootCA(caDir, certPath, keyPath, cert, key); err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}

// generateRootCA creates a self-signed ECDSA P-256 Root CA certificate that
// cannot issue intermediate CAs (MaxPathLenZero).
func generateRootCA(now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate root CA key: %w", err)
	}
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, nil, fmt.Errorf("generate root CA serial: %w", err)
	}
	ski, err := subjectKeyID(key.Public())
	if err != nil {
		return nil, nil, fmt.Errorf("compute root CA subject key id: %w", err)
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "blkhole Root CA",
			Organization: []string{"blkhole"},
		},
		NotBefore:             now.Add(-certClockSkewGrace),
		NotAfter:              now.Add(rootCAValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
		SubjectKeyId:          ski,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, nil, fmt.Errorf("create root CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, fmt.Errorf("parse generated root CA certificate: %w", err)
	}
	return cert, key, nil
}

// persistRootCA writes the private key (0600) and certificate (0644) into a 0700 directory.
func persistRootCA(caDir, certPath, keyPath string, cert *x509.Certificate, key *ecdsa.PrivateKey) error {
	if err := os.MkdirAll(caDir, 0o700); err != nil {
		return fmt.Errorf("create ca directory %s: %w", caDir, err)
	}

	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return fmt.Errorf("marshal root CA key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})

	if err := writeFileWithMode(keyPath, keyPEM, 0o600); err != nil {
		return fmt.Errorf("write root CA key: %w", err)
	}
	if err := writeFileWithMode(certPath, certPEM, 0o644); err != nil {
		// Remove the key if writing the cert fails so startup does not leave partial state.
		_ = os.Remove(keyPath)
		return fmt.Errorf("write root CA cert: %w", err)
	}
	return nil
}

func readPEMBlock(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("no PEM block found in %s", path)
	}
	return block.Bytes, nil
}

// writeFileWithMode writes data and explicitly enforces mode regardless of process umask.
func writeFileWithMode(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func fileExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// randomSerialNumber returns a positive 128-bit random X.509 serial number.
func randomSerialNumber() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	for {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return nil, err
		}
		if n.Sign() > 0 {
			return n, nil
		}
	}
}

// subjectKeyID derives a 160-bit SubjectKeyId from the truncated SHA-256 hash
// of the SubjectPublicKeyInfo (RFC 7093 method 1).
func subjectKeyID(pub crypto.PublicKey) ([]byte, error) {
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(spki)
	return sum[:20], nil
}
