package controllers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/go-chi/chi/v5"
)

// MockAuthService
type mockUserAuthService struct {
	user *model.User
	err  error
}

func (m *mockUserAuthService) Login(email, password string) (*services.LoginResult, error) {
	return nil, nil
}
func (m *mockUserAuthService) RefreshToken(refreshToken string) (*services.LoginResult, error) {
	return nil, nil
}

func (m *mockUserAuthService) Register(email, password, timezone string) (*services.LoginResult, error) {
	return nil, nil
}
func (m *mockUserAuthService) UserFromContext(ctx context.Context) (*model.User, error) {
	return m.user, m.err
}

// MockUserRepo
type mockUserRepo struct {
	findByIdUser *model.User
	findByIdErr  error
}

func (m *mockUserRepo) Create(u *model.User) error                    { return nil }
func (m *mockUserRepo) Update(id int, u *model.User) error            { return nil }
func (m *mockUserRepo) Delete(id int) error                           { return nil }
func (m *mockUserRepo) LoadDeviceIDs(id int) ([]int, error)           { return nil, nil }
func (m *mockUserRepo) LoadListIDs(id int) ([]int, error)             { return nil, nil }
func (m *mockUserRepo) LoadScheduleIDs(id int) ([]int, error)         { return nil, nil }
func (m *mockUserRepo) LoadRelations(u *model.User) error             { return nil }
func (m *mockUserRepo) FindByEmail(email string) (*model.User, error) { return nil, nil }
func (m *mockUserRepo) FindAllIDs() ([]int, error)                    { return []int{}, nil }
func (m *mockUserRepo) FindByID(id int) (*model.User, error) {
	return m.findByIdUser, m.findByIdErr
}

// MockCryptoService
type mockCryptoService struct{}

func (m *mockCryptoService) HashPassword(password string) (string, error)       { return "", nil }
func (m *mockCryptoService) VerifyPassword(password, hash string) (bool, error) { return true, nil }
func (m *mockCryptoService) RandomHash() (string, error)                        { return "", nil }

func TestUserController_FindByID_IDOR(t *testing.T) {
	mockAuth := &mockUserAuthService{
		user: &model.User{ID: 1},
	}
	mockUserRepo := &mockUserRepo{
		findByIdUser: &model.User{ID: 2},
	}
	mockCrypto := &mockCryptoService{}

	uc := NewUserController(mockUserRepo, &MockContentBlocker{}, mockAuth, mockCrypto, true)

	r := httptest.NewRequest("GET", "/users/2", nil)
	w := httptest.NewRecorder()

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "2")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))

	uc.FindByID(w, r)

	if w.Code != http.StatusForbidden {
		t.Errorf("Expected status Forbidden (403), got %d", w.Code)
	}
}

func TestUserController_FindByID_Success(t *testing.T) {
	mockAuth := &mockUserAuthService{
		user: &model.User{ID: 1},
	}
	mockUserRepo := &mockUserRepo{
		findByIdUser: &model.User{ID: 1},
	}
	mockCrypto := &mockCryptoService{}

	uc := NewUserController(mockUserRepo, &MockContentBlocker{}, mockAuth, mockCrypto, true)

	r := httptest.NewRequest("GET", "/users/1", nil)
	w := httptest.NewRecorder()

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "1")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))

	uc.FindByID(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status OK (200), got %d", w.Code)
	}
}

func TestUserController_Update_IDOR(t *testing.T) {
	mockAuth := &mockUserAuthService{
		user: &model.User{ID: 1},
	}
	mockUserRepo := &mockUserRepo{}
	mockCrypto := &mockCryptoService{}

	uc := NewUserController(mockUserRepo, &MockContentBlocker{}, mockAuth, mockCrypto, true)

	r := httptest.NewRequest("PATCH", "/users/2", strings.NewReader(`{"name":"New Name"}`))
	w := httptest.NewRecorder()

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "2")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))

	uc.Update(w, r)

	if w.Code != http.StatusForbidden {
		t.Errorf("Expected status Forbidden (403), got %d", w.Code)
	}
}

func TestUserController_Delete_IDOR(t *testing.T) {
	mockAuth := &mockUserAuthService{
		user: &model.User{ID: 1},
	}
	mockUserRepo := &mockUserRepo{}
	mockCrypto := &mockCryptoService{}

	uc := NewUserController(mockUserRepo, &MockContentBlocker{}, mockAuth, mockCrypto, true)

	r := httptest.NewRequest("DELETE", "/users/2", nil)
	w := httptest.NewRecorder()

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "2")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))

	uc.Delete(w, r)

	if w.Code != http.StatusForbidden {
		t.Errorf("Expected status Forbidden (403), got %d", w.Code)
	}
}

func TestUserController_Update_Success(t *testing.T) {
	mockAuth := &mockUserAuthService{
		user: &model.User{ID: 1},
	}
	mockUserRepo := &mockUserRepo{}
	mockCrypto := &mockCryptoService{}

	uc := NewUserController(mockUserRepo, &MockContentBlocker{}, mockAuth, mockCrypto, true)

	r := httptest.NewRequest("PATCH", "/users/1", strings.NewReader(`{"name":"New Name"}`))
	w := httptest.NewRecorder()

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "1")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))

	uc.Update(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status OK (200), got %d", w.Code)
	}
}

