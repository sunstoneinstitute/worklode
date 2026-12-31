package plan

import "syscall"

// dieWithParent ends the program when the runner dies, however that happens.
func dieWithParent(a *syscall.SysProcAttr) { a.Pdeathsig = syscall.SIGKILL }
