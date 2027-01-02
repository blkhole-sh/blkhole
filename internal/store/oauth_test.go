package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
)

func openTestOAuthStore(t *testing.T, dir string, now func() time.Time) *Store {
	t.Helper()
	paths, err := ResolvePaths(dir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	st, err := Open(paths, Options{Now: now})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return st
}

func seedOAuthUser(t *testing.T, st *Store, username string) (string, uint64) {
	t.Helper()
	inv, err := st.CreateInvite(InviteNew, username, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if _, _, err := st.CompleteInviteRegistration(inv.Hash, username, "", config.PasskeyRecord{
		ID: "cred-" + username, Name: "Mac", PublicKey: "pk-" + username,
	}); err != nil {
		t.Fatalf("CompleteInviteRegistration: %v", err)
	}
	_, auth, err := st.GetUser(username)
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	return auth.WebAuthn.UserID, auth.AuthRevision
}

func TestOAuthGrantPersistenceRotationAndReplay(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	st := openTestOAuthStore(t, dir, clock)
	uid, rev := seedOAuthUser(t, st, "ari")

	r1 := "blkr_refresh_token_one_secret"
	grant := config.OAuthGrant{
		ID:               "g_1",
		ClientID:         "blkc_claude",
		ClientName:       "Claude",
		RefreshTokenHash: HashMCPToken(r1),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(30 * 24 * time.Hour),
		LastUsedAt:       now,
	}
	if err := st.AddOAuthGrant("ari", uid, rev, grant); err != nil {
		t.Fatalf("AddOAuthGrant: %v", err)
	}

	// auth.yml must persist only the SHA-256 hash, never the plaintext token.
	rawAuth, err := os.ReadFile(st.Paths().UserAuthPath("ari"))
	if err != nil {
		t.Fatalf("ReadFile auth.yml: %v", err)
	}
	if strings.Contains(string(rawAuth), r1) {
		t.Fatalf("auth.yml leaked plaintext refresh token")
	}
	if !strings.Contains(string(rawAuth), "sha256:") {
		t.Fatalf("auth.yml missing sha256 hash: %s", string(rawAuth))
	}

	// Simulate store restart and verify grant survives.
	st2 := openTestOAuthStore(t, dir, clock)

	// Wrong client_id fails with ErrOAuthClientMismatch without rotating or revoking.
	if _, _, _, err := st2.RotateOAuthRefreshToken("blkc_other", r1, "blkr_unused", now.Add(30*24*time.Hour)); !errors.Is(err, ErrOAuthClientMismatch) {
		t.Fatalf("wrong client_id err = %v, want ErrOAuthClientMismatch", err)
	}

	// Rotate r1 -> r2 -> r3.
	now = now.Add(time.Hour)
	r2 := "blkr_refresh_token_two_secret"
	user, auth, updated, err := st2.RotateOAuthRefreshToken("blkc_claude", r1, r2, now.Add(30*24*time.Hour))
	if err != nil {
		t.Fatalf("RotateOAuthRefreshToken r1->r2: %v", err)
	}
	if user != "ari" || updated.ID != "g_1" || auth.AuthRevision != 1 {
		t.Fatalf("unexpected rotation result: user=%q grant=%+v rev=%d", user, updated, auth.AuthRevision)
	}
	now = now.Add(time.Hour)
	r3 := "blkr_refresh_token_three_secret"
	if _, _, _, err := st2.RotateOAuthRefreshToken("blkc_claude", r2, r3, now.Add(30*24*time.Hour)); err != nil {
		t.Fatalf("RotateOAuthRefreshToken r2->r3: %v", err)
	}

	// Reopen store to prove multi-hop replay detection (r1 after r1->r2->r3) survives restarts.
	st3 := openTestOAuthStore(t, dir, clock)

	// Mismatched client_id replaying r1 MUST NOT revoke the grant or drop replay history.
	if _, _, _, err := st3.RotateOAuthRefreshToken("blkc_evil", r1, "blkr_evil", now.Add(30*24*time.Hour)); !errors.Is(err, ErrOAuthClientMismatch) {
		t.Fatalf("mismatched client replay err = %v, want ErrOAuthClientMismatch", err)
	}
	// Grant must still be intact after mismatched-client replay attempt; now replay r1 with matching client.
	if _, _, _, err := st3.RotateOAuthRefreshToken("blkc_claude", r1, "blkr_evil", now.Add(30*24*time.Hour)); !errors.Is(err, ErrOAuthReplay) {
		t.Fatalf("multi-hop replay r1 after restart err = %v, want ErrOAuthReplay", err)
	}

	// Replay MUST have revoked the grant, invalidating r3 as well.
	if _, _, _, err := st3.RotateOAuthRefreshToken("blkc_claude", r3, "blkr_r4", now.Add(30*24*time.Hour)); !errors.Is(err, ErrOAuthGrantNotFound) {
		t.Fatalf("r3 after replay revocation err = %v, want ErrOAuthGrantNotFound", err)
	}
}

func TestOAuthAddGrantChecksUserIDAndAuthRevisionAtomically(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	st := openTestOAuthStore(t, dir, func() time.Time { return now })
	uid, rev := seedOAuthUser(t, st, "ari")

	// Wrong UserID rejected atomically.
	grant := config.OAuthGrant{
		ID:               "g_bad_uid",
		ClientID:         "blkc_claude",
		RefreshTokenHash: HashMCPToken("blkr_bad_uid"),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(time.Hour),
	}
	if err := st.AddOAuthGrant("ari", "wrong-user-id", rev, grant); !errors.Is(err, ErrOAuthSessionStale) {
		t.Fatalf("wrong userID err = %v, want ErrOAuthSessionStale", err)
	}

	// ResetUserAuth + recovery bumps AuthRevision while restoring passkeys; stale rev must fail.
	recInv, err := st.ResetUserAuth("ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CompleteInviteRegistration(recInv.Hash, "ari", "", config.PasskeyRecord{
		ID: "cred-ari-2", Name: "Mac2", PublicKey: "pk-ari-2",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddOAuthGrant("ari", uid, rev, grant); !errors.Is(err, ErrOAuthSessionStale) {
		t.Fatalf("stale AuthRevision after reset+recovery err = %v, want ErrOAuthSessionStale", err)
	}
	_, auth, err := st.GetUser("ari")
	if err != nil {
		t.Fatal(err)
	}
	if len(auth.OAuth.Grants) != 0 {
		t.Fatalf("stale grant should not have been persisted, got %d grants", len(auth.OAuth.Grants))
	}
}

func TestOAuthReplayPersistenceFailureDisablesGrantImmediately(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod read-only directory test requires non-root POSIX filesystem")
	}

	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	st := openTestOAuthStore(t, dir, func() time.Time { return now })
	uid, rev := seedOAuthUser(t, st, "ari")

	r1, r2 := "blkr_fail_1", "blkr_fail_2"
	if err := st.AddOAuthGrant("ari", uid, rev, config.OAuthGrant{
		ID:               "g_fail",
		ClientID:         "blkc_claude",
		RefreshTokenHash: HashMCPToken(r1),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(24 * time.Hour),
		LastUsedAt:       now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.RotateOAuthRefreshToken("blkc_claude", r1, r2, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Make the user directory read-only so WriteFileAtomic fails during replay revocation.
	userDir := st.Paths().UserDir("ari")
	if err := os.Chmod(userDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(userDir, 0o755) })

	// Replay r1 must return an error wrapping ErrOAuthReplay AND the underlying write failure.
	_, _, _, err := st.RotateOAuthRefreshToken("blkc_claude", r1, "blkr_evil", now.Add(24*time.Hour))
	if !errors.Is(err, ErrOAuthReplay) || err == ErrOAuthReplay {
		t.Fatalf("replay during disk error = %v, want wrapped ErrOAuthReplay + write error", err)
	}

	// Compromised grant MUST be immediately unusable via GetUser (access token verification) and r2 refresh!
	_, auth, err := st.GetUser("ari")
	if err != nil {
		t.Fatal(err)
	}
	if len(auth.OAuth.Grants) != 0 {
		t.Fatalf("compromised grant still visible in GetUser: %+v", auth.OAuth.Grants)
	}
	if _, _, _, err := st.RotateOAuthRefreshToken("blkc_claude", r2, "blkr_r3", now.Add(24*time.Hour)); !errors.Is(err, ErrOAuthReplay) {
		t.Fatalf("r2 on pending-revoked grant = %v, want ErrOAuthReplay", err)
	}

	// Restore write permissions: retry commits revocation cleanly to disk and clears pending state.
	if err := os.Chmod(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, _, err = st.RotateOAuthRefreshToken("blkc_claude", r1, "blkr_evil2", now.Add(24*time.Hour))
	if !errors.Is(err, ErrOAuthReplay) || err != ErrOAuthReplay {
		t.Fatalf("replay after disk recovery = %v, want clean ErrOAuthReplay", err)
	}
	stReload := openTestOAuthStore(t, dir, func() time.Time { return now })
	_, authReload, err := stReload.GetUser("ari")
	if err != nil {
		t.Fatal(err)
	}
	if len(authReload.OAuth.Grants) != 0 {
		t.Fatalf("revocation was not persisted after disk recovery: %+v", authReload.OAuth.Grants)
	}
}

func TestOAuthExpiryResetAndDelete(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	st := openTestOAuthStore(t, dir, clock)
	uid, rev := seedOAuthUser(t, st, "ari")

	// Expired refresh token fails with ErrOAuthGrantExpired and is pruned.
	if err := st.AddOAuthGrant("ari", uid, rev, config.OAuthGrant{
		ID:               "g_exp",
		ClientID:         "blkc_chatgpt",
		RefreshTokenHash: HashMCPToken("blkr_exp"),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(time.Hour),
		LastUsedAt:       now,
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	if _, _, _, err := st.RotateOAuthRefreshToken("blkc_chatgpt", "blkr_exp", "blkr_new", now.Add(time.Hour)); !errors.Is(err, ErrOAuthGrantExpired) {
		t.Fatalf("expired token err = %v, want ErrOAuthGrantExpired", err)
	}

	// ResetUserAuth clears oauth.grants and bumps AuthRevision.
	if err := st.AddOAuthGrant("ari", uid, rev, config.OAuthGrant{
		ID:               "g_reset",
		ClientID:         "blkc_chatgpt",
		RefreshTokenHash: HashMCPToken("blkr_reset"),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(24 * time.Hour),
		LastUsedAt:       now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResetUserAuth("ari", time.Hour); err != nil {
		t.Fatalf("ResetUserAuth: %v", err)
	}
	_, auth, err := st.GetUser("ari")
	if err != nil {
		t.Fatal(err)
	}
	if len(auth.OAuth.Grants) != 0 || auth.AuthRevision != 2 {
		t.Fatalf("after ResetUserAuth: grants=%d rev=%d, want 0 and 2", len(auth.OAuth.Grants), auth.AuthRevision)
	}
	if _, _, _, err := st.RotateOAuthRefreshToken("blkc_chatgpt", "blkr_reset", "blkr_next", now.Add(24*time.Hour)); !errors.Is(err, ErrOAuthGrantNotFound) {
		t.Fatalf("refresh after ResetUserAuth err = %v, want ErrOAuthGrantNotFound", err)
	}

	// DeleteUser removes grants immediately.
	bobUID, bobRev := seedOAuthUser(t, st, "bob")
	if err := st.AddOAuthGrant("bob", bobUID, bobRev, config.OAuthGrant{
		ID:               "g_bob",
		ClientID:         "blkc_chatgpt",
		RefreshTokenHash: HashMCPToken("blkr_bob"),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(24 * time.Hour),
		LastUsedAt:       now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteUser("bob"); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if _, _, _, err := st.RotateOAuthRefreshToken("blkc_chatgpt", "blkr_bob", "blkr_bob2", now.Add(24*time.Hour)); !errors.Is(err, ErrOAuthGrantNotFound) {
		t.Fatalf("refresh after DeleteUser err = %v, want ErrOAuthGrantNotFound", err)
	}
}

func TestStoreLoadsExistingOAuthNamedUserWhileBlockingNewInvites(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.UserConfigPath("oauth")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.UserConfigPath("oauth"), []byte("settings:\n  timezone: UTC\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := Open(paths, Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatalf("Open with existing oauth user directory failed: %v", err)
	}
	if !st.UserExists("oauth") {
		t.Fatal("expected pre-existing oauth user directory to load")
	}
	if _, err := st.CreateInvite(InviteNew, "oauth", time.Hour); err == nil {
		t.Fatal("expected CreateInvite for reserved username oauth to fail")
	}
}
