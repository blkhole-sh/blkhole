package services

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
)

// softwareAuthenticator emulates a real WebAuthn Level 3 ECDSA P-256 (ES256)
// authenticator in memory so tests exercise full cryptographic verification.
type softwareAuthenticator struct {
	rpID           string
	origin         string
	credID         []byte
	privKey        *ecdsa.PrivateKey
	userHandle     []byte
	signCount      uint32
	backupEligible bool
	backupState    bool
	transports     []string
}

// newSoftwareAuthenticator generates a fresh P-256 passkey credential for tests.
func newSoftwareAuthenticator(t *testing.T, rpID, origin string) *softwareAuthenticator {
	t.Helper()
	privKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	credID := make([]byte, 16)
	if _, err := rand.Read(credID); err != nil {
		t.Fatalf("generate credential id: %v", err)
	}
	return &softwareAuthenticator{
		rpID:           rpID,
		origin:         origin,
		credID:         credID,
		privKey:        privKey,
		backupEligible: true,
		backupState:    true,
		transports:     []string{"internal", "hybrid"},
	}
}

// createAttestationResponse produces a valid WebAuthn registration JSON payload
// matching navigator.credentials.create() for the given challenge and user handle.
func (a *softwareAuthenticator) createAttestationResponse(t *testing.T, challenge []byte, userHandle any) []byte {
	t.Helper()
	switch h := userHandle.(type) {
	case []byte:
		a.userHandle = append([]byte(nil), h...)
	case string:
		a.userHandle = []byte(h)
	default:
		b, err := json.Marshal(h)
		if err != nil {
			t.Fatalf("marshal userHandle %T: %v", h, err)
		}
		var s string
		if err := json.Unmarshal(b, &s); err == nil {
			if decoded, decErr := base64.RawURLEncoding.DecodeString(s); decErr == nil {
				a.userHandle = decoded
			} else {
				a.userHandle = []byte(s)
			}
		} else {
			t.Fatalf("unsupported userHandle type %T", h)
		}
	}

	clientData, err := json.Marshal(map[string]any{
		"type":        "webauthn.create",
		"challenge":   base64.RawURLEncoding.EncodeToString(challenge),
		"origin":      a.origin,
		"crossOrigin": false,
	})
	if err != nil {
		t.Fatalf("marshal clientData: %v", err)
	}

	// Build COSE EC2 P-256 public key map (kty=2, alg=-7, crv=1, x, y).
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	a.privKey.PublicKey.X.FillBytes(xBytes)
	a.privKey.PublicKey.Y.FillBytes(yBytes)
	coseKey, err := webauthncbor.Marshal(map[int]any{
		1:  2,
		3:  -7,
		-1: 1,
		-2: xBytes,
		-3: yBytes,
	})
	if err != nil {
		t.Fatalf("marshal COSE key: %v", err)
	}

	// Assemble authenticatorData = rpIdHash || flags || signCount || attestedCredentialData.
	rpHash := sha256.Sum256([]byte(a.rpID))
	var flags byte = 0x01 | 0x04 | 0x40 // UP | UV | AT
	if a.backupEligible {
		flags |= 0x08 // BE
	}
	if a.backupState {
		flags |= 0x10 // BS
	}

	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, flags)
	authData = binary.BigEndian.AppendUint32(authData, a.signCount)
	authData = append(authData, make([]byte, 16)...) // AAGUID
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(a.credID)))
	authData = append(authData, a.credID...)
	authData = append(authData, coseKey...)

	attObj, err := webauthncbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData,
	})
	if err != nil {
		t.Fatalf("marshal attestationObject: %v", err)
	}

	credIDB64 := base64.RawURLEncoding.EncodeToString(a.credID)
	payload, err := json.Marshal(map[string]any{
		"id":    credIDB64,
		"rawId": credIDB64,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"attestationObject": base64.RawURLEncoding.EncodeToString(attObj),
			"transports":        a.transports,
		},
	})
	if err != nil {
		t.Fatalf("marshal creation payload: %v", err)
	}
	return payload
}

