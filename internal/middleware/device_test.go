package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeviceHashFromHost(t *testing.T) {
	domain := "ExAmPlE.com."
	handler := DeviceHashFromHost(domain)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hash, _ := r.Context().Value(DeviceKey).(string)
		w.Header().Set("X-Device-Hash", hash)
		w.WriteHeader(http.StatusOK)
	}))

	tests := []struct {
		name           string
		host           string
		expectedStatus int
		expectedHash   string
	}{
		{
			name:           "Exact domain match sets empty hash",
			host:           "example.com",
			expectedStatus: http.StatusOK,
			expectedHash:   "",
		},
		{
			name:           "Subdomain extracts hash",
			host:           "abc123.example.com",
			expectedStatus: http.StatusOK,
			expectedHash:   "abc123",
		},
		{
			name:           "Host with port strips port before matching",
			host:           "abc123.example.com:8080",
			expectedStatus: http.StatusOK,
			expectedHash:   "abc123",
		},
		{
			name:           "Exact domain with port returns empty hash",
			host:           "example.com:443",
			expectedStatus: http.StatusOK,
			expectedHash:   "",
		},
		{
			name:           "Uppercase absolute host with port",
			host:           "ABC123.EXAMPLE.COM.:443",
			expectedStatus: http.StatusOK,
			expectedHash:   "abc123",
		},
		{
			name:           "Unrelated host returns 403",
			host:           "other.com",
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "Partial suffix mismatch returns 403",
			host:           "notexample.com",
			expectedStatus: http.StatusForbidden,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Host = tt.host
			rr := httptest.NewRecorder()

			handler.ServeHTTP(rr, req)

			if rr.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, rr.Code)
			}
			if tt.expectedStatus == http.StatusOK {
				if got := rr.Header().Get("X-Device-Hash"); got != tt.expectedHash {
					t.Errorf("expected device hash %q, got %q", tt.expectedHash, got)
				}
			}
		})
	}
}

func TestDeviceHashFromHostIPv6(t *testing.T) {
	handler := DeviceHashFromHost("::1")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Context().Value(DeviceKey); got != "" {
			t.Errorf("hash = %v; want empty", got)
		}
	}))
	for _, tc := range []struct {
		host   string
		status int
	}{
		{"[::1]:443", http.StatusOK}, {"[::1]", http.StatusOK}, {"[::2]:443", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = tc.host
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != tc.status {
			t.Errorf("host %q: got %d; want %d", tc.host, rr.Code, tc.status)
		}
	}
}
