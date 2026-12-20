package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBlockedHostRedirect_AllowedHostsPassThrough(t *testing.T) {
	const domain = "instance.example"

	for _, host := range []string{
		"instance.example",
		"INSTANCE.EXAMPLE.:443",
		"device123.instance.example",
		"device123.instance.example:443",
		"localhost",
		"localhost:8080",
		"127.0.0.1",
		"127.0.0.1:8080",
		"[::1]:8080",
	} {
		t.Run(host, func(t *testing.T) {
			called := false
			h := BlockedHostRedirect(domain)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusOK)
			}))

			req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
			req.Host = host
			req.Header.Set("Sec-Fetch-Mode", "navigate")
			rr := httptest.NewRecorder()

			h.ServeHTTP(rr, req)

			if !called || rr.Code != http.StatusOK {
				t.Fatalf("host %q: called=%v status=%d, want called=true status=200", host, called, rr.Code)
			}
		})
	}
}

func TestBlockedHostRedirect_LocalModeIsNoOp(t *testing.T) {
	for _, domain := range []string{"", "localhost"} {
		called := false
		h := BlockedHostRedirect(domain)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequest(http.MethodGet, "/reels", nil)
		req.Host = "www.instagram.com"
		req.Header.Set("Sec-Fetch-Mode", "navigate")
		rr := httptest.NewRecorder()

		h.ServeHTTP(rr, req)
		if !called || rr.Code != http.StatusOK {
			t.Fatalf("local domain %q: called=%v status=%d, want pass-through", domain, called, rr.Code)
		}
	}
}

func TestBlockedHostRedirect_ForeignNavigationsRedirect(t *testing.T) {
	const domain = "instance.example"

	tests := []struct {
		name   string
		host   string
		method string
		mode   string
		dest   string
		accept string
	}{
		{
			name:   "GET with Sec-Fetch-Mode navigate and Sec-Fetch-Dest document",
			host:   "www.instagram.com",
			method: http.MethodGet,
			mode:   "navigate",
			dest:   "document",
		},
		{
			name:   "GET with Sec-Fetch-Mode navigate",
			host:   "www.instagram.com",
			method: http.MethodGet,
			mode:   "navigate",
		},
		{
			name:   "HEAD with Sec-Fetch-Mode navigate",
			host:   "www.instagram.com:443",
			method: http.MethodHead,
			mode:   "navigate",
		},
		{
			name:   "GET without Sec-Fetch-Mode and text/html Accept",
			host:   "reddit.com",
			method: http.MethodGet,
			accept: "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8",
		},
		{
			name:   "Multi-level subdomain of own domain treated as foreign",
			host:   "nested.device.instance.example",
			method: http.MethodGet,
			mode:   "navigate",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			h := BlockedHostRedirect(domain)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
			}))

			req := httptest.NewRequest(tc.method, "/reels?secret=1", nil)
			req.Host = tc.host
			if tc.mode != "" {
				req.Header.Set("Sec-Fetch-Mode", tc.mode)
			}
			if tc.dest != "" {
				req.Header.Set("Sec-Fetch-Dest", tc.dest)
			}
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			rr := httptest.NewRecorder()

			h.ServeHTTP(rr, req)

			if called {
				t.Fatal("next handler must not be called for foreign host")
			}
			if rr.Code != http.StatusFound {
				t.Fatalf("status = %d, want 302", rr.Code)
			}
			if got := rr.Header().Get("Location"); got != "https://instance.example/blocked" {
				t.Fatalf("Location = %q, want https://instance.example/blocked", got)
			}
			if got := rr.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

func TestBlockedHostRedirect_ForeignSubresourcesReturn204(t *testing.T) {
	const domain = "instance.example"

	tests := []struct {
		name   string
		method string
		mode   string
		dest   string
		accept string
	}{
		{
			name:   "Embedded iframe navigation with Sec-Fetch-Mode navigate",
			method: http.MethodGet,
			mode:   "navigate",
			dest:   "iframe",
			accept: "text/html",
		},
		{
			name:   "Embedded frame without Sec-Fetch-Mode",
			method: http.MethodGet,
			dest:   "frame",
			accept: "text/html",
		},
		{
			name:   "Sec-Fetch-Mode no-cors even with HTML Accept",
			method: http.MethodGet,
			mode:   "no-cors",
			accept: "text/html",
		},
		{
			name:   "Sec-Fetch-Mode cors (XHR/fetch)",
			method: http.MethodGet,
			mode:   "cors",
			accept: "application/json",
		},
		{
			name:   "No Sec-Fetch-Mode with image Accept",
			method: http.MethodGet,
			accept: "image/avif,image/webp,*/*",
		},
		{
			name:   "No Sec-Fetch-Mode and empty Accept",
			method: http.MethodGet,
		},
		{
			name:   "POST request with navigate header",
			method: http.MethodPost,
			mode:   "navigate",
			accept: "text/html",
		},
		{
			name:   "OPTIONS preflight request",
			method: http.MethodOptions,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			h := BlockedHostRedirect(domain)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
			}))

			req := httptest.NewRequest(tc.method, "/pixel.gif?uid=123", nil)
			req.Host = "tracker.example.net"
			if tc.mode != "" {
				req.Header.Set("Sec-Fetch-Mode", tc.mode)
			}
			if tc.dest != "" {
				req.Header.Set("Sec-Fetch-Dest", tc.dest)
			}
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			rr := httptest.NewRecorder()

			h.ServeHTTP(rr, req)

			if called {
				t.Fatal("next handler must not be called for foreign host")
			}
			if rr.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", rr.Code)
			}
			if got := rr.Header().Get("Location"); got != "" {
				t.Fatalf("unexpected Location header %q on 204 response", got)
			}
			if got := rr.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}
