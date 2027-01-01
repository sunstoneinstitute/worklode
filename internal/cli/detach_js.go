package cli

import "os/exec"

// detach has nothing to do: a page has no processes (internal/trypage).
func detach(*exec.Cmd) {}
