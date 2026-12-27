package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/app"
	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/ipc"
	"github.com/blkhole-sh/blkhole/internal/store"
)

func shortSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "bh-cli-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "admin.sock")
}

func runCLI(t *testing.T, serveFn ServeFunc, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	r := &Runner{
		Stdout:    &outBuf,
		Stderr:    &errBuf,
		LookupEnv: func(string) (string, bool) { return "", false },
		Serve:     serveFn,
	}
	err = r.Execute(t.Context(), args)
	return outBuf.String(), errBuf.String(), err
}

func TestCLIServeFlagDispatchAndHelp(t *testing.T) {
	var got app.ServeFlags
	_, _, err := runCLI(t, func(f app.ServeFlags) error {
		got = f
		return nil
	}, "--data-dir", "/tmp/bh", "serve", "-p", "8080", "-u", "1.1.1.1:53")
	if err != nil {
		t.Fatalf("serve dispatch: %v", err)
	}
	if got.DataDir != "/tmp/bh" || got.Port != "8080" || got.Upstream != "1.1.1.1:53" {
		t.Fatalf("unexpected serve flags: %+v", got)
	}

	out, _, err := runCLI(t, nil, "--help")
	if err != nil || !strings.Contains(out, "blkhole") || !strings.Contains(out, "user (alias: u)") {
		t.Fatalf("root help failed: out=%q err=%v", out, err)
	}

	// Trailing --help after another flag must exit cleanly (nil error), not return flag.ErrHelp.
	for _, helpArgs := range [][]string{
		{"serve", "-p", "8080", "--help"},
		{"u", "new", "--qr", "--help"},
		{"u", "reset", "ari", "--auth", "--help"},
	} {
		if _, _, err := runCLI(t, func(app.ServeFlags) error { return nil }, helpArgs...); err != nil {
			t.Fatalf("trailing help %v returned error: %v", helpArgs, err)
		}
	}
}

