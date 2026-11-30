package services

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/go-chi/jwtauth/v5"
)

func TestAuthService_Register(t *testing.T) {
	// Setup
	db := setupTestDB(t)
	defer db.Close()

	userRepo := repos.NewUserRepo(db)
	scheduleRepo := repos.NewScheduleRepo(db)
	cryptoService := NewCryptoService([]byte("secret"))
	tokenAuth := jwtauth.New("HS256", []byte("secret"), nil)
	authService := NewAuthService(userRepo, scheduleRepo, cryptoService, tokenAuth, repos.NewTwoFactorRepo(db), []byte("secret"))

	// Test Case 1: Successful Registration
	email := "test@example.com"
	password := "password123"

	result, err := authService.Register(email, password, "Asia/Kathmandu")
	if err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	if result.User.Email != email {
		t.Errorf("Expected email %s, got %s", email, result.User.Email)
	}
	if result.AccessToken == "" {
		t.Error("Access token is empty")
	}
	if result.RefreshToken == "" {
		t.Error("Refresh token is empty")
	}

	// Verify user in DB
	user, err := userRepo.FindByEmail(email)
	if err != nil {
		t.Fatalf("User not found in DB: %v", err)
	}
	if user.Timezone != "Asia/Kathmandu" || result.User.Timezone != user.Timezone {
		t.Errorf("registered timezone = %q, stored timezone = %q", result.User.Timezone, user.Timezone)
	}
	if user.Email != email {
		t.Errorf("Expected DB email %s, got %s", email, user.Email)
	}

	// Test Case 2: Duplicate Email
	_, err = authService.Register(email, "newpassword", "")
	if !errors.Is(err, repos.ErrEmailTaken) {
		t.Errorf("duplicate registration: got %v, want ErrEmailTaken", err)
	}
}

func TestAuthService_Login(t *testing.T) {
	// Setup
	db := setupTestDB(t)
	defer db.Close()

	userRepo := repos.NewUserRepo(db)
	scheduleRepo := repos.NewScheduleRepo(db)
	cryptoService := NewCryptoService([]byte("secret"))
	tokenAuth := jwtauth.New("HS256", []byte("secret"), nil)
	authService := NewAuthService(userRepo, scheduleRepo, cryptoService, tokenAuth, repos.NewTwoFactorRepo(db), []byte("secret"))

	// Create user
	email := "login@example.com"
	password := "password123"
	_, err := authService.Register(email, password, "")
	if err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	// Test Case 1: Successful Login
	result, err := authService.Login(email, password, "")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	if result.User.Email != email {
		t.Errorf("Expected email %s, got %s", email, result.User.Email)
	}

	// Test Case 2: Wrong Password
	_, err = authService.Login(email, "wrongpassword", "")
	if err == nil {
		t.Error("Expected error for wrong password, got nil")
	}

	// Test Case 3: Non-existent User
	_, err = authService.Login("nonexistent@example.com", password, "")
	if err == nil {
		t.Error("Expected error for non-existent user, got nil")
	}
}

func TestAuthService_RefreshCredentials(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	users := repos.NewUserRepo(db)
	secret := []byte("test-secret")
	crypto := NewCryptoService(secret)
	tokens := jwtauth.New("HS256", secret, nil)
	auth := NewAuthService(users, repos.NewScheduleRepo(db), crypto, tokens, repos.NewTwoFactorRepo(db), secret)
	login, err := auth.Register("refresh@example.com", "my old password", "")
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := auth.RefreshToken(login.RefreshToken)
	if err != nil {
		t.Fatalf("refresh before password change: %v", err)
	}
	expires := time.Now().Add(RefreshTokenExpiry).Unix()
	version := credentialVersion(login.User)
	for name, claims := range map[string]map[string]any{
		"legacy":            {"exp": expires},
		"no expiration":     {"credential_version": version},
		"future not-before": {"credential_version": version, "exp": expires, "nbf": time.Now().Add(time.Hour).Unix()},
	} {
		claims["sub"], claims["type"] = strconv.Itoa(login.User.ID), "refresh"
		_, token, err := tokens.Encode(claims)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := auth.RefreshToken(token); err == nil {
			t.Errorf("accepted %s token", name)
		}
	}

	login.User.PasswordHash, err = crypto.HashPassword("my new password")
	if err != nil {
		t.Fatal(err)
	}
	if err := users.Update(login.User.ID, login.User); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{login.RefreshToken, refreshed.RefreshToken} {
		if _, err := auth.RefreshToken(token); err == nil {
			t.Error("accepted refresh token issued before password change")
		}
	}
	fresh, err := auth.Login(login.User.Email, "my new password", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.RefreshToken(fresh.RefreshToken); err != nil {
		t.Fatalf("refresh after new login: %v", err)
	}
}
