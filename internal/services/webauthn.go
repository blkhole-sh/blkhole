package services

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const (
	// SessionCookieName is the HTTP cookie carrying the signed user session.
	SessionCookieName = "blkhole_session"

	// DefaultChallengeTTL is the lifetime of an in-memory WebAuthn ceremony challenge.
	DefaultChallengeTTL = 2 * time.Minute

	// DefaultSessionTTL is the lifetime of a signed browser session cookie.
	DefaultSessionTTL = 7 * 24 * time.Hour

	// maxPasskeyNameLen bounds user-supplied passkey display labels.
	maxPasskeyNameLen = 64
)

var (
	// ErrChallengeInvalid indicates a missing, expired, or mismatched WebAuthn ceremony challenge.
	ErrChallengeInvalid = errors.New("webauthn challenge is invalid or expired")
	// ErrNoPasskeys indicates the user exists but has no registered passkeys (e.g. after auth reset).
	ErrNoPasskeys = errors.New("no passkeys registered for user")
	// ErrDuplicatePasskey indicates the authenticator credential is already registered on this account.
	ErrDuplicatePasskey = errors.New("passkey is already registered")
	// ErrSessionInvalid indicates a missing, malformed, tampered, or expired session cookie.
	ErrSessionInvalid = errors.New("session is invalid or expired")
)

// CeremonyKind scopes each in-memory WebAuthn challenge to one specific flow so
// a challenge from one endpoint cannot be replayed against another.
type CeremonyKind string

const (
	CeremonyInviteRegister CeremonyKind = "invite_register"
	CeremonyLogin          CeremonyKind = "login"
	CeremonyAddPasskey     CeremonyKind = "add_passkey"
	CeremonyDeleteAccount  CeremonyKind = "delete_account"
)

// AuthConfig configures the WebAuthn Relying Party and signed session cookies.
type AuthConfig struct {
	Domain       string
	Port         string
	DevMode      bool
	RPOrigins    []string
	SessionKey   []byte
	ChallengeTTL time.Duration
	SessionTTL   time.Duration
	Now          func() time.Time
}

// AuthService manages Passkey-only WebAuthn ceremonies and signed HttpOnly sessions.
type AuthService interface {
	BeginInviteRegistration(inv store.Invite, chosenUsername string) (challengeID string, options *protocol.CredentialCreation, err error)
	FinishInviteRegistration(inviteHash, challengeID, passkeyName string, rawCredential []byte) (username, mcpToken string, err error)

	BeginLogin(username string) (challengeID string, options *protocol.CredentialAssertion, err error)
	FinishLogin(username, challengeID string, rawCredential []byte) error

	BeginAddPasskey(username string) (challengeID string, options *protocol.CredentialCreation, err error)
	FinishAddPasskey(username, challengeID, passkeyName string, rawCredential []byte) (config.PasskeyRecord, error)

	BeginDeleteAccount(username string) (challengeID string, options *protocol.CredentialAssertion, err error)
	FinishDeleteAccount(username, challengeID string, rawCredential []byte) (verifiedUserID string, err error)

	SetSessionCookie(w http.ResponseWriter, username string) error
	ClearSessionCookie(w http.ResponseWriter)
	VerifySessionRequest(r *http.Request) (string, error)
	VerifySessionToken(token string) (string, error)
}

type pendingChallenge struct {
	kind           CeremonyKind
	inviteHash     string
	username       string
	webauthnUserID string
	authRevision   uint64
	session        webauthn.SessionData
	expiresAt      time.Time
}

type sessionPayload struct {
	Username     string `json:"u"`
	UserID       string `json:"uid"`
	AuthRevision uint64 `json:"rev"`
	IssuedAt     int64  `json:"iat"`
	ExpiresAt    int64  `json:"exp"`
}

// webauthnUser adapts a blkhole user record to the go-webauthn User interface.
type webauthnUser struct {
	id          []byte
	username    string
	credentials []webauthn.Credential
}

// WebAuthnID returns the stable opaque user handle stored in users/<name>.auth.yml.
func (u *webauthnUser) WebAuthnID() []byte { return u.id }

