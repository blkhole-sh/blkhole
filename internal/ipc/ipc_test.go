package ipc

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/store"
)

// shortTempSocket creates a short temp directory under /tmp so macOS Unix socket
// paths stay well below the 104-byte sun_path limit.
func shortTempSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "bh-ipc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "admin.sock")
}

func TestIPCServerLifecycleAndEndpoints(t *testing.T) {
	sock := shortTempSocket(t)
	paths, err := store.ResolvePaths(t.TempDir(), "", sock, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(paths, store.Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}

	// Client reports ErrServerNotRunning before the socket server starts.
	client := NewClient(sock)
	if _, err := client.Status(t.Context()); !errors.Is(err, ErrServerNotRunning) {
		t.Fatalf("Status before Start = %v, want ErrServerNotRunning", err)
	}

	srv := NewServer(ServerConfig{
		SocketPath: sock,
		BaseURL:    "https://blkhole.sh",
		Mode:       "standalone",
		Domain:     "blkhole.sh",
	}, st)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Close(ctx)
	})

	// Socket file must have strict 0600 permissions.
	info, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket perms = %o, want 0600", info.Mode().Perm())
	}

	// Status reports initial empty users and 5 seeded global lists.
	status, err := client.Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Domain != "blkhole.sh" || status.GlobalLists != 5 || status.Users != 0 {
		t.Fatalf("unexpected status: %+v", status)
	}

	// Create invite via IPC and verify URL + hash + active invite count.
	invResp, err := client.CreateInvite(t.Context(), InviteRequest{
		Mode:       store.InviteNew,
		Username:   "ari",
		TTLSeconds: 3600,
	})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if !strings.HasPrefix(invResp.URL, "https://blkhole.sh/i/") || invResp.Username != "ari" {
		t.Fatalf("unexpected invite response: %+v", invResp)
	}

	// Complete registration and add a device, then verify ListUsers + ResetAuth + DeleteUser.
	if _, _, err := st.CompleteInviteRegistration(invResp.Hash, "", "", config.PasskeyRecord{ID: "pk1", Name: "Mac", PublicKey: "pk"}); err != nil {
		t.Fatal(err)
	}
	origHash, err := st.AddDevice("ari", "macbook", config.OSMacOS)
	if err != nil {
		t.Fatal(err)
	}

	listResp, err := client.ListUsers(t.Context())
	if err != nil || len(listResp.Users) != 1 || listResp.Users[0].Devices != 1 {
		t.Fatalf("ListUsers: %+v err=%v", listResp, err)
	}

	// Reset auth via IPC keeps device hash intact and returns a recovery link.
	resetResp, err := client.CreateInvite(t.Context(), InviteRequest{
		Mode:     store.InviteResetAuth,
		Username: "ari",
	})
	if err != nil || resetResp.Mode != store.InviteResetAuth {
		t.Fatalf("ResetAuth via IPC: %+v err=%v", resetResp, err)
	}
	_, auth, _ := st.GetUser("ari")
	if auth.Devices["macbook"] != origHash || len(auth.WebAuthn.Passkeys) != 0 {
		t.Fatalf("reset --auth state mismatch: %+v", auth)
	}

	// ReloadConfig succeeds on valid config.yml and rejects invalid edits cleanly.
	if err := client.ReloadConfig(t.Context()); err != nil {
		t.Fatalf("ReloadConfig(valid): %v", err)
	}
	if err := store.WriteFileAtomic(paths.ConfigPath, []byte("invalid_key: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.ReloadConfig(t.Context()); err == nil {
		t.Fatal("expected ReloadConfig error on invalid config.yml")
	}

	// DeleteUser removes ari cleanly via IPC.
	if err := client.DeleteUser(t.Context(), "ari"); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if st.UserExists("ari") {
		t.Fatal("expected ari deleted")
	}

	// Closing server removes admin.sock cleanly.
	if err := srv.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected socket removed on Close, err=%v", err)
	}
}

func TestIPCServerSocketSafetyAndOwnership(t *testing.T) {
	// 1. Live socket from another instance (different data dir, same socket path) must NOT be unlinked.
	sock := shortTempSocket(t)
	paths1, err := store.ResolvePaths(t.TempDir(), "", sock, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st1, err := store.Open(paths1, store.Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	srv1 := NewServer(ServerConfig{
		SocketPath: sock,
		BaseURL:    "https://first.example",
		Mode:       "standalone",
		Domain:     "first.example",
	}, st1)
	if err := srv1.Start(); err != nil {
		t.Fatalf("srv1.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv1.Close(ctx)
	})

	paths2, err := store.ResolvePaths(t.TempDir(), "", sock, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(paths2, store.Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	srv2 := NewServer(ServerConfig{
		SocketPath: sock,
		BaseURL:    "https://second.example",
		Mode:       "standalone",
		Domain:     "second.example",
	}, st2)
	if err := srv2.Start(); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("srv2.Start on live socket = %v, want already-in-use error", err)
	}

	// Verify srv1 is still intact and serving requests on the original socket.
	status, err := NewClient(sock).Status(t.Context())
	if err != nil || status.Domain != "first.example" {
		t.Fatalf("srv1 status after blocked srv2 start: %+v err=%v", status, err)
	}

	// 2. Non-socket regular file at SocketPath must be refused and never unlinked.
	regularPath := filepath.Join(t.TempDir(), "not-a-socket.yml")
	if err := os.WriteFile(regularPath, []byte("keep-me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srvRegular := NewServer(ServerConfig{SocketPath: regularPath}, st1)
	if err := srvRegular.Start(); err == nil || !strings.Contains(err.Error(), "not a Unix socket") {
		t.Fatalf("Start on regular file = %v, want not-a-socket error", err)
	}
	if data, err := os.ReadFile(regularPath); err != nil || string(data) != "keep-me\n" {
		t.Fatalf("regular file was modified or removed: data=%q err=%v", data, err)
	}

	// 3. Stale socket (leftover socket inode with no listener) IS safely cleaned up and replaced.
	staleSock := shortTempSocket(t)
	rawLn, err := net.Listen("unix", staleSock)
	if err != nil {
		t.Fatal(err)
	}
	// Prevent net.UnixListener.Close from unlinking the socket so it mimics a crashed process.
	rawLn.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = rawLn.Close()

	// Also verify permissive process umask (0002) still produces a 0600 socket and restores umask.
	prevMask := syscall.Umask(0o002)
	t.Cleanup(func() { syscall.Umask(prevMask) })

	srvStale := NewServer(ServerConfig{
		SocketPath: staleSock,
		BaseURL:    "https://recovered.example",
		Mode:       "standalone",
		Domain:     "recovered.example",
	}, st1)
	if err := srvStale.Start(); err != nil {
		t.Fatalf("Start over stale socket: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srvStale.Close(ctx)
	})

	info, err := os.Stat(staleSock)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("stale-replaced socket perms = %o, want 0600", info.Mode().Perm())
	}
	// Confirm umask was restored to 0002 rather than left at 0077.
	if got := syscall.Umask(prevMask); got != 0o002 {
		t.Fatalf("umask after Start = %04o, want 0002", got)
	}
}
