package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
)

func testPaths(t *testing.T) Paths {
	t.Helper()
	dir := t.TempDir()
	p, err := ResolvePaths(dir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	return p
}

func samplePasskey(id, name string) config.PasskeyRecord {
	return config.PasskeyRecord{
		ID:             id,
		Name:           name,
		PublicKey:      "pk-" + id,
		SignCount:      1,
		BackupEligible: true,
		BackupState:    true,
		Transports:     []string{"internal"},
	}
}

func TestPathsAndSessionKey(t *testing.T) {
	dir := t.TempDir()

	// Verify default layout paths and per-user helpers.
	def, err := ResolvePaths(dir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("ResolvePaths(default): %v", err)
	}
	if def.ConfigDir != filepath.Join(dir, "config") ||
		def.ConfigPath != filepath.Join(dir, "config", "config.yml") ||
		def.ListsDir != filepath.Join(dir, "config", "lists") ||
		def.UsersDir != filepath.Join(dir, "config", "users") ||
		def.LogsDir != filepath.Join(dir, "logs") ||
		def.TLSACMEDir != filepath.Join(dir, "tls", "acme") ||
		def.TLSCADir != filepath.Join(dir, "tls", "ca") ||
		def.SocketPath != filepath.Join(dir, "admin.sock") ||
		def.LockPath != filepath.Join(dir, "blkhole.lock") ||
		def.SessionKeyPath != filepath.Join(dir, "session.key") {
		t.Fatalf("unexpected default resolved paths: %+v", def)
	}
	if def.UserDir("ari") != filepath.Join(dir, "config", "users", "ari") ||
		def.UserConfigPath("ari") != filepath.Join(dir, "config", "users", "ari", "config.yml") ||
		def.UserAuthPath("ari") != filepath.Join(dir, "config", "users", "ari", "auth.yml") ||
		def.UserListsDir("ari") != filepath.Join(dir, "config", "users", "ari", "lists") ||
		def.UserLogsDir("ari") != filepath.Join(dir, "logs", "ari") {
		t.Fatalf("unexpected user helper paths for ari: dir=%q cfg=%q auth=%q lists=%q logs=%q",
			def.UserDir("ari"), def.UserConfigPath("ari"), def.UserAuthPath("ari"), def.UserListsDir("ari"), def.UserLogsDir("ari"))
	}

	env := map[string]string{
		"BLKHOLE_DATA_DIR": dir,
		"BLKHOLE_CONFIG":   filepath.Join(dir, "custom", "config.yml"),
		"BLKHOLE_SOCKET":   filepath.Join(dir, "run", "admin.sock"),
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }

	p, err := ResolvePaths("", "", "", lookup)
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if p.ConfigPath != filepath.Join(dir, "custom", "config.yml") || p.SocketPath != filepath.Join(dir, "run", "admin.sock") {
		t.Fatalf("unexpected resolved paths: %+v", p)
	}

	// First run generates session.key with 0600 permissions.
	key1, err := LoadOrCreateSessionKey(p.SessionKeyPath, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("LoadOrCreateSessionKey(create): %v", err)
	}
	if len(key1) != 32 {
		t.Fatalf("key length = %d, want 32", len(key1))
	}
	info, err := os.Stat(p.SessionKeyPath)
	if err != nil {
		t.Fatalf("stat session.key: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("session.key perms = %o, want 0600", info.Mode().Perm())
	}

	// Second run loads the exact same persisted key.
	key2, err := LoadOrCreateSessionKey(p.SessionKeyPath, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("LoadOrCreateSessionKey(reload): %v", err)
	}
	if !slices.Equal(key1, key2) {
		t.Fatal("reloaded session key differs from generated key")
	}

	// Explicit BLKHOLE_SECRET overrides persisted file.
	overrideHex := strings.Repeat("ab", 32)
	key3, err := LoadOrCreateSessionKey(p.SessionKeyPath, func(k string) (string, bool) {
		if k == "BLKHOLE_SECRET" {
			return overrideHex, true
		}
		return "", false
	})
	if err != nil || len(key3) != 32 || key3[0] != 0xab {
		t.Fatalf("BLKHOLE_SECRET override failed: len=%d err=%v", len(key3), err)
	}
}

func TestProcessLockContention(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "blkhole.lock")

	first, err := AcquireProcessLock(lockPath)
	if err != nil {
		t.Fatalf("first AcquireProcessLock: %v", err)
	}

	// Second concurrent acquisition must fail immediately with ErrProcessLocked.
	if _, err := AcquireProcessLock(lockPath); !errors.Is(err, ErrProcessLocked) {
		t.Fatalf("second AcquireProcessLock = %v, want ErrProcessLocked", err)
	}

	if err := first.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}

	// After release, re-acquiring succeeds.
	second, err := AcquireProcessLock(lockPath)
	if err != nil {
		t.Fatalf("third AcquireProcessLock after release: %v", err)
	}
	_ = second.Release()
}

