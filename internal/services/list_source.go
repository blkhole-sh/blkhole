package services

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/repos"
)

const MaxListSourceBytes = 16 << 20

var ErrListTooLarge = errors.New("blocklist exceeds import limit")
var ErrListSource = errors.New("invalid or unavailable blocklist source")

func newListHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		// No environment proxy: this dialer must see and verify the destination.
		Transport: &http.Transport{DialContext: dialListHost, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many blocklist redirects")
			}
			return validateListURL(req.URL)
		},
	}
}

func validateListURL(u *url.URL) error {
	if u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return errors.New("blocklist URL must use HTTPS without credentials")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !publicListIP(ip) {
		return errors.New("blocklist destination is not public")
	}
	return nil
}

// netip.IsGlobalUnicast also includes private, shared, reserved and transition
// networks. Do not let a remote URL use those as routes into the local network.
var reservedListNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}
var globalIPv6 = netip.MustParsePrefix("2000::/3")

func publicListIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || (ip.Is6() && !globalIPv6.Contains(ip)) {
		return false
	}
	for _, prefix := range reservedListNetworks {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func dialListHost(ctx context.Context, network, address string) (net.Conn, error) {
	return dialListHostWith(ctx, network, address, net.DefaultResolver.LookupNetIP, new(net.Dialer).DialContext)
}

func dialListHostWith(ctx context.Context, network, address string,
	lookup func(context.Context, string, string) ([]netip.Addr, error),
	dial func(context.Context, string, string) (net.Conn, error),
) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	// Transport may dial without the request deadline. Leave time within the
	// client's 30s budget for TLS and the response, even if DNS or TCP stalls.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ips, err := lookup(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !publicListIP(ip) {
			return nil, errors.New("blocklist destination is not public")
		}
	}
	// Share the remaining time among the validated IPs; never resolve again.
	deadline, _ := ctx.Deadline()
	for i, ip := range ips {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		attempt, cancelAttempt := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(ips)-i))
		var conn net.Conn
		conn, err = dial(attempt, network, net.JoinHostPort(ip.String(), port))
		cancelAttempt()
		if err == nil {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("could not connect to blocklist host: %v", err)
}

func (ls *listService) readSource(ctx context.Context, source string) ([]repos.ListEntry, error) {
	if len(source) > MaxListSourceBytes {
		return nil, ErrListTooLarge
	}
	if source == "" {
		return nil, nil
	}
	text := strings.TrimSpace(source)
	if strings.ContainsAny(text, "\r\n") {
		return parseList(strings.NewReader(source))
	}
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "./") || strings.HasPrefix(text, "../") {
		return nil, errors.New("local blocklist paths are not allowed")
	}
	if !strings.Contains(text, "://") {
		return parseList(strings.NewReader(source))
	}
	if len(text) > 8192 {
		return nil, errors.New("blocklist URL too long")
	}
	u, err := url.Parse(text)
	if err != nil {
		return nil, errors.New("invalid blocklist URL")
	}
	if err := validateListURL(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := ls.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return nil, ue.Err
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("blocklist server returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > MaxListSourceBytes {
		return nil, ErrListTooLarge
	}
	return parseList(resp.Body)
}
