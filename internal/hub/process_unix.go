//go:build unix

package hub

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// prepareCoordCommand isolates a cancellable coord subprocess in its own
// process group and kills the whole group when ctx cancels, so stalled
// wrapper descendants (bd, dolt, subshells) cannot linger past a deadline.
func prepareCoordCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == nil {
			return nil
		}
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return cmd.Process.Kill()
	}
}
