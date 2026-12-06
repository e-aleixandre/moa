//go:build !windows

package extension

import (
	"os/exec"
	"syscall"
)

// setProcGroup puts the hook command in its own process group so cancelling
// ctx signals the entire process tree (not just the bash parent).
func setProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}

// killProcGroup force-kills the entire process group (SIGKILL), reaping any
// grandchildren that ignored SIGTERM. Safe to call after the process exited.
func killProcGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
