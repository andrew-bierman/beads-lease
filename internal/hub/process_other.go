//go:build !unix

package hub

import "os/exec"

func prepareCoordCommand(*exec.Cmd) {}
