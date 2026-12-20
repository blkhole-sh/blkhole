package servers

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/services"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

// canonicalDomain lowercases a configured instance domain and strips any
// trailing root dot so it matches dotless client TLS SNIs (RFC 6066).
func canonicalDomain(domain string) string {
	return strings.TrimSuffix(strings.ToLower(domain), ".")
}

// instanceHostPolicy restricts autocert issuance to the instance root domain
// and single-level device subdomains (<device>.<domain>).
func instanceHostPolicy(domain string) autocert.HostPolicy {
	domain = canonicalDomain(domain)
	return func(_ context.Context, host string) error {
		host = strings.ToLower(host)
		if host == domain {
			return nil
		}
		suffix := "." + domain
		if strings.HasSuffix(host, suffix) {
			prefix := host[:len(host)-len(suffix)]
			if prefix != "" && !strings.Contains(prefix, ".") {
				return nil
			}
		}
		return fmt.Errorf("host %q not authorized for TLS certificate", host)
	}
}

// acmeHTTPHandler serves ACME HTTP-01 challenges directly, applies the foreign
// host 302/204 handling to plain-HTTP requests, and preserves autocert's
// default HTTP-to-HTTPS redirect for own hostnames.
func acmeHTTPHandler(m *autocert.Manager, domain string) http.Handler {
	return m.HTTPHandler(middleware.BlockedHostRedirect(domain)(m.HTTPHandler(nil)))
}

// isOwnDomainScope reports whether host belongs to the instance's own domain
// hierarchy so unauthorized subdomains are rejected by autocert instead of
// falling back to the private Root CA.
func isOwnDomainScope(host, domain string) bool {
	host = strings.ToLower(host)
	domain = canonicalDomain(domain)
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// isACMETLSALPN reports whether the TLS handshake is an ACME TLS-ALPN-01
// challenge, matching autocert's requirement that acme-tls/1 is the sole offer.
func isACMETLSALPN(hello *tls.ClientHelloInfo) bool {
	return len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto
}

// newHTTPGetCertificate dispatches instance hosts and ACME challenges to
// autocert and falls back to the private Root CA for third-party SNIs when
// available.
func newHTTPGetCertificate(
	domain string,
	autocertGetCert func(*tls.ClientHelloInfo) (*tls.Certificate, error),
	ca services.RootCAService,
) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	domain = canonicalDomain(domain)
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if ca == nil || isACMETLSALPN(hello) || isOwnDomainScope(hello.ServerName, domain) {
			return autocertGetCert(hello)
		}
		return ca.CertificateForHost(hello.ServerName)
	}
}

// wrapGetCertificateLogging logs TLS certificate lookups and errors per listener.
func wrapGetCertificateLogging(
	listener string,
	getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error),
) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		remote := "unknown"
		if hello.Conn != nil && hello.Conn.RemoteAddr() != nil {
			remote = hello.Conn.RemoteAddr().String()
		}
		log.Printf("TLS (%s): GetCertificate called for domain: %s (remote: %s)", listener, hello.ServerName, remote)
		cert, err := getCert(hello)
		if err != nil {
			log.Printf("TLS (%s): GetCertificate error for %s (remote: %s): %v", listener, hello.ServerName, remote, err)
			return nil, err
		}
		log.Printf("TLS (%s): GetCertificate success for %s (remote: %s)", listener, hello.ServerName, remote)
		return cert, nil
	}
}

// splitTLSConfigs derives separate TLS configs from autocert's base config:
// HTTPS (:443) falls back to the private Root CA for third-party hosts, while
// DoT/DoQ (:853) remain strictly autocert-only.
func splitTLSConfigs(domain string, base *tls.Config, ca services.RootCAService) (*tls.Config, *tls.Config) {
	domain = canonicalDomain(domain)
	autocertGetCert := base.GetCertificate

	dnsTLS := base.Clone()
	dnsTLS.GetCertificate = wrapGetCertificateLogging("dns", autocertGetCert)

	httpTLS := base.Clone()
	httpTLS.GetCertificate = wrapGetCertificateLogging("https", newHTTPGetCertificate(domain, autocertGetCert, ca))

	return httpTLS, dnsTLS
}

// InitRootCA initializes the private Root CA when production TLS is enabled
// (domain set and not localhost). It returns nil in local/plain-HTTP mode or
// when initialization fails so autocert HTTPS, DoT, and DoQ remain available.
func InitRootCA(domain, caDir string) services.RootCAService {
	domain = canonicalDomain(domain)
	if domain == "" || domain == "localhost" {
		return nil
	}

	log.Printf("TLS: using Root CA directory: %s", caDir)
	ca, err := services.NewRootCAService(caDir)
	if err != nil {
		log.Printf("TLS: Root CA initialization failed, third-party TLS signing disabled: %v", err)
		return nil
	}
	return ca
}

// InitTLS configures autocert TLS for production mode, starts the ACME HTTP-01
// server on :80, and returns separate TLS configs for HTTPS (:443) and DoT/DoQ (:853).
func InitTLS(domain, certDir string, ca services.RootCAService) (*tls.Config, *tls.Config) {
	domain = canonicalDomain(domain)
	// Only initialize TLS for production mode (when domain is set and not localhost)
	if domain == "" || domain == "localhost" {
		return nil, nil
	}

	log.Printf("TLS: using certificate cache directory: %s", certDir)
	log.Printf("TLS: allowing root domain and single-level subdomains for: %s", domain)

	m := &autocert.Manager{
		Cache:      autocert.DirCache(certDir),
		Prompt:     autocert.AcceptTOS,
		HostPolicy: instanceHostPolicy(domain),
	}

	// Start ACME HTTP Challenge server on :80 for Let's Encrypt certificate verification
	go func() {
		log.Println("starting acme http server on :80")
		if err := NewHTTPServer(":80", acmeHTTPHandler(m, domain)).ListenAndServe(); err != nil {
			log.Printf("acme http server error: %v", err)
		}
	}()

	return splitTLSConfigs(domain, m.TLSConfig(), ca)
}
