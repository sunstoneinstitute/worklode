package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/sunstoneinstitute/worklode/internal/runner/sandbox"
)

// accountOptions says that the agents' Docker runs as another Unix account than
// the runner. Then whoever gets out of a container cannot read its credentials.
type accountOptions struct {
	name    string // empty is the runner's own account, or the system's Docker
	sockets string // the directory for the meter's sockets, which that account has to pass
}

// agentsAccount returns the account that the flags name, or nil.
func (o serveOptions) agentsAccount() (*sandbox.Account, error) {
	switch a := o.account; {
	case a.name == "" && a.sockets == "":
		return nil, nil
	case a.name == "" || a.sockets == "":
		return nil, errors.New("--agents-account and --sockets-dir need each other")
	case o.sandbox != "docker":
		return nil, errors.New("--agents-account is for --sandbox docker")
	}
	account, err := sandbox.FindAccount(o.account.name)
	if err != nil {
		return nil, err
	}
	return account, checkSockets(o.account.sockets, account)
}

// checkSockets takes a directory that the agents' account can pass and not write
// to, and that nobody else can get into.
func checkSockets(dir string, agents *sandbox.Account) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("--sockets-dir is not an absolute path: %s", dir)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("--sockets-dir: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if ok && info.IsDir() && int(st.Uid) == os.Getuid() && int(st.Gid) == agents.GID && info.Mode().Perm() == 0o710 {
		return nil
	}
	me, group := strconv.Itoa(os.Getuid()), strconv.Itoa(agents.GID)
	if u, err := user.LookupId(me); err == nil {
		me = u.Username
	}
	if g, err := user.LookupGroupId(group); err == nil {
		group = g.Name
	}
	return fmt.Errorf("--sockets-dir has to be a directory of %s and the group %s with mode 0710: install -d -o %s -g %s -m 0710 %s", me, group, me, group, dir)
}

// socketsDir is where the meter listens for the agents of a run, and which group
// may pass that directory.
func (o serveOptions) socketsDir(runDir string) (dir string, group int, err error) {
	account, err := o.agentsAccount()
	if err != nil || account == nil {
		return filepath.Join(runDir, "sockets"), 0, err
	}
	return filepath.Join(o.account.sockets, strconv.FormatInt(o.runID, 10)), account.GID, nil
}

// workspaceAt says where a person finds the workspace of an agent. Empty is the
// runner's own state directory.
func (o serveOptions) workspaceAt(agentID int64) string {
	if o.account.name == "" {
		return ""
	}
	return sandbox.VolumeOf(agentID)
}

// whose says under which account the agents' Docker runs, and fails when that is
// not the one it has to be. Docker may start later than this runner. Every start of
// an agent looks again, so that is only said.
func (o serveOptions) whose(ctx context.Context, say func(string)) error {
	if o.sandbox != "docker" {
		return nil
	}
	docker, err := o.docker(o.stateDir, func(int64) string { return "" })
	if err != nil {
		return err
	}
	line, err := docker.Whose(ctx)
	if errors.Is(err, sandbox.ErrNoDaemon) {
		say("Trouble: " + err.Error())
		return nil
	}
	if err == nil {
		say(line)
	}
	return err
}
