package services

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/miekg/dns"
)

// mockContentBlocker implements ContentBlocker for resolver tests
type mockContentBlocker struct {
	isBlockedFunc func(domain, deviceHash string) (bool, error)
}

func (m *mockContentBlocker) Init() error   { return nil }
func (m *mockContentBlocker) Reload() error { return nil }
func (m *mockContentBlocker) IsBlocked(domain, deviceHash string) (bool, error) {
	if m.isBlockedFunc != nil {
		return m.isBlockedFunc(domain, deviceHash)
	}
	return false, nil
}

// mockStatsCache implements cache.StatsCache for resolver tests
type mockStatsCache struct {
	incrementedHashes []string
	blockedHashes     []string
	cache.DeviceCache
}

func (m *mockStatsCache) Increment(deviceHash string) {
	m.incrementedHashes = append(m.incrementedHashes, deviceHash)
}
func (m *mockStatsCache) IncrementBlocked(deviceHash string) {
	m.blockedHashes = append(m.blockedHashes, deviceHash)
}
func (m *mockStatsCache) IncrementAt(h string, _ time.Time, _ int)                     {}
func (m *mockStatsCache) IncrementBlockedAt(h string, _ time.Time, _ int)              {}
func (m *mockStatsCache) GetCounts(h, r string) []model.StatCount                      { return nil }
func (m *mockStatsCache) GetBlockedCounts(h, r string) []model.StatCount               { return nil }
func (m *mockStatsCache) GetUserCounts(hs []string, r string) []model.StatCount        { return nil }
func (m *mockStatsCache) GetUserBlockedCounts(hs []string, r string) []model.StatCount { return nil }
func (m *mockStatsCache) GetUserQPS([]string, time.Time, time.Time, time.Duration) ([]model.StatCount, []model.StatCount) {
	return nil, nil
}
func (m *mockStatsCache) Start()   {}
func (m *mockStatsCache) Cleanup() {}

// newTestDeviceCache returns a device cache populated with the given hashes
func newTestDeviceCache(hashes ...string) cache.DeviceCache {
	dc := cache.NewDeviceCache()
	devices := make([]*model.Device, len(hashes))
	for i, h := range hashes {
		devices[i] = &model.Device{ID: i + 1, Hash: h}
	}
	dc.Load(devices, nil)
	return dc
}

func newTestDNSMsg(domain string) *dns.Msg {
	return newTestDNSMsgType(domain, dns.TypeA)
}

func newTestDNSMsgType(domain string, qtype uint16) *dns.Msg {
	msg := new(dns.Msg)
	msg.SetQuestion(dns.Fqdn(domain), qtype)
	return msg
}

func TestResolverUpdatesUpstreamDNS(t *testing.T) {
	r := NewResolver(&mockContentBlocker{}, &mockStatsCache{}, newTestDeviceCache(), "9.9.9.9:53", nil, BlockIPs{})
	r.SetUpstreamDNS("1.1.1.1:53")
	if got := r.UpstreamDNS(); got != "1.1.1.1:53" {
		t.Fatalf("UpstreamDNS() = %q, want 1.1.1.1:53", got)
	}
}

func TestValidateUpstreamDNS(t *testing.T) {
	for _, addr := range []string{"1.1.1.1:53", "127.0.0.1:1", "[2001:db8::1]:65535", "[::ffff:192.0.2.1]:53"} {
		if got, err := ValidateUpstreamDNS(addr); err != nil || got != addr {
			t.Errorf("ValidateUpstreamDNS(%q) = %q, %v", addr, got, err)
		}
	}
	for _, addr := range []string{
		"example.com:53", "999.999.999.999:99999", "1.2.3:53", "01.2.3.4:53", "[1.1.1.1]:53",
		"0.0.0.0:53", "[::]:53", "[0:0:0:0:0:0:0:0]:53", "[::ffff:0.0.0.0]:53",
		"1.1.1.1:0", "1.1.1.1:65536", "1.1.1.1:domain", "1.1.1.1:", "1.1.1.1",
		"[1:2:3]:53", "::1:53", "[fe80::1%eth0]:53",
	} {
		if _, err := ValidateUpstreamDNS(addr); err == nil {
			t.Errorf("ValidateUpstreamDNS accepted %q", addr)
		}
	}
}

