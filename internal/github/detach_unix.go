//go:build !windows

package github

import (
	"os/exec"
	"syscall"
)

// detach keeps Ctrl+C in the terminal from reaching the command.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
