package middleware

import (
	"net/http"
	"strings"
)

// BlockedHostRedirect intercepts requests carrying a foreign Host header before
// downstream routing or request logging runs. Top-level browser navigations are
// redirected to https://<domain>/blocked; subresources and non-navigation
// requests receive 204 No Content. Both responses disable caching so schedule
// transitions take effect immediately.
func BlockedHostRedirect(domain string) func(http.Handler) http.Handler {
	normalizedDomain := normalizedHost(domain)
	if normalizedDomain == "" || normalizedDomain == "localhost" {
		return func(next http.Handler) http.Handler { return next }
	}

	blockPageURL := "https://" + normalizedDomain + "/blocked"
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isAllowedHost(requestHost(r.Host), normalizedDomain) {
				next.ServeHTTP(w, r)
				return
			}
			serveForeignHost(w, r, blockPageURL)
		})
	}
}

// isAllowedHost permits the instance domain, single-level device subdomains
// (<device>.<domain>), and local loopback hosts.
func isAllowedHost(host, domain string) bool {
	if host == domain || host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	suffix := "." + domain
	if strings.HasSuffix(host, suffix) {
		prefix := host[:len(host)-len(suffix)]
		return prefix != "" && !strings.Contains(prefix, ".") && !strings.ContainsAny(prefix, "[]:")
	}
	return false
}

// isBrowserNavigation identifies top-level page navigations so embedded
// iframes, trackers, scripts, and API fetches get a quiet 204 instead of a redirect.
func isBrowserNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if dest := strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")); dest != "" && !strings.EqualFold(dest, "document") {
		return false
	}
	if mode := strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")); mode != "" {
		return strings.EqualFold(mode, "navigate")
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

func serveForeignHost(w http.ResponseWriter, r *http.Request, blockPageURL string) {
	w.Header().Set("Cache-Control", "no-store")
	if isBrowserNavigation(r) {
		w.Header().Set("Location", blockPageURL)
		w.WriteHeader(http.StatusFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