// createAssertionResponse produces a valid WebAuthn assertion JSON payload
// matching navigator.credentials.get() and increments signCount.
func (a *softwareAuthenticator) createAssertionResponse(t *testing.T, challenge []byte) []byte {
	t.Helper()
	a.signCount++

	clientData, err := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   base64.RawURLEncoding.EncodeToString(challenge),
		"origin":      a.origin,
		"crossOrigin": false,
	})
	if err != nil {
		t.Fatalf("marshal clientData: %v", err)
	}

	rpHash := sha256.Sum256([]byte(a.rpID))
	var flags byte = 0x01 | 0x04 // UP | UV
	if a.backupEligible {
		flags |= 0x08 // BE
	}
	if a.backupState {
		flags |= 0x10 // BS
	}

	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, flags)
	authData = binary.BigEndian.AppendUint32(authData, a.signCount)

	clientDataHash := sha256.Sum256(clientData)
	signed := append(append([]byte(nil), authData...), clientDataHash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, a.privKey, digest[:])
	if err != nil {
		t.Fatalf("sign assertion: %v", err)
	}

	credIDB64 := base64.RawURLEncoding.EncodeToString(a.credID)
	payload, err := json.Marshal(map[string]any{
		"id":    credIDB64,
		"rawId": credIDB64,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"authenticatorData": base64.RawURLEncoding.EncodeToString(authData),
			"signature":         base64.RawURLEncoding.EncodeToString(sig),
			"userHandle":        base64.RawURLEncoding.EncodeToString(a.userHandle),
		},
	})
	if err != nil {
		t.Fatalf("marshal assertion payload: %v", err)
	}
	return payload
}

