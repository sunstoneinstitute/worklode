package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Account is a Unix account of this machine. The Docker daemon of the agents
// runs as one, and whoever gets out of a container is that account.
type Account struct {
	Name     string
	UID, GID int
}

// FindAccount returns the account that may hold the agents' daemon. The runner's
// own cannot, and root has the whole machine.
func FindAccount(name string) (*Account, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return nil, fmt.Errorf("find the agents' account: %w", err)
	}
	a := Account{Name: name}
	if a.UID, err = strconv.Atoi(u.Uid); err == nil {
		a.GID, err = strconv.Atoi(u.Gid)
	}
	switch {
	case err != nil:
		return nil, fmt.Errorf("the agents' account %s: %w", name, err)
	case a.UID == 0:
		return nil, errors.New("the agents' account is root's, which has the whole machine")
	case a.UID == os.Getuid():
		return nil, fmt.Errorf("the agents' account %s is this runner's own, so whoever gets out of a container could read its credentials", name)
	}
	return &a, nil
}

func accountName(uid int) string {
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		return u.Username
	}
	return "the user " + strconv.Itoa(uid)
}

// daemonUID is the account that the docker command's daemon runs as: the owner of
// its socket, since only root can give a file away. known is false for a daemon
// that is not on a socket of this machine.
func (d *Docker) daemonUID(ctx context.Context) (uid int, known bool, err error) {
	out, err := d.docker(ctx, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
	if err != nil {
		return 0, false, err
	}
	path, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "unix://")
	if !ok || !filepath.IsAbs(path) {
		return 0, false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, false, fmt.Errorf("look at Docker's socket: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false, nil
	}
	return int(st.Uid), true, nil
}

// checkAccount refuses a daemon that is not the account's that it should be.
func (d *Docker) checkAccount(uid int, known bool) error {
	want := d.cfg.Account
	switch {
	case want == nil && known && uid != 0 && uid != os.Getuid():
		return fmt.Errorf("the Docker daemon runs as %s, another account than this runner; name it with --agents-account", accountName(uid))
	case want == nil:
		return nil
	case !known:
		return fmt.Errorf("the Docker daemon is not on a unix socket of this machine, so nobody can tell whether it is %s's", want.Name)
	case uid == os.Getuid():
		return errors.New("the Docker daemon runs as this runner's own account, so whoever gets out of a container could read its credentials")
	case uid != want.UID:
		return fmt.Errorf("the Docker daemon runs as %s, not as %s", accountName(uid), want.Name)
	}
	return nil
}

// Whose says for a person which account holds the agents' containers, and
// what that is worth. It fails when it is not the one it has to be.
func (d *Docker) Whose(ctx context.Context) (string, error) {
	uid, known, err := d.daemonUID(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNoDaemon, err)
	}
	if err := d.checkAccount(uid, known); err != nil {
		return "", err
	}
	const could = "Whoever gets out of a container"
	switch {
	case d.cfg.Account != nil:
		return fmt.Sprintf("The agents' Docker runs as %s, an account of its own. %s cannot read what this runner holds.", d.cfg.Account.Name, could), nil
	case !known:
		return "The agents' Docker is not on a unix socket of this machine, so nobody can tell which account it runs as.", nil
	case uid == 0 && os.Getuid() != 0:
		return "The agents' Docker runs as root. " + could + " may have the whole machine, and the credentials of this runner.", nil
	}
	return fmt.Sprintf("The agents' Docker runs as %s, the account of this runner. %s can read the runner's credentials.", accountName(uid), could), nil
}

// ErrNoDaemon is returned while nobody can tell whose daemon it is, because it
// does not run.
var ErrNoDaemon = errors.New("Docker does not answer")