func TestCLIConfigValidateOffline(t *testing.T) {
	dir := t.TempDir()
	paths, err := store.ResolvePaths(dir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ConfigPath, config.DefaultConfigYAML(), 0o644); err != nil {
		t.Fatal(err)
	}

	out, _, err := runCLI(t, nil, "--data-dir", dir, "config", "validate")
	if err != nil || !strings.Contains(out, "Config valid (5 global lists, 0 users)") {
		t.Fatalf("validate valid config: out=%q err=%v", out, err)
	}

	// Valid per-user config/users/<name>/config.yml is counted and validated.
	if err := os.MkdirAll(paths.UserDir("ari"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.UserConfigPath("ari"), []byte("settings:\n  timezone: UTC\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err = runCLI(t, nil, "--data-dir", dir, "config", "validate")
	if err != nil || !strings.Contains(out, "Config valid (5 global lists, 1 users)") {
		t.Fatalf("validate with user: out=%q err=%v", out, err)
	}

	// Invalid user config fails offline validation with config/users/<name>/config.yml path.
	if err := os.WriteFile(paths.UserConfigPath("ari"), []byte("bad_user_key: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, nil, "--data-dir", dir, "config", "validate"); err == nil || !strings.Contains(err.Error(), "config/users/ari/config.yml") {
		t.Fatalf("expected invalid user config error, got %v", err)
	}
	if err := os.RemoveAll(paths.UserDir("ari")); err != nil {
		t.Fatal(err)
	}

	// Unknown field in global config fails offline validation with contextual line/column error.
	if err := os.WriteFile(paths.ConfigPath, []byte("bad_key: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, nil, "--data-dir", dir, "config", "validate"); err == nil || !strings.Contains(err.Error(), "bad_key") {
		t.Fatalf("expected unknown field error, got %v", err)
	}

	// Legacy layout inside <data-dir> fails fast unless --config explicitly targets <data-dir>/config.yml.
	legacyDir := t.TempDir()
	legacyCfg := filepath.Join(legacyDir, "config.yml")
	if err := os.WriteFile(legacyCfg, config.DefaultConfigYAML(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, nil, "--data-dir", legacyDir, "config", "validate"); !errors.Is(err, store.ErrLegacyLayout) {
		t.Fatalf("validate legacy layout = %v, want ErrLegacyLayout", err)
	}
	if out, _, err := runCLI(t, nil, "--data-dir", legacyDir, "--config", legacyCfg, "config", "validate"); err != nil || !strings.Contains(out, "Config valid (5 global lists, 0 users)") {
		t.Fatalf("validate explicit --config at <data-dir>/config.yml: out=%q err=%v", out, err)
	}
}

func TestCLILiveIPCCommandsAndQR(t *testing.T) {
	dir := t.TempDir()
	sock := shortSocket(t)
	paths, err := store.ResolvePaths(dir, "", sock, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(paths, store.Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}

	// Before server starts, `u new` fails cleanly explaining server must run.
	if _, _, err := runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "new", "ari"); !errors.Is(err, ipc.ErrServerNotRunning) {
		t.Fatalf("u new while stopped = %v, want ErrServerNotRunning", err)
	}

	// Start IPC server.
	srv := ipc.NewServer(ipc.ServerConfig{
		SocketPath: sock,
		BaseURL:    "https://blkhole.sh",
		Mode:       "standalone",
		Domain:     "blkhole.sh",
	}, st)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Close(ctx)
	})

	// `blkhole status`
	out, _, err := runCLI(t, nil, "--data-dir", dir, "--socket", sock, "status")
	if err != nil || !strings.Contains(out, "Domain:         blkhole.sh") {
		t.Fatalf("status: out=%q err=%v", out, err)
	}

	// `blkhole u new ari --qr --ttl 1h` (positional username before flags!)
	out, _, err = runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "new", "ari", "--qr", "--ttl", "1h")
	if err != nil {
		t.Fatalf("u new ari --qr: %v", err)
	}

	// Extract invite URL and assert the rendered QR grid matches RenderTerminalQR exactly.
	var inviteURL string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "Link:") {
			inviteURL = strings.TrimSpace(strings.TrimPrefix(line, "Link:"))
			break
		}
	}
	if !strings.HasPrefix(inviteURL, "https://blkhole.sh/i/") {
		t.Fatalf("expected invite URL in output:\n%s", out)
	}
	wantQR, err := RenderTerminalQR(inviteURL)
	if err != nil {
		t.Fatalf("RenderTerminalQR: %v", err)
	}
	qrLines := strings.Split(strings.TrimSuffix(wantQR, "\n"), "\n")
	if len(qrLines) < 10 {
		t.Fatalf("expected multi-row QR grid, got %d rows", len(qrLines))
	}
	rowWidth := len([]rune(qrLines[0]))
	for i, row := range qrLines {
		if len([]rune(row)) != rowWidth {
			t.Fatalf("QR row %d width = %d, want uniform %d", i, len([]rune(row)), rowWidth)
		}
	}
	if !strings.Contains(out, wantQR) {
		t.Fatalf("expected exact rendered QR grid in CLI output:\n%s", out)
	}

	// Sub-second positive --ttl values must be rejected rather than truncated to 0 (default 24h).
	if _, _, err := runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "new", "bob", "--ttl", "500ms"); err == nil || !strings.Contains(err.Error(), "at least 1s") {
		t.Fatalf("u new --ttl 500ms = %v, want sub-second error", err)
	}

	// `--` terminator must keep dash-prefixed tokens strictly positional.
	if _, _, err := runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "new", "--", "--ttl", "1h"); err == nil || !strings.Contains(err.Error(), "at most one username") {
		t.Fatalf("u new -- --ttl 1h = %v, want too-many-args error", err)
	}

	// Extract invite hash and finish registration in store so we can test list, reset, reload, remove.
	invites := st.ListInvites()
	if len(invites) != 1 {
		t.Fatalf("expected 1 active invite, got %d", len(invites))
	}
	if _, _, err := st.CompleteInviteRegistration(invites[0].Hash, "", "", config.PasskeyRecord{ID: "pk1", Name: "Mac", PublicKey: "pk"}); err != nil {
		t.Fatal(err)
	}
	origHash, err := st.AddDevice("ari", "macbook", config.OSMacOS)
	if err != nil {
		t.Fatal(err)
	}

	// `u reset -- --all ari` must treat `--all` as a positional arg and NOT delete ari.
	if _, _, err := runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "reset", "--", "--all", "ari"); err == nil || !strings.Contains(err.Error(), "expected exactly one username") {
		t.Fatalf("u reset -- --all ari = %v, want single-username error", err)
	}
	if !st.UserExists("ari") {
		t.Fatal("ari must not be deleted when --all follows --")
	}

	// Sub-second --ttl must also be rejected for both reset modes.
	for _, flagMode := range []string{"--auth", "--all"} {
		if _, _, err := runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "reset", "ari", flagMode, "--ttl", "500ms"); err == nil || !strings.Contains(err.Error(), "at least 1s") {
			t.Fatalf("u reset %s --ttl 500ms = %v, want sub-second error", flagMode, err)
		}
	}

	// `blkhole u ls`
	out, _, err = runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "ls")
	if err != nil || !strings.Contains(out, "ari\t1\t1\ttrue") {
		t.Fatalf("u ls: out=%q err=%v", out, err)
	}

	// `blkhole u reset ari --auth` preserves device hash and issues recovery link.
	out, _, err = runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "reset", "ari", "--auth")
	if err != nil || !strings.Contains(out, "Mode:    reset_auth") {
		t.Fatalf("u reset --auth: out=%q err=%v", out, err)
	}
	_, auth, _ := st.GetUser("ari")
	if auth.Devices["macbook"] != origHash || len(auth.WebAuthn.Passkeys) != 0 {
		t.Fatalf("reset --auth corrupted auth state: %+v", auth)
	}

	// `blkhole reload` (top-level alias)
	out, _, err = runCLI(t, nil, "--data-dir", dir, "--socket", sock, "reload")
	if err != nil || !strings.Contains(out, "Configuration reloaded.") {
		t.Fatalf("reload: out=%q err=%v", out, err)
	}

	// `blkhole u reset ari --all` deletes user and issues fresh invite.
	out, _, err = runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "reset", "ari", "--all")
	if err != nil || !strings.Contains(out, "Mode:    new") || st.UserExists("ari") {
		t.Fatalf("u reset --all: out=%q err=%v exists=%v", out, err, st.UserExists("ari"))
	}
}