func TestResolver_BlockedDomain_ReturnsNXDOMAIN(t *testing.T) {
	blocker := &mockContentBlocker{
		isBlockedFunc: func(domain, _ string) (bool, error) {
			return domain == "blocked.com", nil
		},
	}
	stats := &mockStatsCache{}
	r := NewResolver(blocker, stats, newTestDeviceCache("device-hash"), "missing-port", nil, BlockIPs{})

	msg := newTestDNSMsg("blocked.com")
	resp, err := r.Resolve(msg, "device-hash")

	if err != nil {
		t.Fatalf("Resolve() unexpected error: %v", err)
	}
	if resp.Rcode != dns.RcodeNameError {
		t.Errorf("expected NXDOMAIN (%d), got %d", dns.RcodeNameError, resp.Rcode)
	}
	if len(resp.Answer) != 0 {
		t.Errorf("expected empty Answer for blocked domain, got %d records", len(resp.Answer))
	}
}

func TestResolver_BlockedDomain_IncrementsBlockedStat(t *testing.T) {
	blocker := &mockContentBlocker{
		isBlockedFunc: func(_, _ string) (bool, error) { return true, nil },
	}
	stats := &mockStatsCache{}
	r := NewResolver(blocker, stats, newTestDeviceCache("dev-hash"), "missing-port", nil, BlockIPs{})

	r.Resolve(newTestDNSMsg("blocked.com"), "dev-hash")

	if len(stats.blockedHashes) == 0 || stats.blockedHashes[0] != "dev-hash" {
		t.Errorf("IncrementBlocked not called with correct device hash, got %v", stats.blockedHashes)
	}
}

func TestResolver_EmptyDeviceHash_ReturnsREFUSED(t *testing.T) {
	blocker := &mockContentBlocker{}
	stats := &mockStatsCache{}
	r := NewResolver(blocker, stats, newTestDeviceCache(), "missing-port", nil, BlockIPs{})

	resp, err := r.Resolve(newTestDNSMsg("example.com"), "")
	if err != nil || resp.Rcode != dns.RcodeRefused {
		t.Fatalf("empty device: want REFUSED; got %v, %v", resp, err)
	}

	if len(stats.incrementedHashes) != 0 {
		t.Errorf("Increment should not be called for empty device hash, got %v", stats.incrementedHashes)
	}
}

func replyOK(w dns.ResponseWriter, q *dns.Msg) { w.WriteMsg(new(dns.Msg).SetReply(q)) }

func TestResolver_NonBlockedDomain_IncrementsQueryStat(t *testing.T) {
	blocker := &mockContentBlocker{
		isBlockedFunc: func(_, _ string) (bool, error) { return false, nil },
	}
	stats := &mockStatsCache{}
	upstream := udpUpstream(t, "127.0.0.1:0", replyOK)
	r := NewResolver(blocker, stats, newTestDeviceCache("my-device"), upstream, nil, BlockIPs{})

	r.Resolve(newTestDNSMsg("example.com"), "my-device")

	if len(stats.incrementedHashes) == 0 || stats.incrementedHashes[0] != "my-device" {
		t.Errorf("Increment not called with correct device hash, got %v", stats.incrementedHashes)
	}
}

func TestResolver_UnknownDevice_ReturnsREFUSED(t *testing.T) {
	blocker := &mockContentBlocker{}
	stats := &mockStatsCache{}
	r := NewResolver(blocker, stats, newTestDeviceCache(), "missing-port", nil, BlockIPs{})

	resp, err := r.Resolve(newTestDNSMsg("example.com"), "unknown-device")

	if err != nil {
		t.Fatalf("Resolve() unexpected error: %v", err)
	}
	if resp.Rcode != dns.RcodeRefused {
		t.Errorf("expected REFUSED (%d), got %d", dns.RcodeRefused, resp.Rcode)
	}
	if len(stats.incrementedHashes) != 0 {
		t.Errorf("Increment should not be called for unknown device, got %v", stats.incrementedHashes)
	}
}

