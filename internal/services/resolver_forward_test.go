package services

import (
	"bytes"
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/miekg/dns"
)

type staticSnapshotBlocker struct {
	snap *RuntimeSnapshot
}

func (b staticSnapshotBlocker) Init(context.Context) error   { return nil }
func (b staticSnapshotBlocker) Reload(context.Context) error { return nil }
func (b staticSnapshotBlocker) Snapshot() *RuntimeSnapshot   { return b.snap }
func (b staticSnapshotBlocker) IsBlocked(domain, hash string) (bool, error) {
	dec, _, ok := b.snap.Evaluate(domain, hash, time.Now())
	return ok && dec.Blocked, nil
}
func (b staticSnapshotBlocker) CheckDomain(user, domain, device string) ([]DomainCheckResult, error) {
	return b.snap.CheckDomain(user, domain, device, time.Now())
}

type loggedEvent struct {
	username   string
	accountGen uint64
	device     string
	domain     string
	blocked    bool
	list       string
	source     string
	rule       string
}

type recordingLogSink struct {
	mu     sync.Mutex
	events []loggedEvent
}

func (s *recordingLogSink) Enqueue(username string, accountGen uint64, device, domain string, blocked bool, list, source, rule string) {
	s.mu.Lock()
	s.events = append(s.events, loggedEvent{
		username:   username,
		accountGen: accountGen,
		device:     device,
		domain:     domain,
		blocked:    blocked,
		list:       list,
		source:     source,
		rule:       rule,
	})
	s.mu.Unlock()
}

func newTestDNSMsg(domain string) *dns.Msg {
	return new(dns.Msg).SetQuestion(dns.Fqdn(domain), dns.TypeA)
}

func testSnapshotWithDevice(upstream, hash string, logging bool, rules ...ListRule) *RuntimeSnapshot {
	var baseline []*CompiledList
	if len(rules) > 0 {
		baseline = []*CompiledList{CompileList("test", rules)}
	}
	dev := &CompiledDevice{
		Username:   "ari",
		AccountGen: 7,
		DeviceName: "macbook",
		DeviceHash: hash,
		Timezone:   time.UTC,
		Logging:    logging,
		Baseline:   baseline,
	}
	return &RuntimeSnapshot{
		Upstream:     upstream,
		ByDeviceHash: map[string]*CompiledDevice{hash: dev},
		ByUser:       map[string]*CompiledUser{"ari": {Username: "ari", Devices: map[string]*CompiledDevice{"macbook": dev}}},
	}
}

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
			r := NewResolver(staticSnapshotBlocker{snap: testSnapshotWithDevice(upstream, "dev", true)}, nil, BlockIPs{})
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
	r := NewResolver(staticSnapshotBlocker{snap: testSnapshotWithDevice(upstream, "dev", true)}, nil, BlockIPs{})
	msg := newTestDNSMsg("test.example")
	res, err := r.Resolve(msg, "dev")
	if err != nil || res.Id != msg.Id || res.Truncated || len(res.Answer) != 1 {
		t.Fatalf("TCP fallback: %v, %v", res, err)
	}
}

