//go:build unix

package querylog

import (
	"os/exec"
	"syscall"
)

// configureProcessGroup isolates the duckdb subprocess in its own process group
// so timeouts can terminate both the CLI and any child threads/helpers cleanly.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup sends SIGKILL to the entire process group of cmd.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
