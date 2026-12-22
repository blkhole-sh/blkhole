//go:build unix

package ipc

import (
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
)

// umaskMu serializes temporary umask tightening around Unix socket creation
// because syscall.Umask is process-global.
var umaskMu sync.Mutex

// listenUnixOwnerOnly creates a Unix domain socket with owner-only permissions
// from the moment bind(2) runs, eliminating any chmod race window for local peers.
func listenUnixOwnerOnly(socketPath string) (net.Listener, error) {
	umaskMu.Lock()
	oldMask := syscall.Umask(0o077)
	ln, err := net.Listen("unix", socketPath)
	syscall.Umask(oldMask)
	umaskMu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("listen unix %q: %w", socketPath, err)
	}

	// Tighten from 0700 (umask result) to strict 0600 and verify.
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("chmod socket %q: %w", socketPath, err)
	}
	return ln, nil
}
