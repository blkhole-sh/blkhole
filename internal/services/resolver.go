package services

import (
	"fmt"
	"log"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/miekg/dns"
)

// Resolver contains the core dns resolving logic used in DoH and DoT
type Resolver interface {
	Resolve(*dns.Msg, string) (*dns.Msg, error)
}

// MutableResolver supports changing the upstream DNS server without restarting.
type MutableResolver interface {
	Resolver
	SetUpstreamDNS(string)
	UpstreamDNS() string
}

// resolver implements the Resolver interface
type resolver struct {
	contentBlocker ContentBlocker
	statsCache     cache.StatsCache
	deviceCache    cache.DeviceCache
	upstreamDNS    string
	upstreamMu     sync.RWMutex
	queryLog       *QueryLogBuffer
}

// NewResolver creates a new Resolver instance
func NewResolver(contentBlocker ContentBlocker, statsCache cache.StatsCache, deviceCache cache.DeviceCache, upstreamDNS string, queryLog *QueryLogBuffer) MutableResolver {
	return &resolver{
		contentBlocker: contentBlocker,
		statsCache:     statsCache,
		deviceCache:    deviceCache,
		upstreamDNS:    upstreamDNS,
		queryLog:       queryLog,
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

func (r *resolver) SetUpstreamDNS(value string) {
	r.upstreamMu.Lock()
	r.upstreamDNS = value
	r.upstreamMu.Unlock()
}

func (r *resolver) UpstreamDNS() string {
	r.upstreamMu.RLock()
	defer r.upstreamMu.RUnlock()
	return r.upstreamDNS
}

// Resolve processes a query for a registered device on any DNS transport.
func (r *resolver) Resolve(msg *dns.Msg, deviceHash string) (*dns.Msg, error) {
	if _, ok := r.deviceCache.GetDeviceID(deviceHash); !ok || deviceHash == "" {
		return new(dns.Msg).SetRcode(msg, dns.RcodeRefused), nil
	}
	r.statsCache.Increment(deviceHash)

	var logDomain string
	for _, question := range msg.Question {
		domain := strings.ToLower(strings.TrimSuffix(question.Name, "."))
		blocked, err := r.contentBlocker.IsBlocked(domain, deviceHash)
		if err != nil {
			// A failed check (e.g. unusual domain format) must not block the query.
			log.Printf("content blocker check failed for %q: %v", domain, err)
			continue
		}
		if blocked {
			r.statsCache.IncrementBlocked(deviceHash)
			if r.queryLog != nil {
				r.queryLog.Enqueue(deviceHash, domain, true)
			}
			return new(dns.Msg).SetRcode(msg, dns.RcodeNameError), nil
		}
		if logDomain == "" {
			logDomain = domain
		}
	}
	if r.queryLog != nil && logDomain != "" {
		r.queryLog.Enqueue(deviceHash, logDomain, false)
	}

	query := msg.Copy()
	for query.Id == msg.Id {
		query.Id = dns.Id()
	}
	const udpSize = 1232 // Fits an IPv6 packet at its minimum MTU.
	upstreamOnlyOPT := query.IsEdns0() == nil
	if upstreamOnlyOPT {
		query.SetEdns0(udpSize, false)
	}
	upstream := r.UpstreamDNS()
	client := dns.Client{UDPSize: udpSize, Timeout: time.Second}
	res, _, err := client.Exchange(query, upstream)
	if err == nil && res.Truncated {
		client.Net = "tcp"
		res, _, err = client.Exchange(query, upstream)
	}
	if err != nil {
		return new(dns.Msg).SetRcode(msg, dns.RcodeServerFailure), fmt.Errorf("failed to forward dns query to upstream server: %w", err)
	}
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