// WebAuthnName returns the account username shown in authenticator prompts.
func (u *webauthnUser) WebAuthnName() string { return u.username }

// WebAuthnDisplayName returns the human-readable account name shown in authenticator prompts.
func (u *webauthnUser) WebAuthnDisplayName() string { return u.username }

// WebAuthnCredentials returns all registered WebAuthn credentials for this user.
func (u *webauthnUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

type authService struct {
	store        *store.Store
	wa           *webauthn.WebAuthn
	sessionKey   []byte
	secureCookie bool
	challengeTTL time.Duration
	sessionTTL   time.Duration
	now          func() time.Time

	challengesMu sync.Mutex
	challenges   map[string]pendingChallenge
}

// NewAuthService creates a WebAuthn + HMAC session service backed by the given Store.
func NewAuthService(st *store.Store, cfg AuthConfig) (AuthService, error) {
	if st == nil {
		return nil, fmt.Errorf("store is required")
	}
	if len(cfg.SessionKey) < 32 {
		return nil, fmt.Errorf("session key must be at least 32 bytes")
	}

	if cfg.ChallengeTTL <= 0 {
		cfg.ChallengeTTL = DefaultChallengeTTL
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = DefaultSessionTTL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	// Derive Relying Party ID and allowed browser origins from server listener settings.
	rpid, origins, secureCookie := resolveWebAuthnRP(cfg)

	wa, err := webauthn.New(&webauthn.Config{
		RPID:          rpid,
		RPDisplayName: "blkhole",
		RPOrigins:     origins,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationPreferred,
		},
		AttestationPreference: protocol.PreferNoAttestation,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize webauthn: %w", err)
	}

	return &authService{
		store:        st,
		wa:           wa,
		sessionKey:   slices.Clone(cfg.SessionKey),
		secureCookie: secureCookie,
		challengeTTL: cfg.ChallengeTTL,
		sessionTTL:   cfg.SessionTTL,
		now:          cfg.Now,
		challenges:   make(map[string]pendingChallenge),
	}, nil
}

// isLocalhostRP reports whether domain refers to localhost (case-insensitive,
// ignoring a trailing DNS root dot) matching app.Config.BaseURL and servers.InitTLS.
func isLocalhostRP(domain string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(domain), "."), "localhost")
}

// resolveWebAuthnRP computes the RPID, permitted origins, and cookie Secure flag
// from domain/port/dev settings while respecting any explicit RPOrigins override.
func resolveWebAuthnRP(cfg AuthConfig) (rpid string, origins []string, secureCookie bool) {
	domain := strings.TrimSpace(cfg.Domain)
	port := strings.TrimSpace(cfg.Port)

	if domain == "" {
		domain = "localhost"
	}
	localhost := isLocalhostRP(domain)
	if localhost {
		domain = "localhost"
	}
	rpid = domain

	// Standalone HTTPS mode uses Secure cookies; local HTTP/dev mode uses plain HTTP cookies.
	secureCookie = port == "" && !localhost

	if len(cfg.RPOrigins) > 0 {
		return rpid, slices.Clone(cfg.RPOrigins), secureCookie
	}

	seen := make(map[string]struct{})
	addOrigin := func(o string) {
		if o == "" {
			return
		}
		if _, ok := seen[o]; !ok {
			seen[o] = struct{}{}
			origins = append(origins, o)
		}
	}

	if port != "" {
		addOrigin("http://" + domain + ":" + port)
		if localhost {
			addOrigin("http://127.0.0.1:" + port)
		}
	} else if localhost {
		// Domain "localhost" without TLS runs plain HTTP on port 80 (matching Config.BaseURL).
		addOrigin("http://localhost")
		addOrigin("http://127.0.0.1")
	} else {
		addOrigin("https://" + domain)
	}
	if cfg.DevMode {
		addOrigin("http://localhost:5173")
	}

	return rpid, origins, secureCookie
}

