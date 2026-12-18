package middleware

import (
	"context"
	"net"
	"net/http"
	"strings"
)

type contextKey string

const DeviceKey contextKey = "device"

func normalizedHost(host string) string {
	if len(host) > 2 && host[0] == '[' && host[len(host)-1] == ']' && net.ParseIP(host[1:len(host)-1]) != nil {
		host = host[1 : len(host)-1]
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// requestHost strips any port from an HTTP Host header value and normalizes it.
func requestHost(host string) string {
	if hostname, _, err := net.SplitHostPort(host); err == nil {
		host = hostname
	}
	return normalizedHost(host)
}

// DeviceHashFromHost extracts a device hash from the subdomain.
//
// If the host matches the domain exactly → deviceHash is empty
// If the host is a subdomain of the domain → deviceHash = subdomain
// Otherwise → returns HTTP 403 Forbidden
func DeviceHashFromHost(domain string) func(http.Handler) http.Handler {
	domain = normalizedHost(domain)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := requestHost(r.Host)
			deviceHash := ""
			if host != domain && !strings.ContainsAny(host, "[]:") && strings.HasSuffix(host, "."+domain) {
				deviceHash = strings.TrimSuffix(host, "."+domain)
			} else if host != domain {
				http.Error(w, "invalid host", http.StatusForbidden)
				return
			}

			ctx := context.WithValue(r.Context(), DeviceKey, deviceHash)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
