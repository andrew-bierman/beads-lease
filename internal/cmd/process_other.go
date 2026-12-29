//go:build !unix

package cmd

import (
	"os"
	"os/exec"
)

func prepareCommand(*exec.Cmd) {}

func signalCommand(cmd *exec.Cmd, sig os.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Signal(sig)
}

func killCommand(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
