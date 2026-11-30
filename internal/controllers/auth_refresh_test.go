package controllers

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	schema "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/go-chi/jwtauth/v5"
)

func setupSessionTest(t *testing.T) (services.AuthService, repos.UserRepo, *jwtauth.JWTAuth) {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}
	secret := []byte("test-secret")
	users := repos.NewUserRepo(db)
	tokens := jwtauth.New("HS256", secret, nil)
	return services.NewAuthService(users, repos.NewScheduleRepo(db), services.NewCryptoService(secret), tokens, repos.NewTwoFactorRepo(db), secret), users, tokens
}

func TestAuthController_ExpiredRefreshCookie(t *testing.T) {
	auth, _, _ := setupSessionTest(t)
	controller := NewAuthController(auth, nil, false)

	synctest.Test(t, func(t *testing.T) {
		login, err := auth.Register("test@example.com", "my test password", "")
		if err != nil {
			t.Fatal(err)
		}
		refresh := func() int {
			req := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
			req.AddCookie(&http.Cookie{Name: "refresh_token", Value: login.RefreshToken})
			w := httptest.NewRecorder()
			controller.RefreshToken(w, req)
			return w.Code
		}
		if got := refresh(); got != http.StatusOK {
			t.Fatalf("fresh cookie: got %d, want 200", got)
		}
		time.Sleep(services.RefreshTokenExpiry + time.Second)
		if got := refresh(); got != http.StatusUnauthorized {
			t.Fatalf("expired cookie: got %d, want 401", got)
		}
	})
}

func TestAuthController_AccessCookieAfterPasswordChange(t *testing.T) {
	auth, users, tokens := setupSessionTest(t)
	controller := NewAuthController(auth, nil, false)
	me := middleware.CookieAuthenticator(tokens)(http.HandlerFunc(controller.GetCurrentUser))
	checkMe := func(token string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		req.AddCookie(&http.Cookie{Name: "access_token", Value: token})
		w := httptest.NewRecorder()
		me.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("GET /api/auth/me: got %d, want %d", w.Code, want)
		}
	}
	login, err := auth.Register("test@example.com", "my old password", "")
	if err != nil {
		t.Fatal(err)
	}
	checkMe(login.AccessToken, http.StatusOK)
	_, legacy, err := tokens.Encode(map[string]any{
		"sub": strconv.Itoa(login.User.ID), "type": "access", "exp": time.Now().Add(services.TokenExpiry).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	checkMe(legacy, http.StatusUnauthorized)

	login.User.PasswordHash, err = services.NewCryptoService(nil).HashPassword("my new password")
	if err != nil {
		t.Fatal(err)
	}
	if err := users.Update(login.User.ID, login.User); err != nil {
		t.Fatal(err)
	}
	checkMe(login.AccessToken, http.StatusUnauthorized)
	fresh, err := auth.Login(login.User.Email, "my new password", "")
	if err != nil {
		t.Fatal(err)
	}
	checkMe(fresh.AccessToken, http.StatusOK)
}
