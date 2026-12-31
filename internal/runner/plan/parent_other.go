//go:build !linux

package plan

import "syscall"

// dieWithParent is for Linux only. Elsewhere the program notices that nobody
// reads its output, and the next runner ends what is left.
func dieWithParent(*syscall.SysProcAttr) {}