func TestResolver_ContentBlockerError_DoesNotBlock(t *testing.T) {
	blocker := &mockContentBlocker{
		isBlockedFunc: func(domain, _ string) (bool, error) {
			return false, fmt.Errorf("invalid domain format: %s", domain)
		},
	}
	stats := &mockStatsCache{}
	upstream := udpUpstream(t, "127.0.0.1:0", replyOK)
	r := NewResolver(blocker, stats, newTestDeviceCache("dev"), upstream, nil, BlockIPs{})

	resp, err := r.Resolve(newTestDNSMsg("_dmarc.example.com"), "dev")

	if err != nil || resp.Rcode != dns.RcodeSuccess {
		t.Errorf("content blocker error must still forward: %v, %v", resp, err)
	}
	if len(stats.blockedHashes) != 0 {
		t.Errorf("IncrementBlocked should not be called on blocker error, got %v", stats.blockedHashes)
	}
}

func TestResolver_UpstreamFailure_ReturnsSERVFAIL(t *testing.T) {
	blocker := &mockContentBlocker{
		isBlockedFunc: func(_, _ string) (bool, error) { return false, nil },
	}
	stats := &mockStatsCache{}
	r := NewResolver(blocker, stats, newTestDeviceCache("dev"), "missing-port", nil, BlockIPs{})

	msg := newTestDNSMsg("example.com")
	resp, err := r.Resolve(msg, "dev")

	if err == nil {
		t.Error("expected error for upstream failure, got nil")
	}
	if resp.Rcode != dns.RcodeServerFailure {
		t.Errorf("expected SERVFAIL (%d), got %d", dns.RcodeServerFailure, resp.Rcode)
	}
}

func TestParseBlockIPs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		v4, v6  string
		wantV4  string
		wantV6  string
		wantErr bool
	}{
		{"empty", "", "", "", "", false},
		{"ipv4-only", "203.0.113.10", "", "203.0.113.10", "", false},
		{"dual-stack", "203.0.113.10", "2001:db8::10", "203.0.113.10", "2001:db8::10", false},
		{"ipv6-only", "", "2001:db8::10", "", "2001:db8::10", false},
		{"v6-in-v4", "2001:db8::10", "", "", "", true},
		{"v4-in-v6", "", "203.0.113.10", "", "", true},
		{"v4-mapped-in-v6", "", "::ffff:203.0.113.10", "", "", true},
		{"unspecified-v4", "0.0.0.0", "", "", "", true},
		{"unspecified-v6", "", "::", "", "", true},
		{"zoned-v6", "", "fe80::1%eth0", "", "", true},
		{"not-an-ip", "not-an-ip", "", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ips, err := ParseBlockIPs(tc.v4, tc.v6)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ParseBlockIPs(%q, %q) err = %v, wantErr=%v", tc.v4, tc.v6, err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if tc.wantV4 != "" && ips.IPv4.String() != tc.wantV4 {
				t.Fatalf("IPv4 = %v, want %s", ips.IPv4, tc.wantV4)
			}
			if tc.wantV6 != "" && ips.IPv6.String() != tc.wantV6 {
				t.Fatalf("IPv6 = %v, want %s", ips.IPv6, tc.wantV6)
			}
		})
	}
}