// BeginInviteRegistration starts a WebAuthn registration ceremony for an active
// invite without consuming it, so cancelling allows the user to retry.
func (s *authService) BeginInviteRegistration(inv store.Invite, chosenUsername string) (string, *protocol.CredentialCreation, error) {
	targetUser := inv.Username
	if targetUser == "" {
		targetUser = strings.TrimSpace(chosenUsername)
	}
	if err := config.ValidateUsername(targetUser); err != nil {
		return "", nil, err
	}

	// Determine the stable WebAuthn user handle: reuse existing handle during auth
	// recovery, or generate a fresh 16-byte random handle for a brand-new account.
	var userIDHex string
	if inv.Mode == store.InviteResetAuth {
		_, auth, err := s.store.GetUser(targetUser)
		if err != nil {
			return "", nil, err
		}
		userIDHex = auth.WebAuthn.UserID
	} else {
		if s.store.UserExists(targetUser) {
			return "", nil, store.ErrUserExists
		}
	}
	if userIDHex == "" {
		var err error
		userIDHex, err = randomHex(16)
		if err != nil {
			return "", nil, err
		}
	}

	waUser := &webauthnUser{
		id:       decodeWebAuthnUserID(userIDHex),
		username: targetUser,
	}

	creation, session, err := s.wa.BeginRegistration(waUser)
	if err != nil {
		return "", nil, fmt.Errorf("begin invite registration: %w", err)
	}

	challengeID, err := s.saveChallenge(pendingChallenge{
		kind:           CeremonyInviteRegister,
		inviteHash:     inv.Hash,
		username:       targetUser,
		webauthnUserID: userIDHex,
		session:        *session,
	})
	if err != nil {
		return "", nil, err
	}
	return challengeID, creation, nil
}

// FinishInviteRegistration verifies the WebAuthn attestation, atomically consumes
// the invite, creates/recovers the user account, and returns the one-time MCP token.
func (s *authService) FinishInviteRegistration(inviteHash, challengeID, passkeyName string, rawCredential []byte) (string, string, error) {
	pending, ok := s.popChallenge(challengeID, CeremonyInviteRegister, inviteHash, "")
	if !ok {
		return "", "", ErrChallengeInvalid
	}

	// Confirm the invite is still unexpired before running cryptographic verification.
	if _, active := s.store.PeekInvite(inviteHash); !active {
		return "", "", store.ErrInviteInvalid
	}

	parsed, err := protocol.ParseCredentialCreationResponseBytes(rawCredential)
	if err != nil {
		return "", "", fmt.Errorf("parse registration response: %w", err)
	}

	waUser := &webauthnUser{
		id:       decodeWebAuthnUserID(pending.webauthnUserID),
		username: pending.username,
	}

	cred, err := s.wa.CreateCredential(waUser, pending.session, parsed)
	if err != nil {
		return "", "", fmt.Errorf("verify registration response: %w", err)
	}

	record := credentialToPasskeyRecord(cred, normalizePasskeyName(passkeyName, "Passkey"))
	username, mcpToken, err := s.store.CompleteInviteRegistration(inviteHash, pending.username, pending.webauthnUserID, record)
	if err != nil {
		if errors.Is(err, store.ErrDirSync) {
			// Atomic rename already committed on disk; log durability warning and
			// return the issued credentials so the user does not lose their MCP token.
			log.Printf("webauthn: registration for %q committed on disk, but parent dir sync failed: %v", username, err)
			return username, mcpToken, nil
		}
		return "", "", err
	}
	return username, mcpToken, nil
}

// BeginLogin starts a WebAuthn authentication ceremony for an existing user.
func (s *authService) BeginLogin(username string) (string, *protocol.CredentialAssertion, error) {
	waUser, err := s.loadWebAuthnUser(username)
	if err != nil {
		return "", nil, err
	}

	assertion, session, err := s.wa.BeginLogin(waUser)
	if err != nil {
		return "", nil, fmt.Errorf("begin login: %w", err)
	}

	challengeID, err := s.saveChallenge(pendingChallenge{
		kind:     CeremonyLogin,
		username: username,
		session:  *session,
	})
	if err != nil {
		return "", nil, err
	}
	return challengeID, assertion, nil
}

