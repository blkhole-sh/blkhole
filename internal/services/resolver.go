package services

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/miekg/dns"
)

const (
	// Short TTL on block-page answers so schedule transitions take effect quickly.
	blockedRecordTTL uint32 = 10
	// Fits an IPv6 packet at its minimum MTU.
	upstreamUDPSize uint16 = 1232
	// Per-attempt upstream timeout; allows cold recursive lookups (e.g. Unbound + DNSSEC)
	// while keeping two attempts well inside DoQ/DoT (10s) and DoH (60s) deadlines.
	defaultUpstreamTimeout  = 2500 * time.Millisecond
	defaultUpstreamAttempts = 2
)

// QueryLogSink receives non-blocking DNS query log events (nil disables logging).
type QueryLogSink interface {
	Enqueue(username string, accountGen uint64, device, domain string, blocked bool, list, source, rule string)
}

// Resolver processes DNS queries across DoH, DoT, and DoQ transports.
type Resolver interface {
	Resolve(*dns.Msg, string) (*dns.Msg, error)
}

type resolver struct {
	contentBlocker      ContentBlocker
	queryLog            QueryLogSink
	blockIPs            BlockIPs
	now                 func() time.Time
	upstreamTimeout     time.Duration
	upstreamTotalBudget time.Duration
	upstreamAttempts    int
}

