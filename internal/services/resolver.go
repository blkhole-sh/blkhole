package services

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/miekg/dns"
)

// Short TTL on synthetic block-page answers so schedule transitions stop
// redirecting shortly after a blocking window ends.
const blockedRecordTTL uint32 = 10

// QueryLogSink receives non-blocking DNS query log events (implemented by
// internal/querylog; nil disables logging cleanly).
type QueryLogSink interface {
	Enqueue(username, device, domain string, blocked bool)
}

// Resolver processes DNS queries across DoH, DoT, and DoQ transports.
type Resolver interface {
	Resolve(*dns.Msg, string) (*dns.Msg, error)
}

type resolver struct {
	contentBlocker ContentBlocker
	queryLog       QueryLogSink
	blockIPs       BlockIPs
	now            func() time.Time
}

// NewResolver creates a lock-free DNS Resolver backed by ContentBlocker snapshots.
func NewResolver(contentBlocker ContentBlocker, queryLog QueryLogSink, blockIPs BlockIPs) Resolver {
	return &resolver{
		contentBlocker: contentBlocker,
		queryLog:       queryLog,
		blockIPs:       blockIPs,
		now:            time.Now,
	}
}

// ValidateUpstreamDNS validates an IP address and port used as an upstream DNS server.
func ValidateUpstreamDNS(addr string) (string, error) {
	endpoint, err := netip.ParseAddrPort(addr)
	if err != nil || endpoint.Port() == 0 || endpoint.Addr().Unmap().IsUnspecified() || endpoint.Addr().Zone() != "" {
		return "", fmt.Errorf("expected an IP address and port (1-65535), got %q", addr)
	}
	return addr, nil
}

// Resolve processes a query for a registered device on any DNS transport.
// The entire lookup path is lock-free via a single atomic RuntimeSnapshot load.
func (r *resolver) Resolve(msg *dns.Msg, deviceHash string) (*dns.Msg, error) {
	// 1. Load immutable snapshot once; refuse queries for unknown or deleted device hashes.
	snap := r.contentBlocker.Snapshot()
	if snap == nil || deviceHash == "" {
		return new(dns.Msg).SetRcode(msg, dns.RcodeRefused), nil
	}
	dev, ok := snap.ByDeviceHash[deviceHash]
	if !ok {
		return new(dns.Msg).SetRcode(msg, dns.RcodeRefused), nil
	}

	// 2. Evaluate each question against the device's baseline and active schedules.
	now := r.now()
	var logDomain string
	for _, question := range msg.Question {
		domain := strings.ToLower(strings.TrimSuffix(question.Name, "."))
		dec := dev.evaluate(domain, now)
		if dec.Blocked {
			if r.queryLog != nil && dev.Logging {
				r.queryLog.Enqueue(dev.Username, dev.DeviceName, domain, true)
			}
			return r.blockedResponse(msg, question), nil
		}
		if logDomain == "" && config.ValidDNSName(domain, true) {
			logDomain = domain
		}
	}

	// 3. Record allowed query only when logging is enabled for this user.
	if r.queryLog != nil && dev.Logging && logDomain != "" {
		r.queryLog.Enqueue(dev.Username, dev.DeviceName, logDomain, false)
	}

	// 4. Forward allowed query to the snapshot's upstream resolver (UDP with TCP fallback on TC).
	query := msg.Copy()
	for query.Id == msg.Id {
		query.Id = dns.Id()
	}
	const udpSize = 1232 // Fits an IPv6 packet at its minimum MTU.
	upstreamOnlyOPT := query.IsEdns0() == nil
	if upstreamOnlyOPT {
		query.SetEdns0(udpSize, false)
	}

	upstream := snap.Upstream
	client := dns.Client{UDPSize: udpSize, Timeout: time.Second}
	res, _, err := client.Exchange(query, upstream)
	if err == nil && res.Truncated {
		client.Net = "tcp"
		res, _, err = client.Exchange(query, upstream)
	}
	if err != nil {
		return new(dns.Msg).SetRcode(msg, dns.RcodeServerFailure), fmt.Errorf("failed to forward dns query to upstream server: %w", err)
	}

	// Strip synthetic OPT record when the caller did not send EDNS0.
	if upstreamOnlyOPT {
		res.Extra = slices.DeleteFunc(res.Extra, func(rr dns.RR) bool { return rr.Header().Rrtype == dns.TypeOPT })
		if res.Rcode > 0xf {
			// Extended rcodes cannot be encoded without OPT.
			res.Rcode = dns.RcodeServerFailure
		}
	}
	res.Id = msg.Id
	return res, nil
}

// blockedResponse returns NXDOMAIN when no block IP is configured, or a NOERROR
// response with synthetic A/AAAA records pointing at the blkhole server.
// Non-address queries (e.g. HTTPS/SVCB) receive an empty NOERROR answer so
// browsers do not receive upstream ECH, ALPN h3, or IP hints.
func (r *resolver) blockedResponse(msg *dns.Msg, q dns.Question) *dns.Msg {
	if !r.blockIPs.Enabled() {
		return new(dns.Msg).SetRcode(msg, dns.RcodeNameError)
	}

	resp := new(dns.Msg).SetReply(msg)
	if q.Qclass != dns.ClassINET && q.Qclass != dns.ClassANY {
		return resp
	}
	switch q.Qtype {
	case dns.TypeA:
		if r.blockIPs.hasIPv4() {
			resp.Answer = append(resp.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: blockedRecordTTL},
				A:   net.IP(r.blockIPs.IPv4.AsSlice()),
			})
		}
	case dns.TypeAAAA:
		if r.blockIPs.hasIPv6() {
			resp.Answer = append(resp.Answer, &dns.AAAA{
				Hdr:  dns.RR_Header{Name: q.Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: blockedRecordTTL},
				AAAA: net.IP(r.blockIPs.IPv6.AsSlice()),
			})
		}
	}
	return resp
}