// setupTestAuth creates a Store and AuthService backed by a controllable test clock.
func setupTestAuth(t *testing.T) (*store.Store, AuthService, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	paths, err := store.ResolvePaths(t.TempDir(), "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	st, err := store.Open(paths, store.Options{Now: clock})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}

	auth, err := NewAuthService(st, AuthConfig{
		Domain:     "blkhole.example",
		SessionKey: key,
		Now:        clock,
	})
	if err != nil {
		t.Fatalf("NewAuthService: %v", err)
	}
	return st, auth, &now
}

func TestAuthServiceInviteCancelRetryAndLogin(t *testing.T) {
	st, auth, now := setupTestAuth(t)

	// Create an open invite and simulate a user starting registration then cancelling.
	inv, err := st.CreateInvite(store.InviteNew, "", time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if _, _, err := auth.BeginInviteRegistration(inv, "ari"); err != nil {
		t.Fatalf("first BeginInviteRegistration: %v", err)
	}
	// Invite must remain active because /finish was never called.
	if _, ok := st.PeekInvite(inv.Hash); !ok {
		t.Fatal("invite was consumed before FinishInviteRegistration")
	}

	// Retry registration with a real software authenticator and complete it.
	chID, creation, err := auth.BeginInviteRegistration(inv, "ari")
	if err != nil {
		t.Fatalf("second BeginInviteRegistration: %v", err)
	}
	authenticator := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	rawAtt := authenticator.createAttestationResponse(t, creation.Response.Challenge, creation.Response.User.ID)

	username, mcpToken, err := auth.FinishInviteRegistration(inv.Hash, chID, "MacBook Touch ID", rawAtt)
	if err != nil {
		t.Fatalf("FinishInviteRegistration: %v", err)
	}
	if username != "ari" || mcpToken == "" {
		t.Fatalf("unexpected finish result: username=%q tokenLen=%d", username, len(mcpToken))
	}
	if _, ok := st.PeekInvite(inv.Hash); ok {
		t.Fatal("invite should be consumed after successful FinishInviteRegistration")
	}
	if authed, ok := st.AuthenticateMCPToken(mcpToken); !ok || authed != "ari" {
		t.Fatalf("AuthenticateMCPToken = (%q, %v), want (ari, true)", authed, ok)
	}

	// Verify WebAuthn Level 3 metadata persisted to auth.yml.
	_, userAuth, err := st.GetUser("ari")
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if len(userAuth.WebAuthn.Passkeys) != 1 {
		t.Fatalf("passkeys count = %d, want 1", len(userAuth.WebAuthn.Passkeys))
	}
	pk := userAuth.WebAuthn.Passkeys[0]
	if pk.Name != "MacBook Touch ID" || !pk.BackupEligible || !pk.BackupState || pk.SignCount != 0 {
		t.Fatalf("unexpected passkey record: %+v", pk)
	}

	// Perform login and verify sign_count and backup_state are persisted back.
	authenticator.backupState = false
	loginChID, assertion, err := auth.BeginLogin("ari")
	if err != nil {
		t.Fatalf("BeginLogin: %v", err)
	}
	rawAssert := authenticator.createAssertionResponse(t, assertion.Response.Challenge)
	if err := auth.FinishLogin("ari", loginChID, rawAssert); err != nil {
		t.Fatalf("FinishLogin: %v", err)
	}

	_, userAuth, _ = st.GetUser("ari")
	if got := userAuth.WebAuthn.Passkeys[0].SignCount; got != 1 {
		t.Fatalf("sign_count = %d, want 1", got)
	}
	if got := userAuth.WebAuthn.Passkeys[0].BackupState; got != false {
		t.Fatalf("backup_state = %v, want false", got)
	}

	// Verify replaying the consumed login challenge fails cleanly.
	if err := auth.FinishLogin("ari", loginChID, rawAssert); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("replayed challenge error = %v, want ErrChallengeInvalid", err)
	}

	// Verify expired challenges are rejected.
	expChID, expAssert, err := auth.BeginLogin("ari")
	if err != nil {
		t.Fatalf("BeginLogin for expiry: %v", err)
	}
	*now = now.Add(3 * time.Minute)
	if err := auth.FinishLogin("ari", expChID, authenticator.createAssertionResponse(t, expAssert.Response.Challenge)); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("expired challenge error = %v, want ErrChallengeInvalid", err)
	}
}

func TestAuthServiceNamedInviteAndAuthRecovery(t *testing.T) {
	st, auth, _ := setupTestAuth(t)

	// Register via a named invite.
	inv, err := st.CreateInvite(store.InviteNew, "sam", time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite named: %v", err)
	}
	chID, creation, err := auth.BeginInviteRegistration(inv, "")
	if err != nil {
		t.Fatalf("BeginInviteRegistration named: %v", err)
	}
	origAuth := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	_, oldToken, err := auth.FinishInviteRegistration(inv.Hash, chID, "", origAuth.createAttestationResponse(t, creation.Response.Challenge, creation.Response.User.ID))
	if err != nil {
		t.Fatalf("FinishInviteRegistration named: %v", err)
	}

	// Add a device so we can verify recovery preserves devices + hashes + WebAuthn user_id.
	devHash, err := st.AddDevice("sam", "macbook", config.OSMacOS)
	if err != nil {
		t.Fatalf("AddDevice: %v", err)
	}
	_, beforeAuth, _ := st.GetUser("sam")
	origUserID := beforeAuth.WebAuthn.UserID

	// Admin resets auth: old MCP token stops working, login returns ErrNoPasskeys.
	recInv, err := st.ResetUserAuth("sam", time.Hour)
	if err != nil {
		t.Fatalf("ResetUserAuth: %v", err)
	}
	if _, ok := st.AuthenticateMCPToken(oldToken); ok {
		t.Fatal("old MCP token should be invalidated after ResetUserAuth")
	}
	if _, _, err := auth.BeginLogin("sam"); !errors.Is(err, ErrNoPasskeys) {
		t.Fatalf("BeginLogin after reset = %v, want ErrNoPasskeys", err)
	}

	// Complete recovery with a brand-new passkey.
	recChID, recCreation, err := auth.BeginInviteRegistration(recInv, "")
	if err != nil {
		t.Fatalf("BeginInviteRegistration recovery: %v", err)
	}
	newAuth := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	recUser, newToken, err := auth.FinishInviteRegistration(recInv.Hash, recChID, "New iPhone", newAuth.createAttestationResponse(t, recCreation.Response.Challenge, recCreation.Response.User.ID))
	if err != nil {
		t.Fatalf("FinishInviteRegistration recovery: %v", err)
	}
	if recUser != "sam" || newToken == "" || newToken == oldToken {
		t.Fatalf("unexpected recovery result: user=%q", recUser)
	}

	// Device hash and WebAuthn user_id must be preserved intact.
	_, afterAuth, _ := st.GetUser("sam")
	if afterAuth.Devices["macbook"] != devHash {
		t.Fatalf("device hash changed across recovery: got %q, want %q", afterAuth.Devices["macbook"], devHash)
	}
	if afterAuth.WebAuthn.UserID != origUserID {
		t.Fatalf("webauthn user_id changed across recovery: got %q, want %q", afterAuth.WebAuthn.UserID, origUserID)
	}
}

