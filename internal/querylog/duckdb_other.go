//go:build !unix

package querylog

import "os/exec"

// configureProcessGroup is a no-op on non-Unix platforms.
func configureProcessGroup(_ *exec.Cmd) {}

// killProcessGroup terminates cmd directly on non-Unix platforms.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
