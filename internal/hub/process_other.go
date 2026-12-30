//go:build !unix

package hub

import "os/exec"

func killTreeOnCancel(*exec.Cmd) {}