func TestAuthServiceAddPasskeyAndDeleteCrossCeremonyIsolation(t *testing.T) {
	st, auth, _ := setupTestAuth(t)

	// Register initial passkey.
	inv, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	chID, creation, err := auth.BeginInviteRegistration(inv, "")
	if err != nil {
		t.Fatal(err)
	}
	pk1 := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	if _, _, err := auth.FinishInviteRegistration(inv.Hash, chID, "Primary", pk1.createAttestationResponse(t, creation.Response.Challenge, creation.Response.User.ID)); err != nil {
		t.Fatal(err)
	}

	// Add a second passkey.
	addChID, addCreation, err := auth.BeginAddPasskey("ari")
	if err != nil {
		t.Fatalf("BeginAddPasskey: %v", err)
	}
	if len(addCreation.Response.CredentialExcludeList) != 1 {
		t.Fatalf("exclude list len = %d, want 1", len(addCreation.Response.CredentialExcludeList))
	}
	pk2 := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	added, err := auth.FinishAddPasskey("ari", addChID, "YubiKey", pk2.createAttestationResponse(t, addCreation.Response.Challenge, addCreation.Response.User.ID))
	if err != nil {
		t.Fatalf("FinishAddPasskey: %v", err)
	}
	if added.Name != "YubiKey" {
		t.Fatalf("added name = %q, want YubiKey", added.Name)
	}

	// A login challenge MUST NOT be accepted by FinishDeleteAccount.
	loginChID, loginAssert, err := auth.BeginLogin("ari")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.FinishDeleteAccount("ari", loginChID, pk1.createAssertionResponse(t, loginAssert.Response.Challenge)); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("cross-ceremony delete error = %v, want ErrChallengeInvalid", err)
	}

	// Fresh delete challenge succeeds with either registered passkey and returns the verified user_id.
	delChID, delAssert, err := auth.BeginDeleteAccount("ari")
	if err != nil {
		t.Fatalf("BeginDeleteAccount: %v", err)
	}
	verifiedUserID, err := auth.FinishDeleteAccount("ari", delChID, pk2.createAssertionResponse(t, delAssert.Response.Challenge))
	if err != nil {
		t.Fatalf("FinishDeleteAccount: %v", err)
	}
	_, storedAuth, _ := st.GetUser("ari")
	if verifiedUserID == "" || verifiedUserID != storedAuth.WebAuthn.UserID {
		t.Fatalf("FinishDeleteAccount verifiedUserID = %q, want %q", verifiedUserID, storedAuth.WebAuthn.UserID)
	}
}

