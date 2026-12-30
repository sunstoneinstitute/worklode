package runner

import "os"

// CutLog is cutLog, for tests.
var CutLog = cutLog

// OnWrite has fn called after every write of the state, for tests that stop
// the runner there.
func (r *Runner) OnWrite(fn func()) { r.st.wrote = fn }

// No test loses its power, and waiting for the disk is most of what a
// pretend night takes.
func init() { fsync = func(*os.File) error { return nil } }

// OnGit has fn called after every git command that worked, for tests that stop
// the runner there.
func (g *GitRepo) OnGit(fn func()) { g.ran = fn }