// NewResolver creates a lock-free DNS Resolver backed by ContentBlocker snapshots.
func NewResolver(contentBlocker ContentBlocker, queryLog QueryLogSink, blockIPs BlockIPs) Resolver {
	return &resolver{
		contentBlocker:   contentBlocker,
		queryLog:         queryLog,
		blockIPs:         blockIPs,
		now:              time.Now,
		upstreamTimeout:  defaultUpstreamTimeout,
		upstreamAttempts: defaultUpstreamAttempts,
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

// Resolve handles a DNS query for deviceHash via a lock-free snapshot lookup.
func (r *resolver) Resolve(msg *dns.Msg, deviceHash string) (*dns.Msg, error) {
	// Load snapshot once and refuse unknown or deleted device hashes.
	snap := r.contentBlocker.Snapshot()
	if snap == nil || deviceHash == "" {
		return new(dns.Msg).SetRcode(msg, dns.RcodeRefused), nil
	}
	dev, ok := snap.ByDeviceHash[deviceHash]
	if !ok {
		return new(dns.Msg).SetRcode(msg, dns.RcodeRefused), nil
	}

	// Evaluate each question against the device's baseline and active schedules.
	now := r.now()
	var (
		logDomain string
		logDec    Decision
	)
	for _, question := range msg.Question {
		domain := strings.ToLower(strings.TrimSuffix(question.Name, "."))
		dec := dev.evaluate(domain, now)
		if dec.Blocked {
			if r.queryLog != nil && dev.Logging {
				r.queryLog.Enqueue(dev.Username, dev.AccountGen, dev.DeviceName, domain, true, dec.ListName, dec.Source, dec.MatchedDomain)
			}
			return r.blockedResponse(msg, question), nil
		}
		if logDomain == "" && config.ValidDNSName(domain, true) {
			logDomain = domain
			logDec = dec
		}
	}

	// Record allowed query when logging is enabled for this user.
	if r.queryLog != nil && dev.Logging && logDomain != "" {
		var list, source, rule string
		if logDec.MatchedDomain != "" {
			list, source, rule = logDec.ListName, logDec.Source, logDec.MatchedDomain
		}
		r.queryLog.Enqueue(dev.Username, dev.AccountGen, dev.DeviceName, logDomain, false, list, source, rule)
	}

	// Forward allowed query to the upstream resolver with retry and TCP fallback.
	query := msg.Copy()
	upstreamOnlyOPT := query.IsEdns0() == nil
	if upstreamOnlyOPT {
		query.SetEdns0(upstreamUDPSize, false)
	}

	upstream := snap.Upstream
	res, err := r.forwardUpstream(query, msg.Id, upstream)
	if err != nil {
		return new(dns.Msg).SetRcode(msg, dns.RcodeServerFailure), err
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

// forwardUpstream exchanges query with upstream under a single shared deadline,
// retrying once on transport errors or transient SERVFAIL.
func (r *resolver) forwardUpstream(query *dns.Msg, callerID uint16, upstream string) (*dns.Msg, error) {
	timeout := r.upstreamTimeout
	if timeout <= 0 {
		timeout = defaultUpstreamTimeout
	}
	attempts := r.upstreamAttempts
	if attempts < 1 {
		attempts = 1
	}
	totalBudget := r.upstreamTotalBudget
	if totalBudget <= 0 {
		totalBudget = timeout * time.Duration(attempts)
	}

	ctx, cancel := context.WithTimeout(context.Background(), totalBudget)
	defer cancel()
	deadline, _ := ctx.Deadline()

	exchange := func(network string, maxWait time.Duration) (*dns.Msg, error) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, context.DeadlineExceeded
		}
		wait := min(maxWait, remaining)
		if wait <= 0 {
			return nil, context.DeadlineExceeded
		}
		client := dns.Client{
			Net:     network,
			Timeout: wait,
		}
		if network == "" {
			client.UDPSize = upstreamUDPSize
		}
		res, _, err := client.ExchangeContext(ctx, query, upstream)
		return res, err
	}

	var (
		lastRes        *dns.Msg
		lastErr        error
		preferTCPRetry bool
		attemptsMade   int
	)
	for attempt := 0; attempt < attempts && ctx.Err() == nil; attempt++ {
		attemptsMade = attempt + 1
		query.Id = nextUpstreamID(callerID, query.Id)

		if attempt > 0 && preferTCPRetry {
			// After a UDP failure/timeout, try TCP first while reserving half the remaining
			// budget so UDP fallback can still run if TCP hangs silently.
			if tcpWait := min(timeout, time.Until(deadline)/2); tcpWait > 0 {
				res, err := exchange("tcp", tcpWait)
				if err == nil && res != nil {
					if res.Rcode != dns.RcodeServerFailure || attempt == attempts-1 {
						return res, nil
					}
					lastRes, lastErr = res, nil
					continue
				}
				lastErr = err
				if ctx.Err() != nil {
					break
				}
			}
		}

		res, err := exchange("", timeout)
		if err == nil && res != nil && res.Truncated {
			res, err = exchange("tcp", timeout)
		}
		if err == nil && res != nil {
			if res.Rcode != dns.RcodeServerFailure || attempt == attempts-1 {
				return res, nil
			}
			lastRes, lastErr = res, nil
			preferTCPRetry = false
			continue
		}
		lastErr = err
		preferTCPRetry = true
	}

	if lastRes != nil {
		return lastRes, nil
	}
	if lastErr == nil {
		lastErr = ctx.Err()
	}
	qname, qtype := describeQuestion(query)
	return nil, fmt.Errorf("failed to forward dns query %s (%s) to upstream %s after %d attempts: %w", qname, qtype, upstream, attemptsMade, lastErr)
}

func nextUpstreamID(callerID, prevID uint16) uint16 {
	id := dns.Id()
	for id == callerID || id == prevID {
		id = dns.Id()
	}
	return id
}

func describeQuestion(msg *dns.Msg) (name, qtype string) {
	if msg == nil || len(msg.Question) == 0 {
		return "<empty>", "NONE"
	}
	q := msg.Question[0]
	qt := dns.TypeToString[q.Qtype]
	if qt == "" {
		qt = fmt.Sprintf("TYPE%d", q.Qtype)
	}
	return strings.TrimSuffix(q.Name, "."), qt
}

// blockedResponse returns NXDOMAIN or synthetic A/AAAA records (empty NOERROR for non-address types).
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
