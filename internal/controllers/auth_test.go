package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
)

// MockAuthService is a mock implementation of AuthService
type MockAuthService struct {
	services.AuthService
	LoginFunc           func(email, password string) (*services.LoginResult, error)
	RegisterFunc        func(email, password, timezone string) (*services.LoginResult, error)
	RefreshTokenFunc    func(refreshToken string) (*services.LoginResult, error)
	UserFromContextFunc func(ctx context.Context) (*model.User, error)
}

func (m *MockAuthService) Login(email, password, code string) (*services.LoginResult, error) {
	if m.LoginFunc != nil {
		return m.LoginFunc(email, password)
	}
	return nil, fmt.Errorf("LoginFunc not implemented")
}

func (m *MockAuthService) Register(email, password, timezone string) (*services.LoginResult, error) {
	if m.RegisterFunc != nil {
		return m.RegisterFunc(email, password, timezone)
	}
	return nil, fmt.Errorf("RegisterFunc not implemented")
}

func (m *MockAuthService) RefreshToken(refreshToken string) (*services.LoginResult, error) {
	if m.RefreshTokenFunc != nil {
		return m.RefreshTokenFunc(refreshToken)
	}
	return nil, fmt.Errorf("RefreshTokenFunc not implemented")
}

func (m *MockAuthService) UserFromContext(ctx context.Context) (*model.User, error) {
	if m.UserFromContextFunc != nil {
		return m.UserFromContextFunc(ctx)
	}
	return nil, fmt.Errorf("UserFromContextFunc not implemented")
}

func TestAuthController_Login(t *testing.T) {
	tests := []struct {
		name           string
		requestBody    any
		mockLogin      func(email, password string) (*services.LoginResult, error)
		expectedStatus int
		expectedBody   string
		checkCookies   bool
	}{
		{
			name: "Success",
			requestBody: map[string]string{
				"email":    "test@example.com",
				"password": "password",
			},
			mockLogin: func(email, password string) (*services.LoginResult, error) {
				return &services.LoginResult{
					User: &model.User{
						ID:    1,
						Name:  "Test User",
						Email: "test@example.com",
					},
					AccessToken:  "access_token",
					RefreshToken: "refresh_token",
				}, nil
			},
			expectedStatus: http.StatusOK,
			expectedBody:   `"email":"test@example.com"`,
			checkCookies:   true,
		},
		{
			name:           "Invalid JSON",
			requestBody:    "invalid-json",
			mockLogin:      nil,
			expectedStatus: http.StatusBadRequest,
			expectedBody:   "Invalid JSON",
			checkCookies:   false,
		},
		{
			name: "Missing Credentials",
			requestBody: map[string]string{
				"email":    "",
				"password": "",
			},
			mockLogin:      nil,
			expectedStatus: http.StatusBadRequest,
			expectedBody:   "Email and password required",
			checkCookies:   false,
		},
		{
			name: "Invalid Credentials",
			requestBody: map[string]string{
				"email":    "test@example.com",
				"password": "wrong",
			},
			mockLogin: func(email, password string) (*services.LoginResult, error) {
				return nil, services.ErrInvalidCredentials
			},
			expectedStatus: http.StatusUnauthorized,
			expectedBody:   "Invalid credentials",
			checkCookies:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockService := &MockAuthService{
				LoginFunc: tt.mockLogin,
			}
			controller := NewAuthController(mockService, &MockListService{}, false)

			var body []byte
			if s, ok := tt.requestBody.(string); ok {
				body = []byte(s)
			} else {
				body, _ = json.Marshal(tt.requestBody)
			}

			req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewBuffer(body))
			w := httptest.NewRecorder()

			controller.Login(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if !strings.Contains(w.Body.String(), tt.expectedBody) {
				t.Errorf("expected body to contain %q, got %q", tt.expectedBody, w.Body.String())
			}

			if tt.checkCookies {
				cookies := w.Result().Cookies()
				foundAccess := false
				foundRefresh := false
				for _, c := range cookies {
					if c.Name == "access_token" && c.Value == "access_token" && c.HttpOnly {
						foundAccess = true
					}
					if c.Name == "refresh_token" && c.Value == "refresh_token" && c.HttpOnly {
						foundRefresh = true
					}
				}
				if !foundAccess || !foundRefresh {
					t.Errorf("expected secure cookies to be set")
				}
			}
		})
	}
}

