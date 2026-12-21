package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
)

func TestSessionMiddleware(t *testing.T) {
	paths, err := store.ResolvePaths(t.TempDir(), "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(paths, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := st.CreateInvite(store.InviteNew, "ari", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CompleteInviteRegistration(inv.Hash, "ari", "", config.PasskeyRecord{
		ID: "cred1", Name: "Test", PublicKey: "pk1",
	}); err != nil {
		t.Fatal(err)
	}

	key := make([]byte, 32)
	auth, err := services.NewAuthService(st, services.AuthConfig{
		Domain:     "localhost",
		Port:       "3000",
		SessionKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}

	protected := SessionMiddleware(auth)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := SessionUsername(r.Context())
		if !ok {
			t.Fatal("expected session username in context")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(u))
	}))

	// Unauthenticated request receives 401.
	unauthRec := httptest.NewRecorder()
	protected.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", unauthRec.Code)
	}

	// Valid signed session cookie passes through with username in context.
	cookieRec := httptest.NewRecorder()
	if err := auth.SetSessionCookie(cookieRec, "ari"); err != nil {
		t.Fatal(err)
	}
	cookie := cookieRec.Result().Cookies()[0]

	okReq := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	okReq.AddCookie(cookie)
	okRec := httptest.NewRecorder()
	protected.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK || okRec.Body.String() != "ari" {
		t.Fatalf("authenticated response = (%d, %q), want (200, ari)", okRec.Code, okRec.Body.String())
	}

	// Tampered cookie receives 401.
	badReq := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	badReq.AddCookie(&http.Cookie{Name: services.SessionCookieName, Value: cookie.Value + "x"})
	badRec := httptest.NewRecorder()
	protected.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered status = %d, want 401", badRec.Code)
	}
}
