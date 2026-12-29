//go:build unix

package cmd

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// prepareCommand puts the worker in its own process group, so signals and
// lease-loss kills reach every process it spawns, not just the direct child.
func prepareCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalCommand sends sig to the worker's whole process group.
func signalCommand(cmd *exec.Cmd, sig os.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	if s, ok := sig.(syscall.Signal); ok {
		err := syscall.Kill(-cmd.Process.Pid, s)
		if err == nil || errors.Is(err, syscall.ESRCH) {
			return err
		}
	}
	return cmd.Process.Signal(sig)
}

// killCommand force-kills the worker's whole process group.
func killCommand(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return err
	}
	return cmd.Process.Kill()
}
