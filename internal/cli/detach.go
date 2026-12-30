//go:build !js

package cli

import (
	"os/exec"
	"syscall"
)

// detach puts cmd in its own session, so it outlives this process.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
