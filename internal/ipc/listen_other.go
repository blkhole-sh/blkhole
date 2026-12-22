//go:build !unix

package ipc

import (
	"fmt"
	"net"
	"os"
)

// listenUnixOwnerOnly creates a Unix domain socket and applies 0600 permissions
// on non-Unix platforms where syscall.Umask is unavailable.
func listenUnixOwnerOnly(socketPath string) (net.Listener, error) {
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen unix %q: %w", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("chmod socket %q: %w", socketPath, err)
	}
	return ln, nil
}
