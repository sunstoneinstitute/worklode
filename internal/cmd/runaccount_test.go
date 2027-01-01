package cmd

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeDocker puts a docker command into PATH that knows of one socket.
func fakeDocker(t *testing.T, socket string) {
	t.Helper()
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\n[ \"$1 $2\" = 'context inspect' ] && echo 'unix://%s'\n", socket)
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil { //nolint:gosec // it is a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// other is an account that every machine has, and which is not the test's.
func other(t *testing.T) (uid, gid int) {
	t.Helper()
	if os.Getuid() != 0 {
		t.Skip("only root can give files away")
	}
	u, err := user.Lookup("nobody")
	if err != nil {
		t.Skip(err)
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	return uid, gid
}

func TestAgentsAccount(t *testing.T) {
	uid, gid := other(t)
	fresh := func(mode os.FileMode, owner, group int) string {
		dir := filepath.Join(t.TempDir(), "sockets")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(dir, owner, group); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	good := fresh(0o710, 0, gid)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		account accountOptions
		sandbox string
		err     string // part of it; "" for none
	}{
		"none":                      {accountOptions{}, "docker", ""},
		"both":                      {accountOptions{"nobody", good}, "docker", ""},
		"no directory":              {accountOptions{"nobody", ""}, "docker", "need each other"},
		"no account":                {accountOptions{"", good}, "docker", "need each other"},
		"without docker":            {accountOptions{"nobody", good}, "process", "for --sandbox docker"},
		"the runner's own":          {accountOptions{"root", good}, "docker", "root's"},
		"an unknown one":            {accountOptions{"no-such-account-here", good}, "docker", "unknown user"},
		"relative":                  {accountOptions{"nobody", "sockets"}, "docker", "absolute"},
		"gone":                      {accountOptions{"nobody", good + "/gone"}, "docker", "no such file"},
		"a link":                    {accountOptions{"nobody", link}, "docker", "install -d"},
		"open to everybody":         {accountOptions{"nobody", fresh(0o711, 0, gid)}, "docker", "install -d"},
		"the group can write":       {accountOptions{"nobody", fresh(0o770, 0, gid)}, "docker", "install -d"},
		"closed to the account":     {accountOptions{"nobody", fresh(0o700, 0, gid)}, "docker", "install -d"},
		"another group's":           {accountOptions{"nobody", fresh(0o710, 0, gid+1)}, "docker", "install -d"},
		"the agents' account's own": {accountOptions{"nobody", fresh(0o710, uid, gid)}, "docker", "install -d"},
	} {
		o := serveOptions{sandbox: tc.sandbox, image: "worker:abc", account: tc.account}
		_, err := newLauncher(o, t.TempDir(), func(int64) string { return "" })
		if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	o := serveOptions{sandbox: "docker", runID: 12, account: accountOptions{"nobody", good}}
	if dir, group, err := o.socketsDir("/run-dir"); err != nil || dir != good+"/12" || group != gid {
		t.Errorf("the sockets are in %s for group %d, %v", dir, group, err)
	}
	if at := o.workspaceAt(7); at != "/workspace in the container worklode-agent-7" {
		t.Errorf("a person is sent to %q", at)
	}
	o.account = accountOptions{}
	if dir, group, err := o.socketsDir("/run-dir"); err != nil || dir != "/run-dir/sockets" || group != 0 || o.workspaceAt(7) != "" {
		t.Errorf("with one account the sockets are in %s for group %d, %v", dir, group, err)
	}
}

// TestWhoseDocker is what the runner says at the start, and when it does not start.
func TestWhoseDocker(t *testing.T) {
	uid, gid := other(t)
	sockets := filepath.Join(t.TempDir(), "sockets")
	if err := os.Mkdir(sockets, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(sockets, 0, gid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sockets, 0o710); err != nil { //nolint:gosec // that is the point
		t.Fatal(err)
	}
	const mine, others, missing = 0, 1, 2
	for name, tc := range map[string]struct {
		socket    int
		apart     bool
		says, err string
	}{
		"my own":                    {mine, false, "The agents' Docker runs as root, the account of this runner.", ""},
		"another's, not named":      {others, false, "", "name it with --agents-account"},
		"another's":                 {others, true, "The agents' Docker runs as nobody, an account of its own.", ""},
		"my own, but should not be": {mine, true, "", "this runner's own account"},
		"not there yet":             {missing, true, "Trouble: Docker does not answer", ""},
	} {
		t.Run(name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "docker.sock")
			if tc.socket != missing {
				put(t, socket, "")
			}
			if tc.socket == others {
				if err := os.Chown(socket, uid, gid); err != nil {
					t.Fatal(err)
				}
			}
			fakeDocker(t, socket)
			o := serveOptions{sandbox: "docker", image: "worker:abc", stateDir: t.TempDir()}
			if tc.apart {
				o.account = accountOptions{"nobody", sockets}
			}
			said := ""
			err := o.whose(t.Context(), func(line string) { said += line })
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("it fails with %v", err)
			}
			if !strings.HasPrefix(said, tc.says) || tc.says == "" && said != "" {
				t.Errorf("it says %q", said)
			}
		})
	}
}
