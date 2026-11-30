package services

import (
	"context"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"

	"github.com/go-chi/jwtauth/v5"
)

const (
	TokenExpiry            = 1 * time.Hour      // Short-lived access token
	RefreshTokenExpiry     = 7 * 24 * time.Hour // 7 days refresh token
	credentialVersionClaim = "credential_version"
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrFactorRequired     = errors.New("two-factor code required")
)

// LoginResult contains successful login response data
type LoginResult struct {
	User         *model.User `json:"user"`
	AccessToken  string      `json:"-"` // Hidden from JSON, set as HttpOnly cookie
	RefreshToken string      `json:"-"` // Hidden from JSON, set as HttpOnly cookie
}

// AuthService defines the interface for authentication operations
type AuthService interface {
	Login(email, password, code string) (*LoginResult, error)
	Register(email, password, timezone string) (*LoginResult, error)
	StartTwoFactor(user *model.User, password string) (*FactorSetup, error)
	ConfirmTwoFactor(user *model.User, code string) ([]string, error)
	DisableTwoFactor(user *model.User, password, code string) error
	RefreshToken(refreshToken string) (*LoginResult, error)
	UserFromContext(ctx context.Context) (*model.User, error)
}

// authService implements the AuthService interface
type authService struct {
	userRepo      repos.UserRepo
	scheduleRepo  repos.ScheduleRepo
	cryptoService CryptoService
	tokenAuth     *jwtauth.JWTAuth
	factors       repos.TwoFactorRepo
	factorCipher  cipher.AEAD
}

// NewAuthService creates a new authentication service
func NewAuthService(userRepo repos.UserRepo, scheduleRepo repos.ScheduleRepo, cryptoService CryptoService, tokenAuth *jwtauth.JWTAuth, factors repos.TwoFactorRepo, instanceSecret []byte) AuthService {
	return &authService{
		userRepo:      userRepo,
		factors:       factors,
		factorCipher:  totpCipher(instanceSecret),
		scheduleRepo:  scheduleRepo,
		cryptoService: cryptoService,
		tokenAuth:     tokenAuth,
	}
}

// Login authenticates user credentials and returns tokens
func (as *authService) Login(email, password, code string) (*LoginResult, error) {
	user, err := as.userRepo.FindByEmail(email)
	if err != nil || !as.passwordMatches(user, password) {
		return nil, ErrInvalidCredentials
	}
	if user.TwoFactorEnabled {
		if code == "" {
			return nil, ErrFactorRequired
		}
		if err := as.verifyFactor(user, repos.FactorLogin, code, nil); err != nil {
			return nil, err
		}
	}

	return as.generateTokens(user)
}

// Register creates a new user and returns tokens
func (as *authService) Register(email, password, timezone string) (*LoginResult, error) {
	// Check if user already exists
	existingUser, err := as.userRepo.FindByEmail(email)
	if err == nil && existingUser != nil {
		return nil, repos.ErrEmailTaken
	}

	// Hash password
	passwordHash, err := as.cryptoService.HashPassword(password)
	if err != nil {
		return nil, fmt.Errorf("failed to hash password: %w", err)
	}

	// Create user
	user := &model.User{
		Name:         email, // Use email as name initially
		Email:        email,
		PasswordHash: passwordHash,
		Timezone:     timezone,
	}

	if err := as.userRepo.Create(user); err != nil {
		return nil, fmt.Errorf("failed to create user: %w", err)
	}

	if err := as.scheduleRepo.SeedDefaults(user.ID); err != nil {
		return nil, fmt.Errorf("failed to seed default schedule: %w", err)
	}

	return as.generateTokens(user)
}

// Bind both tokens to the password and second-factor enrollment generation,
// without exposing the stored password verifier in a readable JWT claim.
func credentialVersion(user *model.User) string {
	// Preserve sessions for accounts that have never enabled the second factor.
	passwordHash := user.PasswordHash
	if user.TwoFactorVersion != 0 {
		passwordHash += "\x00" + strconv.FormatInt(user.TwoFactorVersion, 10)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(passwordHash)))
}

// generateTokens creates access and refresh tokens for a user
func (as *authService) generateTokens(user *model.User) (*LoginResult, error) {
	version := credentialVersion(user)

	// Create access token (short-lived)
	accessClaims := map[string]any{
		"sub":                  fmt.Sprintf("%d", user.ID),
		"email":                user.Email,
		"type":                 "access",
		credentialVersionClaim: version,
		"exp":                  time.Now().Add(TokenExpiry).Unix(),
		"iat":                  time.Now().Unix(),
	}

	_, accessToken, err := as.tokenAuth.Encode(accessClaims)
	if err != nil {
		return nil, fmt.Errorf("failed to create access token: %w", err)
	}

	// Create refresh token (long-lived)
	refreshClaims := map[string]any{
		"sub":                  fmt.Sprintf("%d", user.ID),
		"type":                 "refresh",
		credentialVersionClaim: version,
		"exp":                  time.Now().Add(RefreshTokenExpiry).Unix(),
		"iat":                  time.Now().Unix(),
	}

	_, refreshToken, err := as.tokenAuth.Encode(refreshClaims)
	if err != nil {
		return nil, fmt.Errorf("failed to create refresh token: %w", err)
	}

	return &LoginResult{
		User:         user,
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
	}, nil
}

// RefreshToken creates new tokens using a valid refresh token
func (as *authService) RefreshToken(refreshToken string) (*LoginResult, error) {
	token, err := jwtauth.VerifyToken(as.tokenAuth, refreshToken)
	if err != nil || !token.Has("exp") {
		return nil, fmt.Errorf("invalid refresh token")
	}

	// Verify it's a refresh token
	var tokenType string
	if err := token.Get("type", &tokenType); err != nil || tokenType != "refresh" {
		return nil, fmt.Errorf("invalid token type")
	}

	sub, ok := token.Subject()
	if !ok {
		return nil, fmt.Errorf("invalid token subject")
	}
	userID, err := strconv.Atoi(sub)
	if err != nil {
		return nil, fmt.Errorf("invalid token subject")
	}

	user, err := as.userRepo.FindByID(userID)
	if err != nil {
		return nil, fmt.Errorf("user not found: %w", err)
	}
	var version string
	if err := token.Get(credentialVersionClaim, &version); err != nil || version != credentialVersion(user) {
		return nil, fmt.Errorf("invalid refresh token")
	}

	return as.generateTokens(user)
}

// UserFromContext extracts user from JWT context
func (as *authService) UserFromContext(ctx context.Context) (*model.User, error) {
	_, claims, err := jwtauth.FromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("no token in context")
	}

	// Verify it's an access token
	tokenType, ok := claims["type"].(string)
	if !ok || tokenType != "access" {
		return nil, fmt.Errorf("invalid token type")
	}

	sub, ok := claims["sub"].(string)
	if !ok {
		return nil, fmt.Errorf("invalid token subject")
	}

	userID, err := strconv.Atoi(sub)
	if err != nil {
		return nil, fmt.Errorf("invalid token subject format")
	}

	user, err := as.userRepo.FindByID(userID)
	if err != nil {
		return nil, fmt.Errorf("user not found: %w", err)
	}
	if version, ok := claims[credentialVersionClaim].(string); !ok || version != credentialVersion(user) {
		return nil, fmt.Errorf("invalid access token")
	}

	return user, nil
}
