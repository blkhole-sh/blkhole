package store

import (
	"errors"
	"os"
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

func seedOAuthUser(t *testing.T, st *Store, username string) {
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
}

func TestOAuthGrantPersistenceRotationAndReplay(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	st := openTestOAuthStore(t, dir, clock)
	seedOAuthUser(t, st, "ari")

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
	if err := st.AddOAuthGrant("ari", grant); err != nil {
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

	// Rotate r1 -> r2.
	now = now.Add(time.Hour)
	r2 := "blkr_refresh_token_two_secret"
	user, auth, updated, err := st2.RotateOAuthRefreshToken("blkc_claude", r1, r2, now.Add(30*24*time.Hour))
	if err != nil {
		t.Fatalf("RotateOAuthRefreshToken r1->r2: %v", err)
	}
	if user != "ari" || updated.ID != "g_1" || auth.AuthRevision != 1 {
		t.Fatalf("unexpected rotation result: user=%q grant=%+v rev=%d", user, updated, auth.AuthRevision)
	}

	// Reopen store to prove replay detection works even across restarts.
	st3 := openTestOAuthStore(t, dir, clock)
	if _, _, _, err := st3.RotateOAuthRefreshToken("blkc_claude", r1, "blkr_evil", now.Add(30*24*time.Hour)); !errors.Is(err, ErrOAuthReplay) {
		t.Fatalf("replay r1 after restart err = %v, want ErrOAuthReplay", err)
	}

	// Replay MUST have revoked the grant, invalidating r2 as well.
	if _, _, _, err := st3.RotateOAuthRefreshToken("blkc_claude", r2, "blkr_r3", now.Add(30*24*time.Hour)); !errors.Is(err, ErrOAuthGrantNotFound) {
		t.Fatalf("r2 after replay revocation err = %v, want ErrOAuthGrantNotFound", err)
	}
}

func TestOAuthMultiHopReplayExpiryResetAndDelete(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	st := openTestOAuthStore(t, dir, clock)
	seedOAuthUser(t, st, "ari")

	// Multi-hop replay: r1 -> r2 -> r3, then replay r1 revokes the grant.
	r1, r2, r3 := "blkr_hop_1", "blkr_hop_2", "blkr_hop_3"
	if err := st.AddOAuthGrant("ari", config.OAuthGrant{
		ID:               "g_hop",
		ClientID:         "blkc_chatgpt",
		ClientName:       "ChatGPT",
		RefreshTokenHash: HashMCPToken(r1),
		Scope:            "mcp",
		CreatedAt:        now,
		ExpiresAt:        now.Add(24 * time.Hour),
		LastUsedAt:       now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.RotateOAuthRefreshToken("blkc_chatgpt", r1, r2, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.RotateOAuthRefreshToken("blkc_chatgpt", r2, r3, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.RotateOAuthRefreshToken("blkc_chatgpt", r1, "blkr_evil", now.Add(24*time.Hour)); !errors.Is(err, ErrOAuthReplay) {
		t.Fatalf("multi-hop replay err = %v, want ErrOAuthReplay", err)
	}
	if _, _, _, err := st.RotateOAuthRefreshToken("blkc_chatgpt", r3, "blkr_r4", now.Add(24*time.Hour)); !errors.Is(err, ErrOAuthGrantNotFound) {
		t.Fatalf("r3 after multi-hop replay err = %v, want ErrOAuthGrantNotFound", err)
	}

	// Expired refresh token fails with ErrOAuthGrantExpired and is pruned.
	if err := st.AddOAuthGrant("ari", config.OAuthGrant{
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
	if err := st.AddOAuthGrant("ari", config.OAuthGrant{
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
	seedOAuthUser(t, st, "bob")
	if err := st.AddOAuthGrant("bob", config.OAuthGrant{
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