func TestResolver_LogAttributionAndOptOut(t *testing.T) {
	for _, tc := range []struct {
		questions []string
		domain    string
		blocked   bool
		list      string
		source    string
		rule      string
	}{
		{[]string{"ALLOWED.example", "Blocked.EXAMPLE"}, "blocked.example", true, "test", "baseline", "blocked.example"},
		{[]string{"sub.blocked.example"}, "sub.blocked.example", true, "test", "baseline", "blocked.example"},
		{[]string{"ok.blocked.example"}, "ok.blocked.example", false, "test", "baseline", "ok.blocked.example"},
		{[]string{"invalid", "AlLowed.example", "other.example"}, "allowed.example", false, "", "", ""},
		{[]string{"invalid"}, "", false, "", "", ""},
	} {
		t.Run(strings.Join(tc.questions, "/"), func(t *testing.T) {
			sink := &recordingLogSink{}
			snap := testSnapshotWithDevice("missing-port", "dev", true,
				ListRule{Domain: "blocked.example"},
				ListRule{Domain: "ok.blocked.example", Allowed: true},
			)
			r := NewResolver(staticSnapshotBlocker{snap: snap}, sink, BlockIPs{})
			msg := new(dns.Msg)
			for _, name := range tc.questions {
				msg.Question = append(msg.Question, dns.Question{Name: dns.Fqdn(name), Qtype: dns.TypeA, Qclass: dns.ClassINET})
			}
			_, _ = r.Resolve(msg, "dev")
			if tc.domain == "" {
				if len(sink.events) != 0 {
					t.Fatalf("logged invalid question: %+v", sink.events)
				}
				return
			}
			if len(sink.events) != 1 {
				t.Fatalf("logged %d entries, want 1", len(sink.events))
			}
			e := sink.events[0]
			if e.username != "ari" || e.accountGen != 7 || e.device != "macbook" || e.domain != tc.domain || e.blocked != tc.blocked ||
				e.list != tc.list || e.source != tc.source || e.rule != tc.rule {
				t.Fatalf("wrong log entry: got %+v, want domain=%q blocked=%v list=%q source=%q rule=%q",
					e, tc.domain, tc.blocked, tc.list, tc.source, tc.rule)
			}
		})
	}

	// Verify active schedule attribution for both blocked and explicitly allowed rules.
	workWhen, err := config.ParseWhen(map[string]string{"mon": "09:00-17:00"})
	if err != nil {
		t.Fatal(err)
	}
	deepWork := CompileList("deep-work", []ListRule{
		{Domain: "youtube.com", Allowed: false},
		{Domain: "music.youtube.com", Allowed: true},
	})
	snap := testSnapshotWithDevice("missing-port", "dev", true)
	snap.ByDeviceHash["dev"].Schedules = []CompiledSchedule{
		{Name: "focus", When: workWhen, Lists: []*CompiledList{deepWork}},
	}
	sink := &recordingLogSink{}
	r := NewResolver(staticSnapshotBlocker{snap: snap}, sink, BlockIPs{})
	r.(*resolver).now = func() time.Time { return time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC) } // Monday 10:00 UTC

	_, _ = r.Resolve(newTestDNSMsg("m.youtube.com"), "dev")
	_, _ = r.Resolve(newTestDNSMsg("music.youtube.com"), "dev")
	if len(sink.events) != 2 {
		t.Fatalf("logged %d schedule entries, want 2: %+v", len(sink.events), sink.events)
	}
	if got := sink.events[0]; !got.blocked || got.domain != "m.youtube.com" || got.list != "deep-work" || got.source != "schedule:focus" || got.rule != "youtube.com" {
		t.Fatalf("schedule block entry = %+v", got)
	}
	if got := sink.events[1]; got.blocked || got.domain != "music.youtube.com" || got.list != "deep-work" || got.source != "schedule:focus" || got.rule != "music.youtube.com" {
		t.Fatalf("schedule allow entry = %+v", got)
	}

	// Verify logging: false suppresses query logs completely.
	sink = &recordingLogSink{}
	snap = testSnapshotWithDevice("missing-port", "dev", false, ListRule{Domain: "blocked.example"})
	r = NewResolver(staticSnapshotBlocker{snap: snap}, sink, BlockIPs{})
	_, _ = r.Resolve(newTestDNSMsg("blocked.example"), "dev")
	if len(sink.events) != 0 {
		t.Fatalf("expected 0 logged events when logging=false, got %+v", sink.events)
	}
}