// FinishLogin validates a WebAuthn login assertion and persists updated
// WebAuthn Level 3 counters/flags (SignCount and BackupState) to auth.yml.
func (s *authService) FinishLogin(username, challengeID string, rawCredential []byte) error {
	pending, ok := s.popChallenge(challengeID, CeremonyLogin, "", username)
	if !ok {
		return ErrChallengeInvalid
	}

	waUser, err := s.loadWebAuthnUser(username)
	if err != nil {
		return err
	}

	parsed, err := protocol.ParseCredentialRequestResponseBytes(rawCredential)
	if err != nil {
		return fmt.Errorf("parse login response: %w", err)
	}

	cred, err := s.wa.ValidateLogin(waUser, pending.session, parsed)
	if err != nil {
		return fmt.Errorf("verify login response: %w", err)
	}

	// Persist updated sign_count (monotonically, never downgrading under concurrent
	// logins while preserving 0-counter authenticators) and backup_state to auth.yml.
	credID := encodeBase64URL(cred.ID)
	if err := s.store.UpdatePasskeys(username, func(wa *config.WebAuthnAuth) error {
		for i := range wa.Passkeys {
			if wa.Passkeys[i].ID == credID {
				if cred.Authenticator.SignCount > wa.Passkeys[i].SignCount {
					wa.Passkeys[i].SignCount = cred.Authenticator.SignCount
				}
				if wa.Passkeys[i].BackupEligible {
					wa.Passkeys[i].BackupState = cred.Flags.BackupState
				}
				return nil
			}
		}
		return store.ErrPasskeyNotFound
	}); err != nil && !errors.Is(err, store.ErrDirSync) {
		return fmt.Errorf("update passkey metadata: %w", err)
	}

	return nil
}

// BeginAddPasskey starts a WebAuthn registration ceremony to add another passkey
// to an authenticated user's account, excluding already-registered credential IDs.
func (s *authService) BeginAddPasskey(username string) (string, *protocol.CredentialCreation, error) {
	_, auth, err := s.store.GetUser(username)
	if err != nil {
		return "", nil, err
	}

	waUser, err := buildWebAuthnUser(username, auth)
	if err != nil {
		return "", nil, err
	}

	exclusions := make([]protocol.CredentialDescriptor, 0, len(waUser.credentials))
	for i := range waUser.credentials {
		exclusions = append(exclusions, waUser.credentials[i].Descriptor())
	}

	creation, session, err := s.wa.BeginRegistration(waUser, webauthn.WithExclusions(exclusions))
	if err != nil {
		return "", nil, fmt.Errorf("begin add passkey: %w", err)
	}

	challengeID, err := s.saveChallenge(pendingChallenge{
		kind:           CeremonyAddPasskey,
		username:       username,
		webauthnUserID: auth.WebAuthn.UserID,
		authRevision:   auth.AuthRevision,
		session:        *session,
	})
	if err != nil {
		return "", nil, err
	}
	return challengeID, creation, nil
}

// FinishAddPasskey verifies the new passkey attestation and appends it atomically
// to users/<username>.auth.yml, rejecting commits if the account's auth was reset
// or replaced after the ceremony began.
func (s *authService) FinishAddPasskey(username, challengeID, passkeyName string, rawCredential []byte) (config.PasskeyRecord, error) {
	pending, ok := s.popChallenge(challengeID, CeremonyAddPasskey, "", username)
	if !ok {
		return config.PasskeyRecord{}, ErrChallengeInvalid
	}

	_, auth, err := s.store.GetUser(username)
	if err != nil {
		return config.PasskeyRecord{}, err
	}
	if auth.WebAuthn.UserID != pending.webauthnUserID || auth.AuthRevision != pending.authRevision || len(auth.WebAuthn.Passkeys) == 0 {
		return config.PasskeyRecord{}, ErrChallengeInvalid
	}
	waUser, err := buildWebAuthnUser(username, auth)
	if err != nil {
		return config.PasskeyRecord{}, err
	}

	parsed, err := protocol.ParseCredentialCreationResponseBytes(rawCredential)
	if err != nil {
		return config.PasskeyRecord{}, fmt.Errorf("parse registration response: %w", err)
	}

	cred, err := s.wa.CreateCredential(waUser, pending.session, parsed)
	if err != nil {
		return config.PasskeyRecord{}, fmt.Errorf("verify registration response: %w", err)
	}

	var added config.PasskeyRecord
	if err := s.store.UpdateAuth(username, func(cur *config.UserAuth) error {
		// Re-verify account identity and auth revision atomically under entry.mu
		// so a concurrent ResetUserAuth or account replacement blocks this commit.
		if cur.WebAuthn.UserID != pending.webauthnUserID || cur.AuthRevision != pending.authRevision || len(cur.WebAuthn.Passkeys) == 0 {
			return ErrChallengeInvalid
		}
		defaultName := fmt.Sprintf("Passkey %d", len(cur.WebAuthn.Passkeys)+1)
		record := credentialToPasskeyRecord(cred, normalizePasskeyName(passkeyName, defaultName))
		for _, existing := range cur.WebAuthn.Passkeys {
			if existing.ID == record.ID {
				return ErrDuplicatePasskey
			}
		}
		cur.WebAuthn.Passkeys = append(cur.WebAuthn.Passkeys, record)
		added = record
		return nil
	}); err != nil && !errors.Is(err, store.ErrDirSync) {
		return config.PasskeyRecord{}, err
	}

	return added, nil
}

