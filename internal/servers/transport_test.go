package servers

import (
	"bytes"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/blkhole-sh/blkhole/internal/controllers"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/routes"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/go-chi/chi/v5"
	"github.com/miekg/dns"
)

type testBlocker struct{ services.ContentBlocker }

func (testBlocker) IsBlocked(domain, _ string) (bool, error) { return domain == "blocked.test", nil }

func startTestDNS(t *testing.T, server *dns.Server) {
	t.Helper()
	ready := make(chan struct{})
	server.NotifyStartedFunc = func() { close(ready) }
	go func() {
		if err := server.ActivateAndServe(); err != nil {
			t.Error(err)
		}
	}()
	<-ready
	t.Cleanup(func() { server.Shutdown() })
}

func TestTransportDeviceIdentity(t *testing.T) {
	upstream, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	startTestDNS(t, &dns.Server{PacketConn: upstream, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, msg *dns.Msg) {
		w.WriteMsg(new(dns.Msg).SetReply(msg))
	})})
	devices := cache.NewDeviceCache()
	devices.Load([]*model.Device{{ID: 1, Hash: "registered"}}, nil)
	r := services.NewResolver(testBlocker{}, cache.NewStatsCache(devices), devices, upstream.LocalAddr().String(), nil, services.BlockIPs{})

	doh := chi.NewRouter()
	routes.InitDoH(doh, controllers.NewDoHController(r), "example.com")
	dot := newDoTServer(r, "example.com", selfSignedTLSConfig(t))
	dot.Listener, err = tls.Listen("tcp", "127.0.0.1:0", dot.TLSConfig)
	if err != nil {
		t.Fatal(err)
	}
	startTestDNS(t, dot)
	doqAddr := startTestDoQ(t, r)

	for _, transport := range []string{"DoH", "DoT", "DoQ"} {
		for _, tc := range []struct {
			host, question string
			rcode          int
		}{
			{"example.com", "allowed.test.", dns.RcodeRefused},
			{"unknown.example.com", "allowed.test.", dns.RcodeRefused},
			{"registered.example.com", "allowed.test.", dns.RcodeSuccess},
			{"registered.example.com", "blocked.test.", dns.RcodeNameError},
		} {
			t.Run(transport+"/"+tc.host+"/"+tc.question, func(t *testing.T) {
				q := new(dns.Msg).SetQuestion(tc.question, dns.TypeA)
				var resp *dns.Msg
				var err error
				switch transport {
				case "DoH":
					body, err := q.Pack()
					if err != nil {
						t.Fatal(err)
					}
					req := httptest.NewRequest(http.MethodPost, "https://"+tc.host+"/dns-query", bytes.NewReader(body))
					w := httptest.NewRecorder()
					doh.ServeHTTP(w, req)
					if w.Code != http.StatusOK {
						t.Fatalf("HTTP status %d", w.Code)
					}
					resp = new(dns.Msg)
					if err := resp.Unpack(w.Body.Bytes()); err != nil {
						t.Fatal(err)
					}
				case "DoT":
					client := dns.Client{Net: "tcp-tls", TLSConfig: &tls.Config{ServerName: tc.host, InsecureSkipVerify: true}}
					resp, _, err = client.Exchange(q, dot.Listener.Addr().String())
				case "DoQ":
					q.Id = 0
					resp, err = exchange(dialTestDoQ(t, doqAddr, tc.host), q)
				}
				if err != nil {
					t.Fatal(err)
				}
				if resp.Id != q.Id || resp.Rcode != tc.rcode {
					t.Fatalf("reply: %+v, want ID=%d rcode=%s", resp.MsgHdr, q.Id, dns.RcodeToString[tc.rcode])
				}
			})
		}
	}
}

func TestHTTPServerTimeouts(t *testing.T) {
	s := NewHTTPServer(":0", nil)
	if s.ReadHeaderTimeout <= 0 || s.ReadTimeout <= 0 || s.WriteTimeout <= 0 || s.IdleTimeout <= 0 {
		t.Fatal("HTTP listeners must bound headers, reads, writes, and idle connections")
	}
}
