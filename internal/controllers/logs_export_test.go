package controllers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/querylog"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/parquet-go/parquet-go"
)

func TestLogsExportControllerSessionAndBearerAuth(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	paths, err := store.ResolvePaths(t.TempDir(), "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(paths, store.Options{Now: clock})
	if err != nil {
		t.Fatal(err)
	}

	// Register two users ("ari" and "bob") to verify auth and tenant isolation.
	invAri, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	_, ariToken, err := st.CompleteInviteRegistration(invAri.Hash, "ari", "", config.PasskeyRecord{
		ID: "cred-ari", Name: "Mac", PublicKey: "pk-ari",
	})
	if err != nil {
		t.Fatal(err)
	}
	invBob, _ := st.CreateInvite(store.InviteNew, "bob", time.Hour)
	if _, _, err := st.CompleteInviteRegistration(invBob.Hash, "bob", "", config.PasskeyRecord{
		ID: "cred-bob", Name: "Mac", PublicKey: "pk-bob",
	}); err != nil {
		t.Fatal(err)
	}

	auth, err := services.NewAuthService(st, services.AuthConfig{
		Domain:     "blkhole.example",
		SessionKey: bytes.Repeat([]byte{0x55}, 32),
		Now:        clock,
	})
	if err != nil {
		t.Fatal(err)
	}

	ql := querylog.NewEngine(querylog.Options{
		LogsDir:    paths.LogsDir,
		UserExists: st.UserExists,
		Now:        clock,
	})

	// Seed logs on 2026-12-20 and 2026-12-21 for ari, plus a log for bob.
	now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ql.Enqueue("ari", 0, "macbook", "old.example", true, "ads", "baseline", "old.example")
	ql.Enqueue("bob", 0, "linux", "bob-secret.example", false, "", "", "")
	if err := ql.FlushAll(); err != nil {
		t.Fatal(err)
	}
	now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	ql.Enqueue("ari", 0, "iphone", "today.example", false, "", "", "")

	ctrl := NewLogsExportController(ql)
	r := chi.NewRouter()
	r.With(middleware.JSONMiddleware, middleware.SessionOrMCPAuthMiddleware(auth, st)).Get("/api/logs/export", ctrl.Export)

	// 1. Unauthenticated request returns 401.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://blkhole.example/api/logs/export", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}

	// 2. Invalid Bearer token returns 401.
	badBearerReq := httptest.NewRequest(http.MethodGet, "https://blkhole.example/api/logs/export", nil)
	badBearerReq.Header.Set("Authorization", "Bearer blk_invalid")
	badBearerRec := httptest.NewRecorder()
	r.ServeHTTP(badBearerRec, badBearerReq)
	if badBearerRec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid bearer status = %d, want 401", badBearerRec.Code)
	}

	// 3. Valid MCP Bearer token exports only ari's logs as valid Parquet.
	bearerReq := httptest.NewRequest(http.MethodGet, "https://blkhole.example/api/logs/export", nil)
	bearerReq.Header.Set("Authorization", "Bearer "+ariToken)
	bearerRec := httptest.NewRecorder()
	r.ServeHTTP(bearerRec, bearerReq)
	if bearerRec.Code != http.StatusOK {
		t.Fatalf("bearer export status = %d body=%s", bearerRec.Code, bearerRec.Body.String())
	}
	if got := bearerRec.Header().Get("Content-Type"); got != "application/vnd.apache.parquet" {
		t.Fatalf("Content-Type = %q, want application/vnd.apache.parquet", got)
	}
	if got := bearerRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	rows := decodeExportedParquet(t, bearerRec.Body.Bytes())
	if len(rows) != 2 {
		t.Fatalf("bearer exported rows = %d, want 2: %+v", len(rows), rows)
	}
	for _, row := range rows {
		if row.Domain == "bob-secret.example" {
			t.Fatal("ari export leaked bob's query logs")
		}
	}

	// 4. Valid session cookie + ?from=2026-12-21&to=2026-12-21 exports only today's row.
	cookieRec := httptest.NewRecorder()
	if err := auth.SetSessionCookie(cookieRec, "ari"); err != nil {
		t.Fatal(err)
	}
	sessionCookie := cookieRec.Result().Cookies()[0]

	rangeReq := httptest.NewRequest(http.MethodGet, "https://blkhole.example/api/logs/export?from=2026-12-21&to=2026-12-21", nil)
	rangeReq.AddCookie(sessionCookie)
	rangeRec := httptest.NewRecorder()
	r.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusOK {
		t.Fatalf("session range export status = %d body=%s", rangeRec.Code, rangeRec.Body.String())
	}
	rangedRows := decodeExportedParquet(t, rangeRec.Body.Bytes())
	if len(rangedRows) != 1 || rangedRows[0].Domain != "today.example" {
		t.Fatalf("unexpected ranged rows: %+v", rangedRows)
	}

	// 5. Invalid date range returns 400.
	badRangeReq := httptest.NewRequest(http.MethodGet, "https://blkhole.example/api/logs/export?from=2026-12-22&to=2026-12-20", nil)
	badRangeReq.AddCookie(sessionCookie)
	badRangeRec := httptest.NewRecorder()
	r.ServeHTTP(badRangeRec, badRangeReq)
	if badRangeRec.Code != http.StatusBadRequest {
		t.Fatalf("inverted range status = %d, want 400", badRangeRec.Code)
	}
}

func decodeExportedParquet(t *testing.T, data []byte) []querylog.Entry {
	t.Helper()
	reader := parquet.NewGenericReader[querylog.Entry](bytes.NewReader(data))
	defer func() { _ = reader.Close() }()
	buf := make([]querylog.Entry, 64)
	n, _ := reader.Read(buf)
	return buf[:n]
}