// BeginDeleteAccount initiates a fresh WebAuthn assertion challenge required
// before permanently deleting the user's account.
func (s *authService) BeginDeleteAccount(username string) (string, *protocol.CredentialAssertion, error) {
	_, auth, err := s.store.GetUser(username)
	if err != nil {
		return "", nil, err
	}
	if len(auth.WebAuthn.Passkeys) == 0 {
		return "", nil, ErrNoPasskeys
	}
	waUser, err := buildWebAuthnUser(username, auth)
	if err != nil {
		return "", nil, err
	}

	assertion, session, err := s.wa.BeginLogin(waUser)
	if err != nil {
		return "", nil, fmt.Errorf("begin account delete verification: %w", err)
	}

	challengeID, err := s.saveChallenge(pendingChallenge{
		kind:           CeremonyDeleteAccount,
		username:       username,
		webauthnUserID: auth.WebAuthn.UserID,
		authRevision:   auth.AuthRevision,
		session:        *session,
	})
	if err != nil {
		return "", nil, err
	}
	return challengeID, assertion, nil
}

// FinishDeleteAccount validates the fresh WebAuthn assertion scoped specifically
// to account deletion and returns the verified account's WebAuthn user_id so
// the caller can pass it to Store.DeleteUserIfMatch.
func (s *authService) FinishDeleteAccount(username, challengeID string, rawCredential []byte) (string, error) {
	pending, ok := s.popChallenge(challengeID, CeremonyDeleteAccount, "", username)
	if !ok {
		return "", ErrChallengeInvalid
	}

	_, auth, err := s.store.GetUser(username)
	if err != nil {
		return "", err
	}
	if len(auth.WebAuthn.Passkeys) == 0 {
		return "", ErrNoPasskeys
	}
	if auth.WebAuthn.UserID != pending.webauthnUserID || auth.AuthRevision != pending.authRevision {
		return "", ErrChallengeInvalid
	}
	waUser, err := buildWebAuthnUser(username, auth)
	if err != nil {
		return "", err
	}

	parsed, err := protocol.ParseCredentialRequestResponseBytes(rawCredential)
	if err != nil {
		return "", fmt.Errorf("parse delete verification response: %w", err)
	}

	if _, err := s.wa.ValidateLogin(waUser, pending.session, parsed); err != nil {
		return "", fmt.Errorf("verify delete assertion: %w", err)
	}
	return pending.webauthnUserID, nil
}

// SetSessionCookie mints an HMAC-SHA256 signed HttpOnly session cookie for username.
func (s *authService) SetSessionCookie(w http.ResponseWriter, username string) error {
	token, err := s.signSessionToken(username)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(s.sessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.secureCookie,
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

// ClearSessionCookie expires the browser's session cookie immediately.
func (s *authService) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		Secure:   s.secureCookie,
		SameSite: http.SameSiteLaxMode,
	})
}

// VerifySessionRequest extracts and validates the signed session cookie from r.
func (s *authService) VerifySessionRequest(r *http.Request) (string, error) {
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || cookie.Value == "" {
		return "", ErrSessionInvalid
	}
	return s.VerifySessionToken(cookie.Value)
}

