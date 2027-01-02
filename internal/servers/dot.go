package servers

import (
	"context"
	"crypto/tls"
	"log"
	"net"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/miekg/dns"
)

const (
	dotReadTimeout  = 10 * time.Second
	dotWriteTimeout = 10 * time.Second
)

// writeTimeoutConn enforces a write deadline before every Write because
// miekg/dns v1.1.74 declares Server.WriteTimeout without applying it.
type writeTimeoutConn struct {
	net.Conn
	timeout time.Duration
}

func (c *writeTimeoutConn) Write(p []byte) (int, error) {
	if c.timeout > 0 {
		_ = c.Conn.SetWriteDeadline(time.Now().Add(c.timeout))
	}
	return c.Conn.Write(p)
}

type writeTimeoutListener struct {
	net.Listener
	timeout time.Duration
}

func (l *writeTimeoutListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &writeTimeoutConn{Conn: conn, timeout: l.timeout}, nil
}

func listenDoT(addr string, tlsConfig *tls.Config, writeTimeout time.Duration) (net.Listener, error) {
	raw, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return tls.NewListener(&writeTimeoutListener{Listener: raw, timeout: writeTimeout}, tlsConfig), nil
}

// deviceHashFromSNI extracts the device hash from the TLS server name.
// A connection to <hash>.<domain> identifies the device; the bare domain
// carries no device.
func deviceHashFromSNI(w dns.ResponseWriter, domain string) string {
	cs, ok := w.(dns.ConnectionStater)
	if !ok {
		return ""
	}
	state := cs.ConnectionState()
	if state == nil {
		return ""
	}
	return deviceHashFromServerName(state.ServerName, domain)
}

// deviceHashFromServerName extracts the device hash from a TLS server name
// of the form <hash>.<domain>; the bare domain carries no device.
func deviceHashFromServerName(serverName, domain string) string {
	host := strings.TrimSuffix(strings.ToLower(serverName), ".")
	domain = strings.TrimSuffix(strings.ToLower(domain), ".")
	if host != domain && strings.HasSuffix(host, "."+domain) {
		return strings.TrimSuffix(host, "."+domain)
	}
	return ""
}

func newDoTServer(resolver services.Resolver, domain string, tlsConfig *tls.Config) *dns.Server {
	return &dns.Server{
		Addr:        ":853",
		Net:         "tcp-tls",
		TLSConfig:   tlsConfig,
		ReadTimeout: dotReadTimeout,
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, msg *dns.Msg) {
			// Get device hash from the connection's TLS SNI
			deviceHash := deviceHashFromSNI(w, domain)

			// Resolve DNS query
			resp, err := resolver.Resolve(msg, deviceHash)
			if err != nil {
				log.Printf("error resolving dns query: %v", err)
			}

			// If no response is available, reply with SERVFAIL
			if resp == nil {
				resp = new(dns.Msg)
				resp.SetRcode(msg, dns.RcodeServerFailure)
			}

			w.WriteMsg(resp)
		}),
	}
}

func StartDoT(ctx context.Context, resolver services.Resolver, domain string, tlsConfig *tls.Config) error {
	ln, err := listenDoT(":853", tlsConfig, dotWriteTimeout)
	if err != nil {
		return err
	}
	server := newDoTServer(resolver, domain, tlsConfig)
	server.Listener = ln
	go func() {
		<-ctx.Done()
		log.Println("Shutting down dot server...")
		server.Shutdown()
	}()

	log.Println("starting dot server on :853")
	return server.ActivateAndServe()
}
