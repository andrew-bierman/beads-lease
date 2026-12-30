//go:build unix

package hub

import (
	"os/exec"
	"syscall"
)

// killTreeOnCancel makes a cancelled coord call stop everything it started, not
// only the wrapper.
func killTreeOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