func TestCLIOfflineFallbackAndFlockGuard(t *testing.T) {
	dir := t.TempDir()
	sock := shortSocket(t)
	paths, err := store.ResolvePaths(dir, "", sock, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}

	// Seed one persisted user on disk, then simulate stopped server (no socket running).
	st, err := store.Open(paths, store.Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if _, _, err := st.CompleteInviteRegistration(inv.Hash, "", "", config.PasskeyRecord{ID: "pk1", Name: "Mac", PublicKey: "pk"}); err != nil {
		t.Fatal(err)
	}

	// While blkhole.lock is held by another process without a reachable socket, offline CLI must refuse.
	lock, err := store.AcquireProcessLock(paths.LockPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "ls"); !errors.Is(err, store.ErrProcessLocked) {
		t.Fatalf("offline u ls while locked = %v, want ErrProcessLocked", err)
	}
	if _, _, err := runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "rm", "ari"); !errors.Is(err, store.ErrProcessLocked) {
		t.Fatalf("offline u rm while locked = %v, want ErrProcessLocked", err)
	}
	_ = lock.Release()

	// Once lock is released, offline `u ls` and `u rm` work safely on disk.
	out, _, err := runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "ls")
	if err != nil || !strings.Contains(out, "ari\t0\t1\ttrue") {
		t.Fatalf("offline u ls: out=%q err=%v", out, err)
	}
	out, _, err = runCLI(t, nil, "--data-dir", dir, "--socket", sock, "u", "rm", "ari")
	if err != nil || !strings.Contains(out, `Removed user "ari".`) {
		t.Fatalf("offline u rm: out=%q err=%v", out, err)
	}
	if _, err := os.Stat(paths.UserDir("ari")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected config/users/ari dir deleted offline, err=%v", err)
	}
}
