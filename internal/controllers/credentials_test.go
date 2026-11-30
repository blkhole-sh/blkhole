package controllers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/go-chi/jwtauth/v5"
)

// Exercise both HTTP write paths against the production schema; a rejected
// update must leave the credentials for both accounts usable.
func TestAccountCredentials(t *testing.T) {
	conn, err := db.Open(filepath.Join(t.TempDir(), "accounts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := db.Init(conn); err != nil {
		t.Fatal(err)
	}
	users := repos.NewUserRepo(conn)
	crypto := services.NewCryptoService(nil)
	auth := services.NewAuthService(users, repos.NewScheduleRepo(conn), crypto, jwtauth.New("HS256", []byte("test"), nil), repos.NewTwoFactorRepo(conn), []byte("test"))
	controller := NewAuthController(auth, &MockListService{}, true)
	original := checkPasswordPwned
	checkPasswordPwned = func(password string) (bool, error) { return password == "known-breached-password", nil }
	t.Cleanup(func() { checkPasswordPwned = original })

	post := func(handler http.HandlerFunc, body string, want int) *http.Response {
		t.Helper()
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("POST %s: got %d, want %d: %s", body, w.Code, want, w.Body.String())
		}
		return w.Result()
	}
	post(controller.Register, `{"email":"invalid","password":"good-password-A"}`, http.StatusBadRequest)
	post(controller.Register, `{"email":"User <user@example.com>","password":"good-password-A"}`, http.StatusBadRequest)
	post(controller.Register, `{"email":"user@example.com","password":"known-breached-password"}`, http.StatusBadRequest)
	post(controller.Register, `{"email":"  A@Example.com  ","password":"good-password-A"}`, http.StatusOK)
	post(controller.Register, `{"email":"a@example.com","password":"good-password-B"}`, http.StatusConflict)
	post(controller.Register, `{"email":"b@example.com","password":"good-password-B"}`, http.StatusOK)
	b, err := users.FindByEmail("b@example.com")
	if err != nil {
		t.Fatal(err)
	}
	account := NewUserController(users, &MockContentBlocker{}, &MockAuthService{UserFromContextFunc: func(context.Context) (*model.User, error) {
		return users.FindByID(b.ID)
	}}, crypto, true)
	patch := func(body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r := withParam(httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(body)), "id", strconv.Itoa(b.ID))
		account.Update(w, r)
		if w.Code != want {
			t.Fatalf("PATCH %s: got %d, want %d: %s", body, w.Code, want, w.Body.String())
		}
	}
	patch(`{"email":"  A@EXAMPLE.COM  "}`, http.StatusConflict)
	patch(`{"email":""}`, http.StatusBadRequest)
	patch(`{"email":"bad@"}`, http.StatusBadRequest)
	patch(`{"currentPassword":"good-password-B","newPassword":"known-breached-password"}`, http.StatusBadRequest)
	post(controller.Login, `{"email":"a@example.com","password":"good-password-A"}`, http.StatusOK)
	post(controller.Login, `{"email":" B@Example.com ","password":"good-password-B"}`, http.StatusOK)
	patch(`{"email":"  New@Example.com  "}`, http.StatusOK)
	saved, err := users.FindByID(b.ID)
	if err != nil || saved.Email != "new@example.com" {
		t.Fatalf("updated email: user=%v err=%v", saved, err)
	}
	beforeChange := post(controller.Login, `{"email":"NEW@example.com","password":"good-password-B"}`, http.StatusOK)
	refresh := func(login *http.Response, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
		for _, cookie := range login.Cookies() {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		controller.RefreshToken(w, r)
		if w.Code != want {
			t.Fatalf("refresh: got %d, want %d: %s", w.Code, want, w.Body.String())
		}
	}
	refresh(beforeChange, http.StatusOK)
	patch(`{"currentPassword":"good-password-B","newPassword":"fresh-password-B"}`, http.StatusOK)
	refresh(beforeChange, http.StatusUnauthorized)
	afterChange := post(controller.Login, `{"email":"new@example.com","password":"fresh-password-B"}`, http.StatusOK)
	refresh(afterChange, http.StatusOK)
	w := httptest.NewRecorder()
	account.Delete(w, withParam(httptest.NewRequest(http.MethodDelete, "/", nil), "id", strconv.Itoa(b.ID)))
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete: got %d: %s", w.Code, w.Body.String())
	}
	refresh(afterChange, http.StatusUnauthorized)
}