func TestAuthServiceSessionCookies(t *testing.T) {
	st, auth, now := setupTestAuth(t)

	// Register a user so the session check finds an active user with a passkey.
	inv, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	chID, creation, _ := auth.BeginInviteRegistration(inv, "")
	pk := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	if _, _, err := auth.FinishInviteRegistration(inv.Hash, chID, "", pk.createAttestationResponse(t, creation.Response.Challenge, creation.Response.User.ID)); err != nil {
		t.Fatal(err)
	}

	// Mint session cookie and verify attributes.
	rec := httptest.NewRecorder()
	if err := auth.SetSessionCookie(rec, "ari"); err != nil {
		t.Fatalf("SetSessionCookie: %v", err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies len = %d, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != SessionCookieName || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected cookie attributes: %+v", c)
	}

	// Valid cookie authenticates cleanly.
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.AddCookie(c)
	gotUser, err := auth.VerifySessionRequest(req)
	if err != nil || gotUser != "ari" {
		t.Fatalf("VerifySessionRequest = (%q, %v), want (ari, nil)", gotUser, err)
	}

	// Tampered cookie is rejected.
	tampered := c.Value[:len(c.Value)-2] + "aa"
	if tampered == c.Value {
		tampered = c.Value[:len(c.Value)-2] + "bb"
	}
	if _, err := auth.VerifySessionToken(tampered); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("tampered token err = %v, want ErrSessionInvalid", err)
	}

	// Session cookie stops working immediately after admin auth reset AND stays
	// invalid even after recovery enrolls a brand-new passkey.
	recInv, err := st.ResetUserAuth("ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.VerifySessionToken(c.Value); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session after reset err = %v, want ErrSessionInvalid", err)
	}
	recChID, recCreation, err := auth.BeginInviteRegistration(recInv, "")
	if err != nil {
		t.Fatalf("BeginInviteRegistration(recovery): %v", err)
	}
	pkRec := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	if _, _, err := auth.FinishInviteRegistration(recInv.Hash, recChID, "Recovered", pkRec.createAttestationResponse(t, recCreation.Response.Challenge, recCreation.Response.User.ID)); err != nil {
		t.Fatalf("FinishInviteRegistration(recovery): %v", err)
	}
	if _, err := auth.VerifySessionToken(c.Value); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("pre-reset session revived after recovery: err=%v, want ErrSessionInvalid", err)
	}

	// Mint a post-recovery cookie, delete ari, re-register a new ari account, and
	// confirm the pre-deletion cookie stays rejected for the successor account.
	recPost := httptest.NewRecorder()
	if err := auth.SetSessionCookie(recPost, "ari"); err != nil {
		t.Fatalf("SetSessionCookie(post-recovery): %v", err)
	}
	postCookie := recPost.Result().Cookies()[0]
	if err := st.DeleteUser("ari"); err != nil {
		t.Fatal(err)
	}
	succInv, err := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	succChID, succCreation, err := auth.BeginInviteRegistration(succInv, "")
	if err != nil {
		t.Fatal(err)
	}
	pkSucc := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	if _, _, err := auth.FinishInviteRegistration(succInv.Hash, succChID, "Successor", pkSucc.createAttestationResponse(t, succCreation.Response.Challenge, succCreation.Response.User.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.VerifySessionToken(postCookie.Value); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("pre-delete session revived on same-name successor: err=%v, want ErrSessionInvalid", err)
	}

	// Expired session cookie is rejected even for an active user.
	inv2, _ := st.CreateInvite(store.InviteNew, "bob", time.Hour)
	chID2, creation2, _ := auth.BeginInviteRegistration(inv2, "")
	pk2 := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	if _, _, err := auth.FinishInviteRegistration(inv2.Hash, chID2, "", pk2.createAttestationResponse(t, creation2.Response.Challenge, creation2.Response.User.ID)); err != nil {
		t.Fatal(err)
	}
	rec2 := httptest.NewRecorder()
	_ = auth.SetSessionCookie(rec2, "bob")
	bobCookie := rec2.Result().Cookies()[0]
	*now = now.Add(DefaultSessionTTL + time.Minute)
	if _, err := auth.VerifySessionToken(bobCookie.Value); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("expired token err = %v, want ErrSessionInvalid", err)
	}
}