func TestAuthController_Register(t *testing.T) {
	tests := []struct {
		name           string
		requestBody    any
		mockRegister   func(email, password, timezone string) (*services.LoginResult, error)
		expectedStatus int
		expectedBody   string
		checkCookies   bool
	}{
		{
			name: "Success",
			requestBody: map[string]string{
				"email":    "newuser@example.com",
				"password": "strongpassword123",
			},
			mockRegister: func(email, password, timezone string) (*services.LoginResult, error) {
				return &services.LoginResult{
					User: &model.User{
						ID:    2,
						Name:  "newuser@example.com",
						Email: "newuser@example.com",
					},
					AccessToken:  "new_access_token",
					RefreshToken: "new_refresh_token",
				}, nil
			},
			expectedStatus: http.StatusOK,
			expectedBody:   `"email":"newuser@example.com"`,
			checkCookies:   true,
		},
		{
			name:           "Invalid JSON",
			requestBody:    "invalid-json",
			mockRegister:   nil,
			expectedStatus: http.StatusBadRequest,
			expectedBody:   "Invalid JSON",
			checkCookies:   false,
		},
		{
			name: "Missing Credentials",
			requestBody: map[string]string{
				"email":    "",
				"password": "",
			},
			mockRegister:   nil,
			expectedStatus: http.StatusBadRequest,
			expectedBody:   "Email and password required",
			checkCookies:   false,
		},
		{
			name: "Password Too Short",
			requestBody: map[string]string{
				"email":    "test@example.com",
				"password": "short",
			},
			mockRegister:   nil,
			expectedStatus: http.StatusBadRequest,
			expectedBody:   "Password must be at least 12 characters",
			checkCookies:   false,
		},
		{
			name: "Email Already Registered",
			requestBody: map[string]string{
				"email":    "existing@example.com",
				"password": "password123456",
			},
			mockRegister: func(email, password, timezone string) (*services.LoginResult, error) {
				return nil, repos.ErrEmailTaken
			},
			expectedStatus: http.StatusConflict,
			expectedBody:   "Email already registered",
			checkCookies:   false,
		},
	}

	// Stub the HIBP breach check so tests don't hit the network
	origCheck := checkPasswordPwned
	checkPasswordPwned = func(string) (bool, error) { return false, nil }
	defer func() { checkPasswordPwned = origCheck }()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockService := &MockAuthService{
				RegisterFunc: tt.mockRegister,
			}
			controller := NewAuthController(mockService, &MockListService{}, false)

			var body []byte
			if s, ok := tt.requestBody.(string); ok {
				body = []byte(s)
			} else {
				body, _ = json.Marshal(tt.requestBody)
			}

			req := httptest.NewRequest(http.MethodPost, "/register", bytes.NewBuffer(body))
			w := httptest.NewRecorder()

			controller.Register(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if !strings.Contains(w.Body.String(), tt.expectedBody) {
				t.Errorf("expected body to contain %q, got %q", tt.expectedBody, w.Body.String())
			}

			if tt.checkCookies {
				cookies := w.Result().Cookies()
				foundAccess := false
				foundRefresh := false
				for _, c := range cookies {
					if c.Name == "access_token" && c.Value == "new_access_token" && c.HttpOnly {
						foundAccess = true
					}
					if c.Name == "refresh_token" && c.Value == "new_refresh_token" && c.HttpOnly {
						foundRefresh = true
					}
				}
				if !foundAccess || !foundRefresh {
					t.Errorf("expected secure cookies to be set")
				}
			}
		})
	}
}