func TestBootstrapAutoSeedAndRestart(t *testing.T) {
	paths := testPaths(t)

	s, err := Open(paths, Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatalf("Open(autoSeed): %v", err)
	}
	if _, err := os.Stat(paths.ConfigPath); err != nil {
		t.Fatalf("starter config.yml not created: %v", err)
	}
	if len(s.GlobalConfig().Lists) != 5 {
		t.Fatalf("expected 5 seed lists, got %d", len(s.GlobalConfig().Lists))
	}

	// Register a user and add a device, then reopen from disk.
	inv, err := s.CreateInvite(InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	username, token, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk1", "MacBook"))
	if err != nil || username != "ari" || !strings.HasPrefix(token, "blk_") {
		t.Fatalf("CompleteInviteRegistration: user=%q token=%q err=%v", username, token, err)
	}
	devHash, err := s.AddDevice("ari", "macbook", config.OSMacOS)
	if err != nil || len(devHash) != 8 {
		t.Fatalf("AddDevice: hash=%q err=%v", devHash, err)
	}

	// Verify user directory, auth.yml header, and 0600 perms on auth.yml and config.yml.
	if info, err := os.Stat(paths.UserDir("ari")); err != nil || !info.IsDir() {
		t.Fatalf("config/users/ari dir missing: info=%v err=%v", info, err)
	}
	authBytes, err := os.ReadFile(paths.UserAuthPath("ari"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(authBytes), config.AuthFileHeader) {
		t.Fatalf("missing AuthFileHeader in config/users/ari/auth.yml")
	}
	if info, err := os.Stat(paths.UserAuthPath("ari")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config/users/ari/auth.yml perms = %v, err = %v", info.Mode().Perm(), err)
	}
	if info, err := os.Stat(paths.UserConfigPath("ari")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config/users/ari/config.yml perms = %v, err = %v", info.Mode().Perm(), err)
	}

	// Reopen a fresh Store against the same directory and confirm state persisted cleanly.
	s2, err := Open(paths, Options{})
	if err != nil {
		t.Fatalf("reopen Store: %v", err)
	}
	cfg, auth, err := s2.GetUser("ari")
	if err != nil {
		t.Fatalf("GetUser after reopen: %v", err)
	}
	if cfg.Devices["macbook"] != config.OSMacOS || auth.Devices["macbook"] != devHash {
		t.Fatalf("reopened device mismatch: cfg=%+v auth=%+v", cfg.Devices, auth.Devices)
	}
	if gotUser, ok := s2.AuthenticateMCPToken(token); !ok || gotUser != "ari" {
		t.Fatalf("MCP token auth failed after reopen: user=%q ok=%v", gotUser, ok)
	}
}

func TestInviteDoubleRedemptionAndUsernameRace(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	s, err := Open(paths, Options{Now: nowFn})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 16 goroutines race to redeem the exact same invite -> exactly 1 winner.
	inv, err := s.CreateInvite(InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const workers = 16
	var winners atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, _, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey(fmt.Sprintf("pk-%d", idx), "Touch ID"))
			if err == nil {
				winners.Add(1)
			} else if !errors.Is(err, ErrInviteInvalid) {
				t.Errorf("unexpected error on losing invite race: %v", err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("double-redemption winners = %d, want 1", winners.Load())
	}

	// 2. 16 different open invites race to claim the same username "bob" -> exactly 1 winner; losing invites restored.
	openInvites := make([]Invite, workers)
	for i := range workers {
		openInvites[i], err = s.CreateInvite(InviteNew, "", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
	}
	winners.Store(0)
	var existsErrs atomic.Int32
	start2 := make(chan struct{})
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start2
			_, _, err := s.CompleteInviteRegistration(openInvites[idx].Hash, "bob", "", samplePasskey(fmt.Sprintf("bob-%d", idx), "Key"))
			if err == nil {
				winners.Add(1)
			} else if errors.Is(err, ErrUserExists) {
				existsErrs.Add(1)
			} else {
				t.Errorf("unexpected error on username race: %v", err)
			}
		}(i)
	}
	close(start2)
	wg.Wait()
	if winners.Load() != 1 || existsErrs.Load() != workers-1 {
		t.Fatalf("username race: winners=%d existsErrs=%d, want 1 and %d", winners.Load(), existsErrs.Load(), workers-1)
	}
	if remaining := len(s.ListInvites()); remaining != workers-1 {
		t.Fatalf("expected %d restored invites after username collision, got %d", workers-1, remaining)
	}

	// 3. Expired invite is rejected cleanly.
	expInv, err := s.CreateInvite(InviteNew, "charlie", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	clockMu.Lock()
	now = now.Add(11 * time.Minute)
	clockMu.Unlock()
	if _, ok := s.PeekInvite(expInv.Hash); ok {
		t.Fatal("expired invite should not be peekable")
	}
	if _, _, err := s.CompleteInviteRegistration(expInv.Hash, "", "", samplePasskey("c1", "Key")); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("expired invite error = %v, want ErrInviteInvalid", err)
	}
}

func TestResetAuthAndResetAll(t *testing.T) {
	paths := testPaths(t)
	s, err := Open(paths, Options{})
	if err != nil {
		t.Fatal(err)
	}

	inv, _ := s.CreateInvite(InviteNew, "ari", time.Hour)
	_, oldToken, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("old-pk", "Old Mac"))
	if err != nil {
		t.Fatal(err)
	}
	origHash, err := s.AddDevice("ari", "iphone", config.OSIOS)
	if err != nil {
		t.Fatal(err)
	}
	_, origAuth, _ := s.GetUser("ari")

	// Reset auth: clears MCP token & passkeys, preserves device hash, user_id, and ari.yml.
	recInv, err := s.ResetUserAuth("ari", time.Hour)
	if err != nil {
		t.Fatalf("ResetUserAuth: %v", err)
	}
	if recInv.Mode != InviteResetAuth || recInv.Username != "ari" {
		t.Fatalf("unexpected recovery invite: %+v", recInv)
	}
	if _, ok := s.AuthenticateMCPToken(oldToken); ok {
		t.Fatal("old MCP token should be invalid immediately after ResetUserAuth")
	}

	// Complete recovery: new passkey + new MCP token, device hash & WebAuthn user_id intact.
	_, newToken, err := s.CompleteInviteRegistration(recInv.Hash, "", "", samplePasskey("new-pk", "New iPhone"))
	if err != nil {
		t.Fatalf("CompleteInviteRegistration(recovery): %v", err)
	}
	cfg, auth, err := s.GetUser("ari")
	if err != nil {
		t.Fatal(err)
	}
	if auth.Devices["iphone"] != origHash || cfg.Devices["iphone"] != config.OSIOS {
		t.Fatalf("device hash/config lost during reset --auth: hash=%q want=%q", auth.Devices["iphone"], origHash)
	}
	if auth.WebAuthn.UserID != origAuth.WebAuthn.UserID {
		t.Fatalf("webauthn user_id changed during reset --auth")
	}
	if len(auth.WebAuthn.Passkeys) != 1 || auth.WebAuthn.Passkeys[0].ID != "new-pk" {
		t.Fatalf("unexpected passkeys after recovery: %+v", auth.WebAuthn.Passkeys)
	}
	if u, ok := s.AuthenticateMCPToken(newToken); !ok || u != "ari" {
		t.Fatal("new MCP token did not authenticate")
	}

	// Seed a dummy log file and user lists dir and verify ResetUserAll wipes config/users/<name>/ and logs/<name>/.
	if err := os.MkdirAll(paths.UserListsDir("ari"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.UserListsDir("ari"), "custom.hosts"), []byte("0.0.0.0 a.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.UserLogsDir("ari"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.UserLogsDir("ari"), "2026-12-21.parquet"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var deletedHookUser string
	s.SetOnUserDeleted(func(u string) { deletedHookUser = u })

	freshInv, err := s.ResetUserAll("ari", time.Hour)
	if err != nil {
		t.Fatalf("ResetUserAll: %v", err)
	}
	if freshInv.Mode != InviteNew || freshInv.Username != "ari" {
		t.Fatalf("unexpected reset --all invite: %+v", freshInv)
	}
	if deletedHookUser != "ari" || s.UserExists("ari") {
		t.Fatalf("expected user ari deleted and hook called (hook=%q)", deletedHookUser)
	}
	if _, err := os.Stat(paths.UserDir("ari")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected config/users/ari dir removed, err=%v", err)
	}
	if _, err := os.Stat(paths.UserLogsDir("ari")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected user logs dir removed, err=%v", err)
	}
}

func TestDeviceRemovalCleansSchedulesAndLastPasskeyGuard(t *testing.T) {
	paths := testPaths(t)
	s, err := Open(paths, Options{})
	if err != nil {
		t.Fatal(err)
	}

	inv, _ := s.CreateInvite(InviteNew, "ari", time.Hour)
	_, _, err = s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk-1", "MacBook"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDevice("ari", "macbook", config.OSMacOS); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDevice("ari", "iphone", config.OSIOS); err != nil {
		t.Fatal(err)
	}

	// Add two schedules: one referencing both devices, one referencing only iphone.
	err = s.UpdateUserConfig("ari", func(c *config.UserConfig) error {
		c.Schedules = map[string]config.ScheduleDef{
			"work": {
				Devices: config.DeviceTargets{Names: []string{"macbook", "iphone"}},
				Lists:   []string{"ads"},
				When:    map[string]string{"mon": "09:00-17:00"},
			},
			"detox": {
				Devices: config.DeviceTargets{Names: []string{"iphone"}},
				Lists:   []string{"social"},
				When:    map[string]string{"sat": "24h"},
			},
		}
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateUserConfig: %v", err)
	}

	// Invalid mutation must fail without altering disk or memory.
	beforeDisk, _ := os.ReadFile(paths.UserConfigPath("ari"))
	err = s.UpdateUserConfig("ari", func(c *config.UserConfig) error {
		c.Baseline = &[]string{"does-not-exist"}
		return nil
	})
	if err == nil {
		t.Fatal("expected validation failure for unknown baseline list")
	}
	afterDisk, _ := os.ReadFile(paths.UserConfigPath("ari"))
	if string(beforeDisk) != string(afterDisk) {
		t.Fatal("failed UpdateUserConfig modified file on disk")
	}

	// Remove iphone: work keeps [macbook], detox is cleaned up, auth.yml drops iphone hash.
	if err := s.RemoveDevice("ari", "iphone"); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	cfg, auth, _ := s.GetUser("ari")
	if _, ok := auth.Devices["iphone"]; ok {
		t.Fatal("iphone hash still present in auth.yml")
	}
	if _, ok := cfg.Schedules["detox"]; ok {
		t.Fatal("empty schedule detox should have been removed")
	}
	if !slices.Equal(cfg.Schedules["work"].Devices.Names, []string{"macbook"}) {
		t.Fatalf("work devices = %v, want [macbook]", cfg.Schedules["work"].Devices.Names)
	}

	// Last passkey cannot be removed until a second passkey is added.
	if err := s.RemovePasskey("ari", "pk-1"); !errors.Is(err, ErrLastPasskey) {
		t.Fatalf("RemovePasskey(last) = %v, want ErrLastPasskey", err)
	}
	if err := s.UpdatePasskeys("ari", func(wa *config.WebAuthnAuth) error {
		wa.Passkeys = append(wa.Passkeys, samplePasskey("pk-2", "iPhone"))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemovePasskey("ari", "pk-1"); err != nil {
		t.Fatalf("RemovePasskey(with 2 keys): %v", err)
	}

	// Temporary download token is reusable within TTL.
	dl, err := s.CreateDownloadToken("ari", "macbook", time.Minute)
	if err != nil {
		t.Fatalf("CreateDownloadToken: %v", err)
	}
	for range 3 {
		got, ok := s.LookupDownloadToken(dl.Token)
		if !ok || got.Username != "ari" || got.DeviceName != "macbook" {
			t.Fatalf("LookupDownloadToken failed: %+v ok=%v", got, ok)
		}
	}
}

func TestConcurrentReadsWritesAndDeletesRace(t *testing.T) {
	paths := testPaths(t)
	var changes atomic.Int32
	s, err := Open(paths, Options{
		AutoSeedConfig: true,
		OnChange:       func() { changes.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed 4 users.
	for i := range 4 {
		u := fmt.Sprintf("user%d", i)
		inv, err := s.CreateInvite(InviteNew, u, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk-"+u, "Key")); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	// Concurrent readers, config writers, token rotators, and one deleter.
	for i := range 4 {
		u := fmt.Sprintf("user%d", i)
		wg.Add(3)
		go func() {
			defer wg.Done()
			for range 15 {
				_ = s.SnapshotUsers()
				_ = s.GlobalConfig()
				_, _ = s.AuthenticateMCPToken("blk_invalid")
			}
		}()
		go func() {
			defer wg.Done()
			for j := range 5 {
				_ = s.UpdateUserConfig(u, func(c *config.UserConfig) error {
					c.Settings.Timezone = "UTC"
					if j%2 == 0 {
						c.Settings.Timezone = "Europe/Berlin"
					}
					return nil
				})
				_, _ = s.RegenerateMCPToken(u)
			}
		}()
		go func() {
			defer wg.Done()
			for j := range 3 {
				_, _ = s.AddDevice(u, fmt.Sprintf("dev-%d", j), config.OSLinux)
			}
			_ = s.ReloadConfig()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(5 * time.Millisecond)
		_ = s.DeleteUser("user3")
	}()
	wg.Wait()

	if s.UserExists("user3") {
		t.Fatal("user3 should remain deleted after concurrent mutations")
	}
	if _, err := os.Stat(paths.UserConfigPath("user3")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("user3.yml should not have been resurrected on disk, err=%v", err)
	}
}

func TestWatcherAtomicRenameReloadAndSelfWriteDedup(t *testing.T) {
	paths := testPaths(t)

	// Prepare a local list directory referenced from config/config.yml.
	listsDir := paths.ListsDir
	if err := os.MkdirAll(listsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localListPath := filepath.Join(listsDir, "custom.hosts")
	if err := os.WriteFile(localListPath, []byte("0.0.0.0 a.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	initialCfg := "settings:\n  upstream: 9.9.9.9:53\nlists:\n  custom: ./lists/custom.hosts\nbaseline: [custom]\n"
	if err := WriteFileAtomic(paths.ConfigPath, []byte(initialCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	var onChangeCount atomic.Int32
	s, err := Open(paths, Options{
		OnChange: func() { onChangeCount.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Register user ari.
	inv, _ := s.CreateInvite(InviteNew, "ari", time.Hour)
	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk1", "Mac")); err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(s, 40*time.Millisecond)
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	errCh := make(chan error, 8)
	w.onReloadErr = func(_ string, err error) { errCh <- err }

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w.Start(ctx)
	defer func() { _ = w.Close() }()

	// Wait briefly for OS watch registration to settle.
	time.Sleep(50 * time.Millisecond)

	// 1. Atomic rename edit of config.yml triggers debounced reload.
	updatedCfg := "settings:\n  upstream: 1.1.1.1:53\nlists:\n  custom: ./lists/custom.hosts\nbaseline: [custom]\n"
	if err := WriteFileAtomic(paths.ConfigPath, []byte(updatedCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return s.GlobalConfig().Settings.EffectiveUpstream() == "1.1.1.1:53"
	}, "config.yml atomic rename did not reload upstream")

	// 2. Invalid config.yml edit reports error and preserves previous valid config (1.1.1.1:53).
	if err := WriteFileAtomic(paths.ConfigPath, []byte("bogus_unknown_key: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected reload error callback on invalid config.yml")
	}
	if s.GlobalConfig().Settings.EffectiveUpstream() != "1.1.1.1:53" {
		t.Fatalf("invalid config overwrote valid upstream: %s", s.GlobalConfig().Settings.EffectiveUpstream())
	}

	// 3. Local list file edit triggers OnChange without changing config.yml.
	beforeListChange := onChangeCount.Load()
	if err := WriteFileAtomic(localListPath, []byte("0.0.0.0 b.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return onChangeCount.Load() > beforeListChange
	}, "local list file change did not trigger OnChange")

	// 4. External edit to config/users/ari/config.yml reloads and generates a hash for a newly added device.
	beforeExt := onChangeCount.Load()
	extUserYAML := "settings:\n  timezone: America/New_York\n  logging: true\ndevices:\n  laptop: linux\n"
	if err := WriteFileAtomic(paths.UserConfigPath("ari"), []byte(extUserYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		cfg, auth, err := s.GetUser("ari")
		return err == nil &&
			cfg.Settings.EffectiveTimezone() == "America/New_York" &&
			auth.Devices["laptop"] != "" &&
			onChangeCount.Load() > beforeExt
	}, "external edit to config/users/ari/config.yml did not reload and notify")

	// 5. Server self-write via UpdateUserConfig triggers exactly 1 OnChange (no fsnotify loop!).
	beforeSelf := onChangeCount.Load()
	if err := s.UpdateUserConfig("ari", func(c *config.UserConfig) error {
		c.Settings.Timezone = "Europe/Berlin"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := onChangeCount.Load() - beforeSelf; got != 1 {
		t.Fatalf("self-write triggered %d OnChange calls, want exactly 1 (no reload loop)", got)
	}

	// 6. Writing config/users/ari/auth.yml (via RegenerateMCPToken atomic rename) triggers 0 OnChange calls.
	beforeAuth := onChangeCount.Load()
	if _, err := s.RegenerateMCPToken("ari"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := onChangeCount.Load() - beforeAuth; got != 0 {
		t.Fatalf("auth.yml update triggered %d OnChange calls, want 0", got)
	}

	// 7. Newly created user directory after Watcher.Start is watched and reloads external edits.
	invBob, err := s.CreateInvite(InviteNew, "bob", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CompleteInviteRegistration(invBob.Hash, "", "", samplePasskey("pk-bob", "Mac")); err != nil {
		t.Fatal(err)
	}
	// Allow watcher resync debounce to add config/users/bob/.
	time.Sleep(150 * time.Millisecond)

	beforeBobExt := onChangeCount.Load()
	bobExtYAML := "settings:\n  timezone: Asia/Tokyo\n  logging: true\n"
	if err := WriteFileAtomic(paths.UserConfigPath("bob"), []byte(bobExtYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		cfg, _, err := s.GetUser("bob")
		return err == nil &&
			cfg.Settings.EffectiveTimezone() == "Asia/Tokyo" &&
			onChangeCount.Load() > beforeBobExt
	}, "external edit to newly created config/users/bob/config.yml did not reload and notify")
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestRecoveryInviteBoundToAccountGeneration(t *testing.T) {
	paths := testPaths(t)
	s, err := Open(paths, Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}

	// Register original ari and issue a recovery invite.
	inv1, err := s.CreateInvite(InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CompleteInviteRegistration(inv1.Hash, "", "", samplePasskey("pk-old", "Old")); err != nil {
		t.Fatal(err)
	}
	recInv, err := s.ResetUserAuth("ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// Delete original ari: open recovery invite must be invalidated immediately.
	if err := s.DeleteUser("ari"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.PeekInvite(recInv.Hash); ok {
		t.Fatal("DeleteUser should invalidate open recovery invites for the deleted user")
	}

	// Register a brand-new successor account under the same username "ari".
	inv2, err := s.CreateInvite(InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, successorTok, err := s.CompleteInviteRegistration(inv2.Hash, "", "", samplePasskey("pk-new", "Successor"))
	if err != nil {
		t.Fatal(err)
	}

	// Even if a stale recovery invite referencing the old generation remained in RAM,
	// redemption must be rejected without modifying the successor account's credentials.
	s.invitesMu.Lock()
	s.invites[recInv.Hash] = recInv
	s.invitesMu.Unlock()

	if _, _, err := s.CompleteInviteRegistration(recInv.Hash, "", "", samplePasskey("pk-attacker", "Attacker")); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("stale recovery invite error = %v, want ErrInviteInvalid", err)
	}
	if u, ok := s.AuthenticateMCPToken(successorTok); !ok || u != "ari" {
		t.Fatalf("successor MCP token was affected: (%q, %v)", u, ok)
	}
	_, auth, err := s.GetUser("ari")
	if err != nil {
		t.Fatal(err)
	}
	if len(auth.WebAuthn.Passkeys) != 1 || auth.WebAuthn.Passkeys[0].ID != "pk-new" {
		t.Fatalf("successor passkeys were modified: %+v", auth.WebAuthn.Passkeys)
	}
}

func TestReloadConfigRejectsMissingFileAndInvalidatedUsers(t *testing.T) {
	paths := testPaths(t)
	initialCfg := `settings:
  upstream: 1.1.1.1:53
lists:
  used:
    block: [a.example.com]
  unused:
    block: [b.example.com]
baseline: [used]
`
	if err := WriteFileAtomic(paths.ConfigPath, []byte(initialCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := Open(paths, Options{})
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := s.CreateInvite(InviteNew, "ari", time.Hour)
	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk1", "Mac")); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUserConfig("ari", func(c *config.UserConfig) error {
		b := []string{"used"}
		c.Baseline = &b
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Removing the list "used" referenced by ari must fail ReloadConfig and keep previous config.
	badCfg := `settings:
  upstream: 8.8.8.8:53
lists:
  unused:
    block: [b.example.com]
baseline: []
`
	if err := WriteFileAtomic(paths.ConfigPath, []byte(badCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.ReloadConfig(); err == nil {
		t.Fatal("expected ReloadConfig to reject removing a list still referenced by ari")
	}
	if got := s.GlobalConfig().Settings.EffectiveUpstream(); got != "1.1.1.1:53" {
		t.Fatalf("active upstream changed after rejected reload: %q", got)
	}

	// 2. Removing only "unused" succeeds cleanly.
	goodCfg := `settings:
  upstream: 8.8.8.8:53
lists:
  used:
    block: [a.example.com]
baseline: [used]
`
	if err := WriteFileAtomic(paths.ConfigPath, []byte(goodCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.ReloadConfig(); err != nil {
		t.Fatalf("ReloadConfig removing unused list failed: %v", err)
	}
	if got := s.GlobalConfig().Settings.EffectiveUpstream(); got != "8.8.8.8:53" {
		t.Fatalf("upstream = %q, want 8.8.8.8:53", got)
	}

	// 3. Missing config.yml during ReloadConfig returns an error and preserves active config + LastReload.
	lastBefore := s.LastReload()
	if err := os.Remove(paths.ConfigPath); err != nil {
		t.Fatal(err)
	}
	if err := s.ReloadConfig(); err == nil {
		t.Fatal("expected ReloadConfig on missing config.yml to fail instead of falling back to defaults")
	}
	if got := s.GlobalConfig().Settings.EffectiveUpstream(); got != "8.8.8.8:53" {
		t.Fatalf("missing config.yml overwrote active upstream with %q", got)
	}
	if !s.LastReload().Equal(lastBefore) {
		t.Fatal("LastReload should not advance when ReloadConfig fails")
	}
}

func TestUpdateUserConfigRejectsDeviceMutationAndResetAllCreateInvite(t *testing.T) {
	paths := testPaths(t)
	s, err := Open(paths, Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := s.CreateInvite(InviteNew, "ari", time.Hour)
	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk1", "Mac")); err != nil {
		t.Fatal(err)
	}

	// UpdateUserConfig must refuse direct Devices changes.
	if err := s.UpdateUserConfig("ari", func(c *config.UserConfig) error {
		c.Devices = map[string]config.OS{"sneaky": config.OSLinux}
		return nil
	}); err == nil {
		t.Fatal("expected UpdateUserConfig to reject direct device mutation")
	}

	// CreateInvite must refuse InviteResetAll directly (ResetUserAll issues InviteNew).
	if _, err := s.CreateInvite(InviteResetAll, "ari", time.Hour); err == nil {
		t.Fatal("expected CreateInvite(InviteResetAll) to be rejected")
	}
}

func TestWatcherDeferredLocalListDirAndRecreatedDir(t *testing.T) {
	paths := testPaths(t)

	// Reference ./lists/custom.hosts BEFORE ./lists exists on disk.
	cfgText := "settings:\n  upstream: 9.9.9.9:53\nlists:\n  custom: ./lists/custom.hosts\nbaseline: [custom]\n"
	if err := WriteFileAtomic(paths.ConfigPath, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}

	var onChangeCount atomic.Int32
	s, err := Open(paths, Options{
		OnChange: func() { onChangeCount.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(s, 40*time.Millisecond)
	if err != nil {
		t.Fatalf("NewWatcher with missing lists dir: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w.Start(ctx)
	defer func() { _ = w.Close() }()

	time.Sleep(50 * time.Millisecond)

	// 1. Creating ./lists and custom.hosts after startup must register the watch and notify.
	listsDir := paths.ListsDir
	localListPath := filepath.Join(listsDir, "custom.hosts")
	beforeCreate := onChangeCount.Load()
	if err := os.MkdirAll(listsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(localListPath, []byte("0.0.0.0 first.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return onChangeCount.Load() > beforeCreate
	}, "creating deferred local-list directory and file did not trigger OnChange")

	// 2. Invalid config edit + valid local list edit in the same debounce batch must still notify.
	beforeBatch := onChangeCount.Load()
	if err := WriteFileAtomic(paths.ConfigPath, []byte("unknown_bad_key: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(localListPath, []byte("0.0.0.0 second.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return onChangeCount.Load() > beforeBatch
	}, "rejected config.yml edit suppressed valid local-list update in same batch")

	// 3. Removing and recreating ./lists invalidates the stale watch and observes new edits.
	if err := os.RemoveAll(listsDir); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)

	beforeRecreate := onChangeCount.Load()
	if err := os.MkdirAll(listsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(localListPath, []byte("0.0.0.0 third.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return onChangeCount.Load() > beforeRecreate
	}, "edits in recreated local-list directory were not observed")
}

func TestCompetingRecoveryInvitesAndIdentityGuardedDelete(t *testing.T) {
	paths := testPaths(t)
	s, err := Open(paths, Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}

	// Register initial user "ari".
	inv, err := s.CreateInvite(InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "uid-original", samplePasskey("pk1", "Mac")); err != nil {
		t.Fatal(err)
	}

	// 1. Issuing a second ResetUserAuth retires the first recovery link immediately.
	rec1, err := s.ResetUserAuth("ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := s.ResetUserAuth("ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.PeekInvite(rec1.Hash); ok {
		t.Fatal("second ResetUserAuth must invalidate earlier recovery link")
	}

	// Also verify that redeeming one recovery link retires any other manually-created recovery link.
	extraRec, err := s.CreateInvite(InviteResetAuth, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CompleteInviteRegistration(rec2.Hash, "", "", samplePasskey("pk2", "Recovered")); err != nil {
		t.Fatalf("CompleteInviteRegistration(rec2): %v", err)
	}
	if _, ok := s.PeekInvite(extraRec.Hash); ok {
		t.Fatal("completing recovery must invalidate all other open recovery links for the user")
	}

	// 2. DeleteUserIfMatch refuses to delete a successor account with a different WebAuthn user_id.
	if err := s.DeleteUserIfMatch("ari", "uid-wrong"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("DeleteUserIfMatch(wrong uid) = %v, want ErrUserNotFound", err)
	}
	if !s.UserExists("ari") {
		t.Fatal("wrong user_id must not delete active user")
	}
	if err := s.DeleteUserIfMatch("ari", "uid-original"); err != nil {
		t.Fatalf("DeleteUserIfMatch(matching uid): %v", err)
	}
	if s.UserExists("ari") {
		t.Fatal("matching user_id should have deleted ari")
	}
}

func TestConcurrentDeleteUserExclusiveCleanupOwnership(t *testing.T) {
	paths := testPaths(t)

	// Block DeleteUser inside onUserDeleted so a second DeleteUser overlaps in-flight cleanup.
	inCleanup := make(chan struct{})
	releaseCleanup := make(chan struct{})
	s, err := Open(paths, Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}

	inv, _ := s.CreateInvite(InviteNew, "ari", time.Hour)
	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "uid-1", samplePasskey("pk1", "Mac")); err != nil {
		t.Fatal(err)
	}
	s.SetOnUserDeleted(func(string) {
		close(inCleanup)
		<-releaseCleanup
	})

	firstDone := make(chan error, 1)
	go func() {
		firstDone <- s.DeleteUser("ari")
	}()

	<-inCleanup
	// A concurrent DeleteUser while cleanup is owned by another caller must return ErrDeletionInProgress.
	if err := s.DeleteUser("ari"); !errors.Is(err, ErrDeletionInProgress) {
		t.Fatalf("overlapping DeleteUser = %v, want ErrDeletionInProgress", err)
	}

	close(releaseCleanup)
	if err := <-firstDone; err != nil {
		t.Fatalf("first DeleteUser: %v", err)
	}
}

func TestCompleteInviteRegistrationClearsOrphanedLogsDir(t *testing.T) {
	paths := testPaths(t)
	var cleared []string
	s, err := Open(paths, Options{
		AutoSeedConfig: true,
		OnUserDeleted:  func(u string) { cleared = append(cleared, u) },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an orphaned logs/ari directory left behind after an interrupted deletion + restart.
	orphanFile := filepath.Join(paths.UserLogsDir("ari"), "2026-12-20.parquet")
	if err := os.MkdirAll(filepath.Dir(orphanFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphanFile, []byte("old-user-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := s.UserAccountGen("ari"); got != 0 {
		t.Fatalf("UserAccountGen before registration = %d, want 0", got)
	}

	inv, err := s.CreateInvite(InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "uid-fresh", samplePasskey("pk1", "Mac")); err != nil {
		t.Fatalf("CompleteInviteRegistration: %v", err)
	}
	if _, err := os.Stat(orphanFile); !os.IsNotExist(err) {
		t.Fatalf("expected orphaned log file removed on fresh registration, err=%v", err)
	}
	if len(cleared) != 1 || cleared[0] != "ari" {
		t.Fatalf("cleanup hook calls on fresh registration = %v, want [ari]", cleared)
	}

	gen1 := s.UserAccountGen("ari")
	snaps := s.SnapshotUsers()
	if gen1 == 0 || len(snaps) != 1 || snaps[0].AccountGen != gen1 {
		t.Fatalf("account gen mismatch: UserAccountGen=%d snaps=%+v", gen1, snaps)
	}

	// Deleting and re-registering the same username advances AccountGen monotonically.
	if err := s.DeleteUser("ari"); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if got := s.UserAccountGen("ari"); got != 0 {
		t.Fatalf("UserAccountGen after delete = %d, want 0", got)
	}
	inv2, err := s.CreateInvite(InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CompleteInviteRegistration(inv2.Hash, "", "uid-second", samplePasskey("pk2", "Mac2")); err != nil {
		t.Fatalf("CompleteInviteRegistration(2): %v", err)
	}
	if gen2 := s.UserAccountGen("ari"); gen2 <= gen1 {
		t.Fatalf("re-registered AccountGen = %d, want > %d", gen2, gen1)
	}
}

func TestDetectLegacyLayoutAndGitOpsOverride(t *testing.T) {
	// Each legacy top-level path causes Open (with AutoSeedConfig) to fail fast without seeding config/config.yml.
	cases := []struct {
		name     string
		setup    func(t *testing.T, dataDir string)
		wantHint string
	}{
		{
			name: "top-level config.yml",
			setup: func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, "config.yml"), config.DefaultConfigYAML(), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantHint: "mv config.yml config/config.yml",
		},
		{
			name: "top-level users dir",
			setup: func(t *testing.T, dir string) {
				if err := os.MkdirAll(filepath.Join(dir, "users"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			wantHint: "config/users/<name>/config.yml",
		},
		{
			name: "top-level certs dir",
			setup: func(t *testing.T, dir string) {
				if err := os.MkdirAll(filepath.Join(dir, "certs"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			wantHint: "mv certs tls/acme",
		},
		{
			name: "top-level ca dir",
			setup: func(t *testing.T, dir string) {
				if err := os.MkdirAll(filepath.Join(dir, "ca"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			wantHint: "mv ca tls/ca",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.setup(t, dir)
			paths, err := ResolvePaths(dir, "", "", func(string) (string, bool) { return "", false })
			if err != nil {
				t.Fatal(err)
			}
			_, err = Open(paths, Options{AutoSeedConfig: true})
			if !errors.Is(err, ErrLegacyLayout) {
				t.Fatalf("Open() error = %v, want ErrLegacyLayout", err)
			}
			if !strings.Contains(err.Error(), tc.wantHint) {
				t.Fatalf("error missing migration hint %q:\n%v", tc.wantHint, err)
			}
			// Must not silently seed config/config.yml on legacy layout failure.
			if _, statErr := os.Stat(paths.ConfigPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("config/config.yml should not have been seeded on legacy layout error, statErr=%v", statErr)
			}
		})
	}

	// Explicit --config / BLKHOLE_CONFIG pointing to <data-dir>/config.yml must NOT trigger false positive.
	t.Run("explicit config at data-dir root allowed", func(t *testing.T) {
		dir := t.TempDir()
		explicitCfg := filepath.Join(dir, "config.yml")
		if err := os.WriteFile(explicitCfg, config.DefaultConfigYAML(), 0o644); err != nil {
			t.Fatal(err)
		}
		paths, err := ResolvePaths(dir, explicitCfg, "", func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Open(paths, Options{AutoSeedConfig: true}); err != nil {
			t.Fatalf("Open with explicit --config at <data-dir>/config.yml failed: %v", err)
		}
	})

	// Symlink override resolving to <data-dir>/config.yml must also be accepted via os.SameFile.
	t.Run("symlink override to data-dir config.yml allowed", func(t *testing.T) {
		dir := t.TempDir()
		rootCfg := filepath.Join(dir, "config.yml")
		if err := os.WriteFile(rootCfg, config.DefaultConfigYAML(), 0o644); err != nil {
			t.Fatal(err)
		}
		linkCfg := filepath.Join(t.TempDir(), "linked-config.yml")
		if err := os.Symlink(rootCfg, linkCfg); err != nil {
			t.Fatal(err)
		}
		paths, err := ResolvePaths(dir, linkCfg, "", func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Open(paths, Options{AutoSeedConfig: true}); err != nil {
			t.Fatalf("Open with symlink --config resolving to <data-dir>/config.yml failed: %v", err)
		}
	})

	// When config.yml stays at root via --config and another legacy dir (ca/) triggers the error,
	// do not recommend moving lists/ away from the root config, and keep shell hints valid.
	t.Run("migration hints omit lists move when config stays at root", func(t *testing.T) {
		dir := t.TempDir()
		rootCfg := filepath.Join(dir, "config.yml")
		if err := os.WriteFile(rootCfg, config.DefaultConfigYAML(), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "ca"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "users"), 0o755); err != nil {
			t.Fatal(err)
		}
		paths, err := ResolvePaths(dir, rootCfg, "", func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		err = DetectLegacyLayout(paths)
		if !errors.Is(err, ErrLegacyLayout) {
			t.Fatalf("DetectLegacyLayout() = %v, want ErrLegacyLayout", err)
		}
		msg := err.Error()
		if strings.Contains(msg, "mv lists config/lists") {
			t.Fatalf("should not suggest moving lists/ when root config is retained:\n%s", msg)
		}
		if strings.Contains(msg, "(then rmdir users)") {
			t.Fatalf("users migration hint must not contain invalid shell syntax:\n%s", msg)
		}
		if !strings.Contains(msg, "test ! -e tls/ca && mv ca tls/ca") {
			t.Fatalf("ca migration hint should guard against existing tls/ca:\n%s", msg)
		}
	})

	// Explicit read-only GitOps config directory continues to work cleanly.
	t.Run("read-only external config mount", func(t *testing.T) {
		roDir := t.TempDir()
		roCfg := filepath.Join(roDir, "config.yml")
		if err := os.WriteFile(roCfg, config.DefaultConfigYAML(), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })

		dataDir := t.TempDir()
		paths, err := ResolvePaths(dataDir, roCfg, "", func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		st, err := Open(paths, Options{AutoSeedConfig: true})
		if err != nil {
			t.Fatalf("Open with read-only external config failed: %v", err)
		}
		if len(st.GlobalConfig().Lists) != 5 {
			t.Fatalf("expected 5 lists from external config, got %d", len(st.GlobalConfig().Lists))
		}
	})
}

func TestCompleteInviteRegistrationRollbackRemovesUserDir(t *testing.T) {
	paths := testPaths(t)
	s, err := Open(paths, Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}

	inv, err := s.CreateInvite(InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-create a non-empty directory at config/users/ari/ so atomic publish (os.Rename) fails.
	if err := os.MkdirAll(paths.UserConfigPath("ari"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk1", "Mac")); err == nil {
		t.Fatal("expected CompleteInviteRegistration to fail when target user dir is non-empty")
	}
	if s.UserExists("ari") {
		t.Fatal("user ari must not exist in memory after rollback")
	}
	// Staging dotdir must be cleaned up on rollback.
	entries, err := os.ReadDir(paths.UsersDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range entries {
		if strings.HasPrefix(de.Name(), ".ari.tmp-") {
			t.Fatalf("expected staging directory cleaned up on rollback, found %q", de.Name())
		}
	}
	if _, ok := s.PeekInvite(inv.Hash); !ok {
		t.Fatal("invite should be restored after rollback")
	}

	// Simulate crash remnants (.tmp-* / .deleting-*) alongside a real user: Store.Open must still succeed.
	if err := os.RemoveAll(paths.UserDir("ari")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk1", "Mac")); err != nil {
		t.Fatalf("CompleteInviteRegistration after clearing blocker: %v", err)
	}
	for _, remnant := range []string{".bob.tmp-crash", ".carol.deleting-crash"} {
		if err := os.MkdirAll(filepath.Join(paths.UsersDir, remnant), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := Open(paths, Options{})
	if err != nil {
		t.Fatalf("Store.Open must ignore leftover staging/deleting dotdirs, got: %v", err)
	}
	if !reopened.UserExists("ari") {
		t.Fatal("expected committed user ari to load cleanly alongside dotdir remnants")
	}
}

func TestUserYAMLListsCRUDRollbackAndWatcher(t *testing.T) {
	paths := testPaths(t)
	if err := WriteFileAtomic(paths.ConfigPath, []byte("settings:\n  upstream: 1.1.1.1:53\nlists: {}\nbaseline: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var onChangeCount atomic.Int32
	s, err := Open(paths, Options{
		OnChange: func() { onChangeCount.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}

	inv, _ := s.CreateInvite(InviteNew, "ari", time.Hour)
	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk1", "Mac")); err != nil {
		t.Fatal(err)
	}

	// Start watcher BEFORE config/users/ari/lists/ exists to verify pending-ancestor watch registration.
	w, err := NewWatcher(s, 40*time.Millisecond)
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w.Start(ctx)
	defer func() { _ = w.Close() }()
	time.Sleep(50 * time.Millisecond)

	// 1. SetUserList with fileRules creates lists/focus.yml (0600), normalizes source, and triggers exactly 1 OnChange.
	beforeCreate := onChangeCount.Load()
	if err := s.SetUserList("ari", "focus", config.ListDef{}, &config.ListFile{
		Block: []string{"youtube.com"},
		Allow: []string{"music.youtube.com"},
	}); err != nil {
		t.Fatalf("SetUserList(file): %v", err)
	}
	listPath := filepath.Join(paths.UserListsDir("ari"), "focus.yml")
	if info, err := os.Stat(listPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("lists/focus.yml stat err=%v perms=%v, want 0600", err, info)
	}
	uCfg, _, err := s.GetUser("ari")
	if err != nil {
		t.Fatal(err)
	}
	if got := uCfg.Lists["focus"].Source; got != "./lists/focus.yml" {
		t.Fatalf("user list source = %q, want ./lists/focus.yml", got)
	}
	lf, err := s.ReadUserListFile("ari", "./lists/focus.yml")
	if err != nil || !slices.Equal(lf.Block, []string{"youtube.com"}) || !slices.Equal(lf.Allow, []string{"music.youtube.com"}) {
		t.Fatalf("ReadUserListFile = %+v, %v", lf, err)
	}

	// Verify no duplicate reload from watcher after self-write (wait past debounce).
	time.Sleep(200 * time.Millisecond)
	if got := onChangeCount.Load() - beforeCreate; got != 1 {
		t.Fatalf("SetUserList(file) triggered %d OnChange calls, want exactly 1", got)
	}

	// 2. Manual external edit to config/users/ari/lists/focus.yml triggers live reload via watcher.
	beforeExt := onChangeCount.Load()
	if err := WriteFileAtomic(listPath, []byte("block:\n  - youtube.com\n  - reddit.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return onChangeCount.Load() > beforeExt
	}, "manual edit to config/users/ari/lists/focus.yml did not trigger OnChange")

	// 3. Server self-update via SetUserList triggers exactly 1 OnChange (deduped via SHA-256).
	beforeSelfUpdate := onChangeCount.Load()
	if err := s.SetUserList("ari", "focus", config.ListDef{}, &config.ListFile{
		Block: []string{"tiktok.com"},
	}); err != nil {
		t.Fatalf("SetUserList(update): %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := onChangeCount.Load() - beforeSelfUpdate; got != 1 {
		t.Fatalf("SetUserList(update) triggered %d OnChange calls, want exactly 1", got)
	}

	// 4. UpdateUserConfig normalizes lists/focus.yml -> ./lists/focus.yml on write.
	if err := s.UpdateUserConfig("ari", func(c *config.UserConfig) error {
		c.Lists["alias-focus"] = config.ListDef{Source: "lists/focus.yml"}
		return nil
	}); err != nil {
		t.Fatalf("UpdateUserConfig(normalize): %v", err)
	}
	uCfg, _, _ = s.GetUser("ari")
	if got := uCfg.Lists["alias-focus"].Source; got != "./lists/focus.yml" {
		t.Fatalf("normalized source = %q, want ./lists/focus.yml", got)
	}

	// 5. Switching "focus" to inline keeps lists/focus.yml while "alias-focus" still references it.
	if err := s.SetUserList("ari", "focus", config.ListDef{Block: []string{"inline.example"}}, nil); err != nil {
		t.Fatalf("SetUserList(inline while aliased): %v", err)
	}
	if _, err := os.Stat(listPath); err != nil {
		t.Fatalf("lists/focus.yml should remain while alias-focus references it: %v", err)
	}

	// Deleting "alias-focus" removes lists/focus.yml now that nothing references it.
	beforeDel := onChangeCount.Load()
	if err := s.DeleteUserList("ari", "alias-focus"); err != nil {
		t.Fatalf("DeleteUserList(alias-focus): %v", err)
	}
	if _, err := os.Stat(listPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected lists/focus.yml removed after last reference deleted, err=%v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := onChangeCount.Load() - beforeDel; got != 1 {
		t.Fatalf("DeleteUserList triggered %d OnChange calls, want exactly 1", got)
	}

	// 6. DeleteUserList refuses deletion while referenced by baseline or schedule.
	if err := s.SetUserList("ari", "guarded", config.ListDef{}, &config.ListFile{Block: []string{"a.example"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUserConfig("ari", func(c *config.UserConfig) error {
		b := []string{"guarded"}
		c.Baseline = &b
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUserList("ari", "guarded"); err == nil {
		t.Fatal("expected DeleteUserList to fail while referenced by baseline")
	}
	guardedPath := filepath.Join(paths.UserListsDir("ari"), "guarded.yml")
	if _, err := os.Stat(guardedPath); err != nil {
		t.Fatalf("guarded.yml should remain after rejected delete: %v", err)
	}

	// Switching guarded from file -> inline cleans up guarded.yml cleanly even while referenced by baseline.
	if err := s.SetUserList("ari", "guarded", config.ListDef{Block: []string{"b.example"}}, nil); err != nil {
		t.Fatalf("SetUserList(file->inline): %v", err)
	}
	if _, err := os.Stat(guardedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected guarded.yml removed after switching to inline, err=%v", err)
	}

	// 7. Refuse overwriting a file referenced by another list in the same account.
	if err := s.SetUserList("ari", "shared-base", config.ListDef{}, &config.ListFile{Block: []string{"keep.example"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUserConfig("ari", func(c *config.UserConfig) error {
		c.Lists["alias"] = config.ListDef{Source: "./lists/shared-base.yml"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserList("ari", "shared-base", config.ListDef{}, &config.ListFile{Block: []string{"overwrite.example"}}); err == nil {
		t.Fatal("expected SetUserList to refuse overwriting file referenced by another list")
	}
	// Clean up alias so shared-base is single-owner again.
	if err := s.DeleteUserList("ari", "alias"); err != nil {
		t.Fatal(err)
	}

	// 8. Rollback: if config.yml write fails, both new files and overwritten files restore cleanly via backup rename.
	if err := os.Remove(paths.UserConfigPath("ari")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.UserConfigPath("ari"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserList("ari", "rollback-me", config.ListDef{}, &config.ListFile{Block: []string{"rb.example"}}); err == nil {
		t.Fatal("expected SetUserList to fail when config.yml target is a directory")
	}
	if _, err := os.Stat(filepath.Join(paths.UserListsDir("ari"), "rollback-me.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected rollback-me.yml removed on config.yml write failure, err=%v", err)
	}
	if err := s.SetUserList("ari", "shared-base", config.ListDef{}, &config.ListFile{Block: []string{"replaced.example"}}); err == nil {
		t.Fatal("expected SetUserList overwrite to fail when config.yml target is a directory")
	}
	restored, err := os.ReadFile(filepath.Join(paths.UserListsDir("ari"), "shared-base.yml"))
	if err != nil || !strings.Contains(string(restored), "keep.example") || strings.Contains(string(restored), "replaced.example") {
		t.Fatalf("expected original shared-base.yml restored on rollback, got (%q, %v)", string(restored), err)
	}
	// Confirm no leftover hidden backup files remain.
	listEntries, err := os.ReadDir(paths.UserListsDir("ari"))
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range listEntries {
		if strings.Contains(de.Name(), ".bak.") {
			t.Fatalf("unexpected leftover backup file %q", de.Name())
		}
	}
}

func TestNewWatcherReconcilesUserListChangesBeforeStart(t *testing.T) {
	paths := testPaths(t)
	s, err := Open(paths, Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := s.CreateInvite(InviteNew, "ari", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CompleteInviteRegistration(inv.Hash, "", "", samplePasskey("pk1", "Mac")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserList("ari", "custom", config.ListDef{}, &config.ListFile{Block: []string{"before.example"}}); err != nil {
		t.Fatal(err)
	}

	var notifications atomic.Int32
	s.SetOnChange(func() { notifications.Add(1) })

	// Modify lists/custom.yml externally BEFORE NewWatcher installs watches.
	listPath := filepath.Join(paths.UserListsDir("ari"), "custom.yml")
	if err := os.WriteFile(listPath, []byte("block:\n  - edited-before-watch.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(s, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()

	if notifications.Load() != 1 {
		t.Fatalf("expected NewWatcher to notify on pre-watch user list edit, notifications=%d", notifications.Load())
	}
}