func TestResolveBlockIPs(t *testing.T) {
	explicit := BlockIPs{IPv4: netip.MustParseAddr("203.0.113.10")}
	lookupCalled := false
	failLookup := func(context.Context, string) ([]netip.Addr, error) {
		lookupCalled = true
		return nil, errors.New("unexpected lookup")
	}

	// Explicit config skips DNS lookup.
	got, err := ResolveBlockIPs(t.Context(), "dns.example.com", explicit, failLookup)
	if err != nil || got != explicit || lookupCalled {
		t.Fatalf("explicit config: got (%+v, %v, called=%v)", got, err, lookupCalled)
	}

	// Local mode skips DNS lookup and keeps NXDOMAIN fallback.
	for _, domain := range []string{"", "localhost"} {
		got, err = ResolveBlockIPs(t.Context(), domain, BlockIPs{}, failLookup)
		if err != nil || got.Enabled() || lookupCalled {
			t.Fatalf("local mode (%q): got (%+v, %v, called=%v)", domain, got, err, lookupCalled)
		}
	}

	// Production mode with unset config resolves domain's A/AAAA records.
	got, err = ResolveBlockIPs(t.Context(), "dns.example.com", BlockIPs{}, func(_ context.Context, host string) ([]netip.Addr, error) {
		if host != "dns.example.com" {
			t.Fatalf("lookup host = %q, want dns.example.com", host)
		}
		return []netip.Addr{
			netip.MustParseAddr("0.0.0.0"),
			netip.MustParseAddr("203.0.113.20"),
			netip.MustParseAddr("203.0.113.21"),
			netip.MustParseAddr("2001:db8::20"),
		}, nil
	})
	if err != nil {
		t.Fatalf("ResolveBlockIPs failed: %v", err)
	}
	if got.IPv4.String() != "203.0.113.20" || got.IPv6.String() != "2001:db8::20" {
		t.Fatalf("resolved = %+v, want IPv4=203.0.113.20 IPv6=2001:db8::20", got)
	}

	// Lookup failures are returned to the caller.
	if _, err := ResolveBlockIPs(t.Context(), "dns.example.com", BlockIPs{}, failLookup); err == nil {
		t.Fatal("expected lookup error, got nil")
	}
}

