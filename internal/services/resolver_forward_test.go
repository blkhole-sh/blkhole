package services

import (
	"bytes"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/miekg/dns"
)

func startUpstream(t *testing.T, server *dns.Server) {
	t.Helper()
	ready := make(chan struct{})
	server.NotifyStartedFunc = func() { close(ready) }
	go func() {
		if err := server.ActivateAndServe(); err != nil {
			t.Errorf("upstream: %v", err)
		}
	}()
	<-ready
	t.Cleanup(func() { server.Shutdown() })
}

func udpUpstream(t *testing.T, addr string, handler dns.HandlerFunc) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	startUpstream(t, &dns.Server{PacketConn: pc, Handler: handler})
	return pc.LocalAddr().String()
}

func TestResolver_UpstreamReply(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rcode int
		id    uint16
		edns  bool
	}{
		{"nxdomain", dns.RcodeNameError, 0, false},
		{"servfail", dns.RcodeServerFailure, 123, true},
		{"large", dns.RcodeSuccess, 23, false},
		{"extended-edns", dns.RcodeBadVers, 41, true},
		{"extended-no-edns", dns.RcodeBadVers, 42, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := newTestDNSMsg("test.example")
			msg.Id = tc.id
			if tc.edns {
				msg.SetEdns0(1400, true)
			}
			original, err := msg.Pack()
			if err != nil {
				t.Fatal(err)
			}
			upstream := udpUpstream(t, "127.0.0.1:0", func(w dns.ResponseWriter, q *dns.Msg) {
				if q.Id == tc.id {
					t.Errorf("upstream reused caller ID %d", q.Id)
				}
				opt := q.IsEdns0()
				wantUDPSize := uint16(1232)
				if tc.edns {
					wantUDPSize = 1400
				}
				if opt == nil || opt.UDPSize() != wantUDPSize || opt.Do() != tc.edns {
					t.Errorf("unexpected upstream EDNS: %v", opt)
				}
				res := new(dns.Msg).SetRcode(q, tc.rcode)
				res.RecursionAvailable = true
				switch tc.rcode {
				case dns.RcodeNameError:
					soa, _ := dns.NewRR("example. 300 IN SOA ns.example. hostmaster.example. 1 2 3 4 5")
					glue, _ := dns.NewRR("ns.example. 300 IN A 192.0.2.1")
					res.Ns, res.Extra = []dns.RR{soa}, []dns.RR{glue}
				case dns.RcodeSuccess:
					chunk := strings.Repeat("x", 240)
					res.Answer = []dns.RR{&dns.TXT{Hdr: dns.RR_Header{Name: "test.example.", Rrtype: dns.TypeTXT, Class: dns.ClassINET}, Txt: []string{chunk, chunk, chunk}}}
				}
				res.SetEdns0(1232, tc.edns)
				if err := w.WriteMsg(res); err != nil {
					t.Error(err)
				}
			})
			r := NewResolver(&mockContentBlocker{}, &mockStatsCache{}, newTestDeviceCache("dev"), upstream, nil, BlockIPs{})
			res, err := r.Resolve(msg, "dev")
			if err != nil {
				t.Fatal(err)
			}
			wantRcode := tc.rcode
			if tc.rcode == dns.RcodeBadVers && !tc.edns {
				wantRcode = dns.RcodeServerFailure
			}
			wire, err := res.Pack()
			if err != nil {
				t.Fatal(err)
			}
			res = new(dns.Msg)
			if err := res.Unpack(wire); err != nil {
				t.Fatal(err)
			}
			opt := res.IsEdns0()
			if (opt != nil) != tc.edns || (opt != nil && (!opt.Do() || opt.UDPSize() != 1232)) {
				t.Fatalf("unexpected response OPT for client EDNS=%v: %v", tc.edns, opt)
			}
			if res.Rcode != wantRcode || res.Id != tc.id || !res.RecursionAvailable {
				t.Fatalf("bad reply header: %+v", res.MsgHdr)
			}
			if tc.rcode == dns.RcodeNameError && (len(res.Ns) != 1 || res.Ns[0].Header().Rrtype != dns.TypeSOA || len(res.Extra) != 1 || res.Extra[0].Header().Rrtype != dns.TypeA) {
				t.Fatalf("missing SOA/glue: %v", res)
			}
			if tc.rcode == dns.RcodeSuccess && (len(res.Answer) != 1 || res.Len() <= 512 || res.Truncated) {
				t.Fatalf("incomplete large response: %v", res)
			}
			after, err := msg.Pack()
			if err != nil || !bytes.Equal(original, after) {
				t.Fatal("resolver modified caller message")
			}
		})
	}
}

func TestResolver_TCPFallback(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	startUpstream(t, &dns.Server{Listener: listener, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		res := new(dns.Msg).SetReply(q)
		rr, _ := dns.NewRR("test.example. 300 IN A 192.0.2.1")
		res.Answer = []dns.RR{rr}
		w.WriteMsg(res)
	})})
	upstream := udpUpstream(t, listener.Addr().String(), func(w dns.ResponseWriter, q *dns.Msg) {
		res := new(dns.Msg).SetReply(q)
		res.Truncated = true
		w.WriteMsg(res)
	})
	r := NewResolver(&mockContentBlocker{}, &mockStatsCache{}, newTestDeviceCache("dev"), upstream, nil, BlockIPs{})
	msg := newTestDNSMsg("test.example")
	res, err := r.Resolve(msg, "dev")
	if err != nil || res.Id != msg.Id || res.Truncated || len(res.Answer) != 1 {
		t.Fatalf("TCP fallback: %v, %v", res, err)
	}
}

func TestResolver_LogAttribution(t *testing.T) {
	for _, tc := range []struct {
		questions []string
		domain    string
		blocked   bool
	}{
		{[]string{"ALLOWED.example", "Blocked.EXAMPLE"}, "blocked.example", true},
		{[]string{"invalid", "AlLowed.example", "other.example"}, "allowed.example", false},
		{[]string{"invalid"}, "", false},
	} {
		t.Run(strings.Join(tc.questions, "/"), func(t *testing.T) {
			buf := NewQueryLogBuffer(nil)
			blocker := &mockContentBlocker{isBlockedFunc: func(domain, hash string) (bool, error) {
				if domain == "invalid" {
					return false, errors.New("invalid domain")
				}
				return strings.EqualFold(domain, "blocked.example"), nil
			}}
			r := NewResolver(blocker, &mockStatsCache{}, newTestDeviceCache("dev"), "missing-port", buf, BlockIPs{})
			msg := new(dns.Msg)
			for _, name := range tc.questions {
				msg.Question = append(msg.Question, dns.Question{Name: dns.Fqdn(name), Qtype: dns.TypeA, Qclass: dns.ClassINET})
			}
			r.Resolve(msg, "dev")
			if tc.domain == "" {
				if len(buf.ch) != 0 {
					t.Fatal("logged a question rejected by the blocker")
				}
				return
			}
			if len(buf.ch) != 1 {
				t.Fatalf("logged %d entries, want 1", len(buf.ch))
			}
			if e := <-buf.ch; e.DeviceHash != "dev" || e.Domain != tc.domain || e.Blocked != tc.blocked {
				t.Fatalf("wrong log entry: %+v", e)
			}
		})
	}
}