func TestResolver_UpstreamDefaultsAndRetry(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		r := NewResolver(staticSnapshotBlocker{snap: testSnapshotWithDevice("127.0.0.1:53", "dev", false)}, nil, BlockIPs{}).(*resolver)
		if r.upstreamTimeout < 2*time.Second || r.upstreamAttempts < 2 {
			t.Fatalf("unexpected defaults: timeout=%v attempts=%d", r.upstreamTimeout, r.upstreamAttempts)
		}
	})

	t.Run("retry_on_udp_timeout", func(t *testing.T) {
		var calls atomic.Int32
		var firstID atomic.Uint32
		upstream := udpUpstream(t, "127.0.0.1:0", func(w dns.ResponseWriter, q *dns.Msg) {
			n := calls.Add(1)
			if n == 1 {
				firstID.Store(uint32(q.Id))
				// Simulate a lost packet / timeout on the first attempt.
				return
			}
			if uint32(q.Id) == firstID.Load() {
				t.Errorf("retry reused previous upstream query ID %d", q.Id)
			}
			res := new(dns.Msg).SetReply(q)
			rr, _ := dns.NewRR("www.abendzeitung-muenchen.de. 60 IN A 82.211.32.194")
			res.Answer = []dns.RR{rr}
			_ = w.WriteMsg(res)
		})

		r := NewResolver(staticSnapshotBlocker{snap: testSnapshotWithDevice(upstream, "dev", false)}, nil, BlockIPs{}).(*resolver)
		r.upstreamTimeout = 100 * time.Millisecond

		msg := newTestDNSMsg("www.abendzeitung-muenchen.de")
		res, err := r.Resolve(msg, "dev")
		if err != nil {
			t.Fatalf("Resolve after transient UDP timeout failed: %v", err)
		}
		if res.Rcode != dns.RcodeSuccess || len(res.Answer) != 1 || res.Id != msg.Id {
			t.Fatalf("unexpected reply after retry: rcode=%d answers=%d id=%d", res.Rcode, len(res.Answer), res.Id)
		}
		if calls.Load() != 2 {
			t.Fatalf("upstream calls = %d, want 2", calls.Load())
		}
	})

	t.Run("retry_on_udp_timeout_falls_back_to_tcp", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var tcpCalls atomic.Int32
		startUpstream(t, &dns.Server{Listener: listener, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
			tcpCalls.Add(1)
			res := new(dns.Msg).SetReply(q)
			rr, _ := dns.NewRR("www.abendzeitung-muenchen.de. 60 IN A 82.211.32.194")
			res.Answer = []dns.RR{rr}
			_ = w.WriteMsg(res)
		})})
		// UDP blackholes all requests; retry must recover over TCP.
		upstream := udpUpstream(t, listener.Addr().String(), func(w dns.ResponseWriter, q *dns.Msg) {})

		r := NewResolver(staticSnapshotBlocker{snap: testSnapshotWithDevice(upstream, "dev", false)}, nil, BlockIPs{}).(*resolver)
		r.upstreamTimeout = 100 * time.Millisecond

		msg := newTestDNSMsg("www.abendzeitung-muenchen.de")
		res, err := r.Resolve(msg, "dev")
		if err != nil {
			t.Fatalf("Resolve TCP retry failed: %v", err)
		}
		if res.Rcode != dns.RcodeSuccess || len(res.Answer) != 1 || tcpCalls.Load() != 1 {
			t.Fatalf("unexpected TCP retry result: rcode=%d answers=%d tcpCalls=%d", res.Rcode, len(res.Answer), tcpCalls.Load())
		}
	})

	t.Run("retry_on_transient_servfail", func(t *testing.T) {
		var calls atomic.Int32
		upstream := udpUpstream(t, "127.0.0.1:0", func(w dns.ResponseWriter, q *dns.Msg) {
			if calls.Add(1) == 1 {
				_ = w.WriteMsg(new(dns.Msg).SetRcode(q, dns.RcodeServerFailure))
				return
			}
			res := new(dns.Msg).SetReply(q)
			rr, _ := dns.NewRR("www.abendzeitung-muenchen.de. 60 IN A 82.211.32.194")
			res.Answer = []dns.RR{rr}
			_ = w.WriteMsg(res)
		})

		r := NewResolver(staticSnapshotBlocker{snap: testSnapshotWithDevice(upstream, "dev", false)}, nil, BlockIPs{}).(*resolver)
		r.upstreamTimeout = 200 * time.Millisecond

		msg := newTestDNSMsg("www.abendzeitung-muenchen.de")
		res, err := r.Resolve(msg, "dev")
		if err != nil {
			t.Fatalf("Resolve after transient SERVFAIL failed: %v", err)
		}
		if res.Rcode != dns.RcodeSuccess || len(res.Answer) != 1 || calls.Load() != 2 {
			t.Fatalf("unexpected reply after transient SERVFAIL: rcode=%d answers=%d calls=%d", res.Rcode, len(res.Answer), calls.Load())
		}
	})

	t.Run("persistent_timeout_returns_servfail_with_context", func(t *testing.T) {
		upstream := udpUpstream(t, "127.0.0.1:0", func(w dns.ResponseWriter, q *dns.Msg) {})
		r := NewResolver(staticSnapshotBlocker{snap: testSnapshotWithDevice(upstream, "dev", false)}, nil, BlockIPs{}).(*resolver)
		r.upstreamTimeout = 50 * time.Millisecond

		msg := new(dns.Msg).SetQuestion("www.abendzeitung-muenchen.de.", dns.TypeHTTPS)
		msg.Id = 777
		res, err := r.Resolve(msg, "dev")
		if err == nil {
			t.Fatal("expected error on persistent upstream timeout")
		}
		if res == nil || res.Rcode != dns.RcodeServerFailure || res.Id != 777 {
			t.Fatalf("unexpected SERVFAIL reply: %+v", res)
		}
		for _, want := range []string{"www.abendzeitung-muenchen.de", "HTTPS", upstream, "2 attempts"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q missing %q", err.Error(), want)
			}
		}
	})

	t.Run("shared_deadline_caps_total_budget_across_udp_and_tcp", func(t *testing.T) {
		// Both UDP and TCP accept requests silently so every exchange hits its deadline.
		tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		startUpstream(t, &dns.Server{Listener: tcpLn, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {})})
		upstream := udpUpstream(t, tcpLn.Addr().String(), func(w dns.ResponseWriter, q *dns.Msg) {})

		r := NewResolver(staticSnapshotBlocker{snap: testSnapshotWithDevice(upstream, "dev", false)}, nil, BlockIPs{}).(*resolver)
		r.upstreamTimeout = 100 * time.Millisecond
		r.upstreamTotalBudget = 180 * time.Millisecond

		start := time.Now()
		res, err := r.Resolve(newTestDNSMsg("www.abendzeitung-muenchen.de"), "dev")
		elapsed := time.Since(start)
		if err == nil || res == nil || res.Rcode != dns.RcodeServerFailure {
			t.Fatalf("expected SERVFAIL error, got res=%v err=%v", res, err)
		}
		// Without a shared deadline, UDP (100ms) + TCP (100ms) + UDP (100ms) would exceed 300ms.
		if elapsed > 260*time.Millisecond {
			t.Fatalf("Resolve exceeded shared total budget: elapsed=%v", elapsed)
		}
	})

	t.Run("silent_tcp_retry_reserves_budget_for_udp_fallback", func(t *testing.T) {
		// TCP accepts silently while UDP drops only the first request; UDP fallback must still succeed.
		tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		startUpstream(t, &dns.Server{Listener: tcpLn, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {})})
		var udpCalls atomic.Int32
		upstream := udpUpstream(t, tcpLn.Addr().String(), func(w dns.ResponseWriter, q *dns.Msg) {
			if udpCalls.Add(1) == 1 {
				return
			}
			res := new(dns.Msg).SetReply(q)
			rr, _ := dns.NewRR("www.abendzeitung-muenchen.de. 60 IN A 82.211.32.194")
			res.Answer = []dns.RR{rr}
			_ = w.WriteMsg(res)
		})

		r := NewResolver(staticSnapshotBlocker{snap: testSnapshotWithDevice(upstream, "dev", false)}, nil, BlockIPs{}).(*resolver)
		r.upstreamTimeout = 100 * time.Millisecond
		r.upstreamTotalBudget = 200 * time.Millisecond

		res, err := r.Resolve(newTestDNSMsg("www.abendzeitung-muenchen.de"), "dev")
		if err != nil {
			t.Fatalf("Resolve failed despite healthy second UDP attempt: %v", err)
		}
		if res.Rcode != dns.RcodeSuccess || len(res.Answer) != 1 || udpCalls.Load() != 2 {
			t.Fatalf("unexpected fallback result: rcode=%d answers=%d udpCalls=%d", res.Rcode, len(res.Answer), udpCalls.Load())
		}
	})
}