func TestUserController_Update_PasswordTooShort(t *testing.T) {
	mockAuth := &mockUserAuthService{
		user: &model.User{ID: 1},
	}
	mockUserRepo := &mockUserRepo{}
	mockCrypto := &mockCryptoService{}

	uc := NewUserController(mockUserRepo, &MockContentBlocker{}, mockAuth, mockCrypto, true)

	r := httptest.NewRequest("PATCH", "/users/1", strings.NewReader(`{"currentPassword":"oldpassword12","newPassword":"short"}`))
	w := httptest.NewRecorder()

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "1")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))

	uc.Update(w, r)

	if w.Code != http.StatusBadRequest {
		t.Errorf("Expected status Bad Request (400), got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "Password must be at least 12 characters") {
		t.Errorf("Expected length error message, got %q", w.Body.String())
	}
}

func TestUserController_Delete_Success(t *testing.T) {
	mockAuth := &mockUserAuthService{
		user: &model.User{ID: 1},
	}
	mockUserRepo := &mockUserRepo{}
	mockCrypto := &mockCryptoService{}

	uc := NewUserController(mockUserRepo, &MockContentBlocker{}, mockAuth, mockCrypto, true)

	r := httptest.NewRequest("DELETE", "/users/1", nil)
	w := httptest.NewRecorder()

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "1")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))

	uc.Delete(w, r)

	if w.Code != http.StatusNoContent {
		t.Errorf("Expected status No Content (204), got %d", w.Code)
	}
	assertAuthCookiesCleared(t, w)
}

type failingReloadBlocker struct{ MockContentBlocker }

func (*failingReloadBlocker) Reload() error { return services.ErrDNSReloadPending }

func TestUserController_DeleteClearsCookiesOnReloadFailure(t *testing.T) {
	uc := NewUserController(&mockUserRepo{}, &failingReloadBlocker{}, mockAuth(1), &mockCryptoService{}, true)
	w := httptest.NewRecorder()
	uc.Delete(w, withParam(httptest.NewRequest(http.MethodDelete, "/users/1", nil), "id", "1"))
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), "DNS refresh pending") {
		t.Fatalf("committed delete: got %d %s, want 202 with DNS refresh status", w.Code, w.Body.String())
	}
	assertAuthCookiesCleared(t, w)
}

func assertAuthCookiesCleared(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	cleared := map[string]bool{}
	for _, c := range w.Result().Cookies() {
		cleared[c.Name] = c.Value == "" && c.Path == "/" && c.HttpOnly && c.Secure && c.SameSite == http.SameSiteLaxMode && !c.Expires.IsZero() && c.Expires.Before(time.Now())
	}
	if !cleared["access_token"] || !cleared["refresh_token"] {
		t.Errorf("expected both auth cookies to be cleared, got %v", w.Header().Values("Set-Cookie"))
	}
}

func TestAccountTimezone(t *testing.T) {
	auth, users, tokens := setupSessionTest(t)
	registration := NewAuthController(auth, &MockListService{}, false)
	original := checkPasswordPwned
	checkPasswordPwned = func(string) (bool, error) { return false, nil }
	t.Cleanup(func() { checkPasswordPwned = original })

	var cookies []*http.Cookie
	request := func(method string, handler http.Handler, body string, status int, timezone string) *http.Response {
		t.Helper()
		r := withParam(httptest.NewRequest(method, "/", strings.NewReader(body)), "id", "1")
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status || (timezone != "" && !strings.Contains(w.Body.String(), `"timezone":"`+timezone+`"`)) {
			t.Fatalf("%s %s: got %d %s; want %d, timezone %q", method, body, w.Code, w.Body.String(), status, timezone)
		}
		return w.Result()
	}
	register := http.HandlerFunc(registration.Register)
	const credentials = `{"email":"owner@example.test","password":"good-password-A"`
	request("POST", register, credentials+`,"timezone":"Local"}`, http.StatusBadRequest, "")
	cookies = request("POST", register, credentials+`,"timezone":"Asia/Kathmandu"}`, http.StatusOK, "Asia/Kathmandu").Cookies()
	request("POST", register, `{"email":"default@example.test","password":"good-password-B"}`, http.StatusOK, "UTC")

	authenticated := middleware.CookieAuthenticator(tokens)
	account := NewUserController(users, &MockContentBlocker{}, auth, nil, false)
	update := authenticated(http.HandlerFunc(account.Update))
	request("PATCH", update, `{"timezone":"America/New_York"}`, http.StatusOK, "America/New_York")
	request("PATCH", update, `{"name":"renamed"}`, http.StatusOK, "America/New_York")
	request("PATCH", update, `{"timezone":"Invalid/Timezone"}`, http.StatusBadRequest, "")
	request("PATCH", update, `{"timezone":""}`, http.StatusBadRequest, "")
	request("GET", authenticated(http.HandlerFunc(registration.GetCurrentUser)), "", http.StatusOK, "America/New_York")

	// DNS refresh is needed only for changed timezones; even on pending publication the change is durable.
	account = NewUserController(users, &failingReloadBlocker{}, auth, nil, false)
	update = authenticated(http.HandlerFunc(account.Update))
	request("PATCH", update, `{"timezone":"America/New_York"}`, http.StatusOK, "America/New_York")
	request("PATCH", update, `{"timezone":"Europe/Berlin"}`, http.StatusAccepted, "Europe/Berlin")
	request("GET", authenticated(http.HandlerFunc(account.FindByID)), "", http.StatusOK, "Europe/Berlin")
}
