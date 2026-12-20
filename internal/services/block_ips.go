package services

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// BlockIPs holds the IPv4 and optional IPv6 target addresses returned for
// blocked DNS queries. When neither is configured, blocked queries return NXDOMAIN.
type BlockIPs struct {
	IPv4 netip.Addr
	IPv6 netip.Addr
}

// Enabled reports whether at least one valid block-page target IP is configured.
func (b BlockIPs) Enabled() bool {
	return b.hasIPv4() || b.hasIPv6()
}

func (b BlockIPs) hasIPv4() bool {
	return b.IPv4.Is4() && !b.IPv4.IsUnspecified() && b.IPv4.Zone() == ""
}

func (b BlockIPs) hasIPv6() bool {
	return b.IPv6.Is6() && !b.IPv6.Is4In6() && !b.IPv6.IsUnspecified() && b.IPv6.Zone() == ""
}

// ParseBlockIPs parses optional IPv4 and IPv6 strings from flags or environment variables.
func ParseBlockIPs(rawIPv4, rawIPv6 string) (BlockIPs, error) {
	ipv4, err := parseBlockAddr(rawIPv4, false)
	if err != nil {
		return BlockIPs{}, fmt.Errorf("invalid block IPv4 address: %w", err)
	}
	ipv6, err := parseBlockAddr(rawIPv6, true)
	if err != nil {
		return BlockIPs{}, fmt.Errorf("invalid block IPv6 address: %w", err)
	}
	return BlockIPs{IPv4: ipv4, IPv6: ipv6}, nil
}

func parseBlockAddr(raw string, wantIPv6 bool) (netip.Addr, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Addr{}, nil
	}

	addr, err := netip.ParseAddr(trimmed)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("expected an IP address, got %q", raw)
	}
	if addr.Zone() != "" || addr.IsUnspecified() {
		return netip.Addr{}, fmt.Errorf("address %q must be a routable IP without zone", raw)
	}
	if wantIPv6 && (!addr.Is6() || addr.Is4In6()) {
		return netip.Addr{}, fmt.Errorf("expected an IPv6 address, got %q", raw)
	}
	if !wantIPv6 && !addr.Is4() {
		return netip.Addr{}, fmt.Errorf("expected an IPv4 address, got %q", raw)
	}
	return addr, nil
}

// ResolveBlockIPs returns configured block IPs unchanged. When none are set in
// production mode (domain set and not localhost), it resolves domain's A/AAAA
// records so blocked queries point at the instance without extra configuration.
func ResolveBlockIPs(
	ctx context.Context,
	domain string,
	configured BlockIPs,
	lookup func(context.Context, string) ([]netip.Addr, error),
) (BlockIPs, error) {
	if configured.Enabled() || domain == "" || domain == "localhost" {
		return configured, nil
	}
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}

	addrs, err := lookup(ctx, domain)
	if err != nil {
		return BlockIPs{}, fmt.Errorf("resolve block IPs for %q: %w", domain, err)
	}
	return pickBlockIPs(addrs), nil
}

// pickBlockIPs selects the first valid IPv4 and IPv6 addresses from a DNS lookup.
func pickBlockIPs(addrs []netip.Addr) BlockIPs {
	var ips BlockIPs
	for _, raw := range addrs {
		addr := raw.Unmap()
		if addr.IsUnspecified() || addr.Zone() != "" {
			continue
		}
		if addr.Is4() && !ips.IPv4.IsValid() {
			ips.IPv4 = addr
		} else if addr.Is6() && !ips.IPv6.IsValid() {
			ips.IPv6 = addr
		}
	}
	return ips
}