func TestResolver_BlockedDomain_RedirectsToServerIPs(t *testing.T) {
	blocker := &mockContentBlocker{
		isBlockedFunc: func(domain, _ string) (bool, error) {
			return domain == "blocked.example", nil
		},
	}
	dualStack := BlockIPs{
		IPv4: netip.MustParseAddr("203.0.113.10"),
		IPv6: netip.MustParseAddr("2001:db8::10"),
	}
	ipv4Only := BlockIPs{IPv4: netip.MustParseAddr("203.0.113.10")}

	t.Run("A record dual-stack", func(t *testing.T) {
		stats := &mockStatsCache{}
		buf := NewQueryLogBuffer(nil)
		r := NewResolver(blocker, stats, newTestDeviceCache("dev"), "missing-port", buf, dualStack)

		resp, err := r.Resolve(newTestDNSMsgType("blocked.example", dns.TypeA), "dev")
		if err != nil {
			t.Fatalf("Resolve() error: %v", err)
		}
		if resp.Rcode != dns.RcodeSuccess {
			t.Fatalf("Rcode = %d, want NOERROR (%d)", resp.Rcode, dns.RcodeSuccess)
		}
		if len(resp.Answer) != 1 {
			t.Fatalf("len(Answer) = %d, want 1", len(resp.Answer))
		}
		rec, ok := resp.Answer[0].(*dns.A)
		if !ok {
			t.Fatalf("Answer[0] = %T, want *dns.A", resp.Answer[0])
		}
		if rec.A.String() != "203.0.113.10" {
			t.Fatalf("A = %s, want 203.0.113.10", rec.A)
		}
		if rec.Hdr.Ttl != blockedRecordTTL {
			t.Fatalf("TTL = %d, want %d", rec.Hdr.Ttl, blockedRecordTTL)
		}
		if len(stats.blockedHashes) != 1 || stats.blockedHashes[0] != "dev" {
			t.Fatalf("blocked stats = %v, want [dev]", stats.blockedHashes)
		}
		if len(buf.ch) != 1 {
			t.Fatalf("query log entries = %d, want 1", len(buf.ch))
		}
		entry := <-buf.ch
		if entry.Domain != "blocked.example" || !entry.Blocked {
			t.Fatalf("query log entry = %+v, want blocked.example blocked=true", entry)
		}
	})

	t.Run("AAAA record dual-stack", func(t *testing.T) {
		r := NewResolver(blocker, &mockStatsCache{}, newTestDeviceCache("dev"), "missing-port", nil, dualStack)

		resp, err := r.Resolve(newTestDNSMsgType("blocked.example", dns.TypeAAAA), "dev")
		if err != nil {
			t.Fatalf("Resolve() error: %v", err)
		}
		if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
			t.Fatalf("got Rcode=%d len(Answer)=%d, want NOERROR with 1 record", resp.Rcode, len(resp.Answer))
		}
		rec, ok := resp.Answer[0].(*dns.AAAA)
		if !ok || rec.AAAA.String() != "2001:db8::10" || rec.Hdr.Ttl != blockedRecordTTL {
			t.Fatalf("AAAA answer = %v, want 2001:db8::10 TTL %d", resp.Answer[0], blockedRecordTTL)
		}
	})

	t.Run("AAAA record with IPv4 only returns empty NOERROR", func(t *testing.T) {
		r := NewResolver(blocker, &mockStatsCache{}, newTestDeviceCache("dev"), "missing-port", nil, ipv4Only)

		resp, err := r.Resolve(newTestDNSMsgType("blocked.example", dns.TypeAAAA), "dev")
		if err != nil {
			t.Fatalf("Resolve() error: %v", err)
		}
		if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 0 {
			t.Fatalf("got Rcode=%d len(Answer)=%d, want empty NOERROR", resp.Rcode, len(resp.Answer))
		}
	})

	t.Run("A record with IPv6 only returns empty NOERROR", func(t *testing.T) {
		ipv6Only := BlockIPs{IPv6: netip.MustParseAddr("2001:db8::10")}
		r := NewResolver(blocker, &mockStatsCache{}, newTestDeviceCache("dev"), "missing-port", nil, ipv6Only)

		resp, err := r.Resolve(newTestDNSMsgType("blocked.example", dns.TypeA), "dev")
		if err != nil {
			t.Fatalf("Resolve() error: %v", err)
		}
		if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 0 {
			t.Fatalf("got Rcode=%d len(Answer)=%d, want empty NOERROR", resp.Rcode, len(resp.Answer))
		}
	})

	for _, qtype := range []uint16{dns.TypeHTTPS, dns.TypeSVCB, dns.TypeTXT} {
		t.Run("non-address "+dns.TypeToString[qtype]+" returns empty NOERROR", func(t *testing.T) {
			r := NewResolver(blocker, &mockStatsCache{}, newTestDeviceCache("dev"), "missing-port", nil, dualStack)

			resp, err := r.Resolve(newTestDNSMsgType("blocked.example", qtype), "dev")
			if err != nil {
				t.Fatalf("Resolve() error: %v", err)
			}
			if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 0 {
				t.Fatalf("got Rcode=%d len(Answer)=%d, want empty NOERROR", resp.Rcode, len(resp.Answer))
			}
		})
	}

	for _, qtype := range []uint16{dns.TypeA, dns.TypeAAAA} {
		t.Run("non-IN class "+dns.TypeToString[qtype]+" returns empty NOERROR", func(t *testing.T) {
			r := NewResolver(blocker, &mockStatsCache{}, newTestDeviceCache("dev"), "missing-port", nil, dualStack)
			msg := newTestDNSMsgType("blocked.example", qtype)
			msg.Question[0].Qclass = dns.ClassCHAOS

			resp, err := r.Resolve(msg, "dev")
			if err != nil {
				t.Fatalf("Resolve() error: %v", err)
			}
			if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 0 {
				t.Fatalf("got Rcode=%d len(Answer)=%d, want empty NOERROR", resp.Rcode, len(resp.Answer))
			}
		})
	}

	t.Run("ANY class A record synthesizes IN answer", func(t *testing.T) {
		r := NewResolver(blocker, &mockStatsCache{}, newTestDeviceCache("dev"), "missing-port", nil, dualStack)
		msg := newTestDNSMsgType("blocked.example", dns.TypeA)
		msg.Question[0].Qclass = dns.ClassANY

		resp, err := r.Resolve(msg, "dev")
		if err != nil {
			t.Fatalf("Resolve() error: %v", err)
		}
		if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
			t.Fatalf("got Rcode=%d len(Answer)=%d, want NOERROR with 1 record", resp.Rcode, len(resp.Answer))
		}
		rec, ok := resp.Answer[0].(*dns.A)
		if !ok || rec.Hdr.Class != dns.ClassINET || rec.A.String() != "203.0.113.10" {
			t.Fatalf("answer = %v, want IN A 203.0.113.10", resp.Answer[0])
		}
	})
}