func TestAuthController_RefreshToken(t *testing.T) {
	tests := []struct {
		name             string
		cookieValue      string
		mockRefresh      func(refreshToken string) (*services.LoginResult, error)
		expectedStatus   int
		expectedBody     string
		checkCookies     bool
		checkClearCookie bool
	}{
		{
			name:        "Success",
			cookieValue: "valid_refresh_token",
			mockRefresh: func(refreshToken string) (*services.LoginResult, error) {
				return &services.LoginResult{
					User: &model.User{
						ID:    1,
						Name:  "Test User",
						Email: "test@example.com",
					},
					AccessToken:  "new_access_token",
					RefreshToken: "new_refresh_token",
				}, nil
			},
			expectedStatus: http.StatusOK,
			expectedBody:   `"email":"test@example.com"`,
			checkCookies:   true,
		},
		{
			name:           "Missing Cookie",
			cookieValue:    "",
			mockRefresh:    nil,
			expectedStatus: http.StatusUnauthorized,
			expectedBody:   "Refresh token not found",
			checkCookies:   false,
		},
		{
			name:        "Invalid Token",
			cookieValue: "invalid_refresh_token",
			mockRefresh: func(refreshToken string) (*services.LoginResult, error) {
				return nil, fmt.Errorf("invalid refresh token")
			},
			expectedStatus:   http.StatusUnauthorized,
			expectedBody:     "invalid refresh token",
			checkCookies:     false,
			checkClearCookie: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockService := &MockAuthService{
				RefreshTokenFunc: tt.mockRefresh,
			}
			controller := NewAuthController(mockService, &MockListService{}, false)

			req := httptest.NewRequest(http.MethodPost, "/refresh", nil)
			if tt.cookieValue != "" {
				req.AddCookie(&http.Cookie{Name: "refresh_token", Value: tt.cookieValue})
			}
			w := httptest.NewRecorder()

			controller.RefreshToken(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if !strings.Contains(w.Body.String(), tt.expectedBody) {
				t.Errorf("expected body to contain %q, got %q", tt.expectedBody, w.Body.String())
			}

			if tt.checkCookies {
				cookies := w.Result().Cookies()
				foundAccess := false
				foundRefresh := false
				for _, c := range cookies {
					if c.Name == "access_token" && c.Value == "new_access_token" {
						foundAccess = true
					}
					if c.Name == "refresh_token" && c.Value == "new_refresh_token" {
						foundRefresh = true
					}
				}
				if !foundAccess || !foundRefresh {
					t.Errorf("expected new cookies to be set")
				}
			}

			if tt.checkClearCookie {
				cookies := w.Result().Cookies()
				cleared := false
				for _, c := range cookies {
					if c.Name == "access_token" && c.Value == "" && c.Expires.Before(time.Now()) {
						cleared = true
					}
				}
				if !cleared {
					t.Errorf("expected cookies to be cleared")
				}
			}
		})
	}
}

func TestAuthController_Logout(t *testing.T) {
	controller := NewAuthController(&MockAuthService{}, &MockListService{}, false)

	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	w := httptest.NewRecorder()

	controller.Logout(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, w.Code)
	}

	cookies := w.Result().Cookies()
	clearedAccess := false
	clearedRefresh := false

	for _, c := range cookies {
		if c.Name == "access_token" && c.Value == "" && c.Expires.Unix() == 0 {
			clearedAccess = true
		}
		if c.Name == "refresh_token" && c.Value == "" && c.Expires.Unix() == 0 {
			clearedRefresh = true
		}
	}

	if !clearedAccess || !clearedRefresh {
		t.Errorf("expected cookies to be cleared (expired)")
	}
}

func TestAuthController_GetCurrentUser(t *testing.T) {
	tests := []struct {
		name           string
		mockUser       func(ctx context.Context) (*model.User, error)
		expectedStatus int
		expectedBody   string
	}{
		{
			name: "Success",
			mockUser: func(ctx context.Context) (*model.User, error) {
				return &model.User{
					ID:    1,
					Name:  "Test User",
					Email: "test@example.com",
				}, nil
			},
			expectedStatus: http.StatusOK,
			expectedBody:   `"email":"test@example.com"`,
		},
		{
			name: "Unauthorized",
			mockUser: func(ctx context.Context) (*model.User, error) {
				return nil, fmt.Errorf("unauthorized")
			},
			expectedStatus: http.StatusUnauthorized,
			expectedBody:   "Unauthorized",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockService := &MockAuthService{
				UserFromContextFunc: tt.mockUser,
			}
			controller := NewAuthController(mockService, &MockListService{}, false)

			req := httptest.NewRequest(http.MethodGet, "/me", nil)
			w := httptest.NewRecorder()

			controller.GetCurrentUser(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if !strings.Contains(w.Body.String(), tt.expectedBody) {
				t.Errorf("expected body to contain %q, got %q", tt.expectedBody, w.Body.String())
			}
		})
	}
}
