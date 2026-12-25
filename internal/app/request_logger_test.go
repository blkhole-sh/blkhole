package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
)

func TestRedactingLogFormatterRedactsSensitivePathsAndQueryStrings(t *testing.T) {
	var buf bytes.Buffer
	r := chi.NewRouter()
	r.Use(chimw.RequestLogger(&redactingLogFormatter{writer: &buf}))
	r.HandleFunc("/*", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	cases := []struct {
		url    string
		want   string
		forbid []string
	}{
		{
			url:    "https://blkhole.example/i/secretInviteHash?next=/",
			want:   "/i/[REDACTED]",
			forbid: []string{"secretInviteHash", "next="},
		},
		{
			url:    "https://blkhole.example/api/invites/secretInviteHash/begin?foo=bar",
			want:   "/api/invites/[REDACTED]/begin",
			forbid: []string{"secretInviteHash", "foo=bar"},
		},
		{
			url:    "https://blkhole.example/d/secretDownloadTok/qr?dl=1",
			want:   "/d/[REDACTED]/qr",
			forbid: []string{"secretDownloadTok", "dl=1"},
		},
		{
			url:    "https://blkhole.example/api/setup/state?token=leaked",
			want:   "/api/setup/state",
			forbid: []string{"token=leaked"},
		},
		{
			url:    "https://blkhole.example/oauth/authorize?response_type=code&client_id=c1&code=secretCode123&state=secretState456&code_challenge=secretChallenge789&code_challenge_method=S256",
			want:   "/oauth/authorize",
			forbid: []string{"secretCode123", "secretState456", "secretChallenge789", "code_challenge="},
		},
	}

	for _, tc := range cases {
		buf.Reset()
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		line := buf.String()
		if !strings.Contains(line, tc.want) {
			t.Errorf("GET %s log = %q, want substring %q", tc.url, line, tc.want)
		}
		for _, bad := range tc.forbid {
			if strings.Contains(line, bad) {
				t.Errorf("GET %s leaked %q in log line: %q", tc.url, bad, line)
			}
		}
	}
}