func TestAuthServiceLocalhostRPAndAddPasskeyResetGuard(t *testing.T) {
	// Domain "localhost" without port must use plain HTTP origins and non-secure cookies.
	rpid, origins, secure := resolveWebAuthnRP(AuthConfig{Domain: "localhost"})
	if rpid != "localhost" || secure || len(origins) != 2 || origins[0] != "http://localhost" || origins[1] != "http://127.0.0.1" {
		t.Fatalf("resolveWebAuthnRP(localhost) = (%q, %v, %v), want localhost http origins + secure=false", rpid, origins, secure)
	}

	// Pending add-passkey ceremony MUST fail if ResetUserAuth happens before FinishAddPasskey.
	st, auth, _ := setupTestAuth(t)
	inv, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	chID, creation, _ := auth.BeginInviteRegistration(inv, "")
	pk1 := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	if _, _, err := auth.FinishInviteRegistration(inv.Hash, chID, "Primary", pk1.createAttestationResponse(t, creation.Response.Challenge, creation.Response.User.ID)); err != nil {
		t.Fatal(err)
	}

	addChID, addCreation, err := auth.BeginAddPasskey("ari")
	if err != nil {
		t.Fatalf("BeginAddPasskey: %v", err)
	}
	if _, err := st.ResetUserAuth("ari", time.Hour); err != nil {
		t.Fatalf("ResetUserAuth: %v", err)
	}

	pk2 := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	if _, err := auth.FinishAddPasskey("ari", addChID, "StaleAdd", pk2.createAttestationResponse(t, addCreation.Response.Challenge, addCreation.Response.User.ID)); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("FinishAddPasskey after ResetUserAuth = %v, want ErrChallengeInvalid", err)
	}
	_, storedAuth, _ := st.GetUser("ari")
	if len(storedAuth.WebAuthn.Passkeys) != 0 {
		t.Fatalf("expected 0 passkeys after rejected post-reset FinishAddPasskey, got %d", len(storedAuth.WebAuthn.Passkeys))
	}
}

func TestAuthServiceSignCountDoesNotDowngradeOnOutOfOrderLogins(t *testing.T) {
	st, auth, _ := setupTestAuth(t)
	inv, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	chID, creation, _ := auth.BeginInviteRegistration(inv, "")
	pk := newSoftwareAuthenticator(t, "blkhole.example", "https://blkhole.example")
	if _, _, err := auth.FinishInviteRegistration(inv.Hash, chID, "Primary", pk.createAttestationResponse(t, creation.Response.Challenge, creation.Response.User.ID)); err != nil {
		t.Fatal(err)
	}

	// Start two concurrent login ceremonies while stored SignCount is 0.
	ch1, assert1, err := auth.BeginLogin("ari")
	if err != nil {
		t.Fatal(err)
	}
	ch2, assert2, err := auth.BeginLogin("ari")
	if err != nil {
		t.Fatal(err)
	}

	// Produce assertion 1 (counter=1) and assertion 2 (counter=2), then commit 2 before 1.
	resp1 := pk.createAssertionResponse(t, assert1.Response.Challenge)
	resp2 := pk.createAssertionResponse(t, assert2.Response.Challenge)

	if err := auth.FinishLogin("ari", ch2, resp2); err != nil {
		t.Fatalf("FinishLogin(counter=2): %v", err)
	}
	if err := auth.FinishLogin("ari", ch1, resp1); err != nil {
		t.Fatalf("FinishLogin(counter=1): %v", err)
	}

	_, storedAuth, _ := st.GetUser("ari")
	if got := storedAuth.WebAuthn.Passkeys[0].SignCount; got != 2 {
		t.Fatalf("SignCount after out-of-order login commits = %d, want 2 (no downgrade)", got)
	}
}