// VerifySessionToken verifies the HMAC-SHA256 signature, expiry timestamp, and
// confirms the referenced user still exists with at least one registered passkey.
func (s *authService) VerifySessionToken(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", ErrSessionInvalid
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", ErrSessionInvalid
	}
	expected := computeHMAC(s.sessionKey, parts[0])
	if !hmac.Equal(sig, expected) {
		return "", ErrSessionInvalid
	}

	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", ErrSessionInvalid
	}
	var payload sessionPayload
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		return "", ErrSessionInvalid
	}

	nowUnix := s.now().Unix()
	if payload.Username == "" || payload.ExpiresAt <= nowUnix {
		return "", ErrSessionInvalid
	}

	// Reject sessions for deleted accounts, accounts whose auth was reset, or
	// successor accounts created under the same username.
	_, auth, err := s.store.GetUser(payload.Username)
	if err != nil || len(auth.WebAuthn.Passkeys) == 0 {
		return "", ErrSessionInvalid
	}
	if payload.UserID == "" || auth.WebAuthn.UserID != payload.UserID || auth.AuthRevision != payload.AuthRevision {
		return "", ErrSessionInvalid
	}

	return payload.Username, nil
}

// signSessionToken serializes and signs a session payload bound to the
// account's current WebAuthn user_id and AuthRevision.
func (s *authService) signSessionToken(username string) (string, error) {
	_, auth, err := s.store.GetUser(username)
	if err != nil {
		return "", err
	}
	if len(auth.WebAuthn.Passkeys) == 0 || auth.WebAuthn.UserID == "" {
		return "", ErrNoPasskeys
	}
	now := s.now()
	payload := sessionPayload{
		Username:     username,
		UserID:       auth.WebAuthn.UserID,
		AuthRevision: auth.AuthRevision,
		IssuedAt:     now.Unix(),
		ExpiresAt:    now.Add(s.sessionTTL).Unix(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal session payload: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	sig := base64.RawURLEncoding.EncodeToString(computeHMAC(s.sessionKey, encoded))
	return encoded + "." + sig, nil
}

// saveChallenge stores a single-use WebAuthn ceremony challenge with a short TTL.
func (s *authService) saveChallenge(ch pendingChallenge) (string, error) {
	id, err := randomBase64URL(24)
	if err != nil {
		return "", err
	}
	now := s.now()
	ch.expiresAt = now.Add(s.challengeTTL)

	s.challengesMu.Lock()
	s.pruneExpiredChallengesLocked(now)
	s.challenges[id] = ch
	s.challengesMu.Unlock()

	return id, nil
}

// popChallenge atomically retrieves and deletes a matching unexpired challenge.
// Expected inviteHash/username constraints are verified before deletion so a
// mismatched request cannot consume another ceremony's pending challenge.
func (s *authService) popChallenge(id string, expectedKind CeremonyKind, expectedInvite, expectedUser string) (pendingChallenge, bool) {
	if id == "" {
		return pendingChallenge{}, false
	}
	now := s.now()
	s.challengesMu.Lock()
	defer s.challengesMu.Unlock()

	s.pruneExpiredChallengesLocked(now)
	ch, ok := s.challenges[id]
	if !ok {
		return pendingChallenge{}, false
	}
	if ch.kind != expectedKind {
		return pendingChallenge{}, false
	}
	if expectedInvite != "" && ch.inviteHash != expectedInvite {
		return pendingChallenge{}, false
	}
	if expectedUser != "" && ch.username != expectedUser {
		return pendingChallenge{}, false
	}
	delete(s.challenges, id)
	return ch, true
}

// pruneExpiredChallengesLocked removes expired challenges while challengesMu is held.
func (s *authService) pruneExpiredChallengesLocked(now time.Time) {
	for id, ch := range s.challenges {
		if !now.Before(ch.expiresAt) {
			delete(s.challenges, id)
		}
	}
}

// loadWebAuthnUser fetches a user from the store and requires at least one passkey.
func (s *authService) loadWebAuthnUser(username string) (*webauthnUser, error) {
	_, auth, err := s.store.GetUser(username)
	if err != nil {
		return nil, err
	}
	if len(auth.WebAuthn.Passkeys) == 0 {
		return nil, ErrNoPasskeys
	}
	return buildWebAuthnUser(username, auth)
}

// buildWebAuthnUser converts a stored UserAuth into a go-webauthn User value.
func buildWebAuthnUser(username string, auth *config.UserAuth) (*webauthnUser, error) {
	creds := make([]webauthn.Credential, 0, len(auth.WebAuthn.Passkeys))
	for _, pk := range auth.WebAuthn.Passkeys {
		cred, err := passkeyRecordToCredential(pk)
		if err != nil {
			return nil, fmt.Errorf("decode passkey %q for %q: %w", pk.ID, username, err)
		}
		creds = append(creds, cred)
	}
	return &webauthnUser{
		id:          decodeWebAuthnUserID(auth.WebAuthn.UserID),
		username:    username,
		credentials: creds,
	}, nil
}

// credentialToPasskeyRecord converts a verified go-webauthn Credential into the
// YAML-persisted PasskeyRecord format (preserving WebAuthn Level 3 flags).
func credentialToPasskeyRecord(cred *webauthn.Credential, name string) config.PasskeyRecord {
	transports := make([]string, 0, len(cred.Transport))
	for _, t := range cred.Transport {
		if ts := strings.TrimSpace(string(t)); ts != "" {
			transports = append(transports, ts)
		}
	}
	return config.PasskeyRecord{
		ID:             encodeBase64URL(cred.ID),
		Name:           name,
		PublicKey:      encodeBase64URL(cred.PublicKey),
		SignCount:      cred.Authenticator.SignCount,
		BackupEligible: cred.Flags.BackupEligible,
		BackupState:    cred.Flags.BackupState,
		Transports:     transports,
	}
}

// passkeyRecordToCredential hydrates a go-webauthn Credential from auth.yml.
func passkeyRecordToCredential(rec config.PasskeyRecord) (webauthn.Credential, error) {
	id, err := decodeBase64URL(rec.ID)
	if err != nil {
		return webauthn.Credential{}, fmt.Errorf("decode credential id: %w", err)
	}
	pubKey, err := decodeBase64URL(rec.PublicKey)
	if err != nil {
		return webauthn.Credential{}, fmt.Errorf("decode public key: %w", err)
	}

	transports := make([]protocol.AuthenticatorTransport, 0, len(rec.Transports))
	for _, t := range rec.Transports {
		transports = append(transports, protocol.AuthenticatorTransport(t))
	}

	return webauthn.Credential{
		ID:        id,
		PublicKey: pubKey,
		Transport: transports,
		Flags: webauthn.CredentialFlags{
			BackupEligible: rec.BackupEligible,
			BackupState:    rec.BackupState,
		},
		Authenticator: webauthn.Authenticator{
			SignCount: rec.SignCount,
		},
	}, nil
}

// normalizePasskeyName trims and bounds a user-supplied passkey label, falling
// back to fallback when empty.
func normalizePasskeyName(name, fallback string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return fallback
	}
	// Strip control characters and bound length by runes.
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, trimmed)
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return fallback
	}
	runes := []rune(clean)
	if len(runes) > maxPasskeyNameLen {
		return string(runes[:maxPasskeyNameLen])
	}
	return clean
}

// decodeWebAuthnUserID decodes a hex-encoded user handle into raw bytes.
func decodeWebAuthnUserID(userID string) []byte {
	if raw, err := hex.DecodeString(userID); err == nil && len(raw) > 0 {
		return raw
	}
	return []byte(userID)
}

// computeHMAC computes an HMAC-SHA256 tag over msg using key.
func computeHMAC(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(msg))
	return mac.Sum(nil)
}

// encodeBase64URL encodes binary WebAuthn fields using unpadded base64url.
func encodeBase64URL(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(data)
}

// decodeBase64URL decodes unpadded (or padded) base64url strings cleanly.
func decodeBase64URL(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	return base64.RawURLEncoding.DecodeString(s)
}

// randomBase64URL returns a cryptographically random unpadded base64url string.
func randomBase64URL(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// randomHex returns a cryptographically random lowercase hex string.
func randomHex(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random hex: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
