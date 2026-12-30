package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// This file is everything the host does with a workspace an agent has had in
// its hands. All of it goes through os.Root, which refuses to leave the
// directory whatever symlinks are in it, and none of it runs git.

const (
	resultFile = ".git/.worklode-result"
	logFile    = ".git/worklode-agent.log"
	// maxResult is far more than a pull request's body may hold.
	maxResult = 1 << 20
	// maxEntries stops a workspace of millions of files from holding up the
	// runner. What was seen until then is a good enough answer.
	maxEntries = 300_000
)

// readResult returns what the wrapper wrote last, or nil when there is no
// Result that can be read.
func readResult(workspace string) *runner.Result {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil
	}
	defer root.Close()
	// Not blocking, or a planted named pipe would hold up the runner.
	f, err := root.OpenFile(resultFile, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > maxResult {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(f, maxResult))
	if err != nil {
		return nil
	}
	var res runner.Result
	if json.Unmarshal(b, &res) != nil || res.Outcome == "" {
		return nil
	}
	return &res
}

// lastActive is when anything in the workspace last changed, the agent's log
// included. Installed packages are skipped: they are many, and nobody works in
// them.
func lastActive(workspace string) time.Time {
	var latest time.Time
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return latest
	}
	defer root.Close()
	seen := 0
	// Files come and go under a live agent, so no error stops the walk.
	_ = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if seen++; seen > maxEntries {
			return fs.SkipAll
		}
		if d.IsDir() && path.Base(p) == "node_modules" {
			return fs.SkipDir
		}
		if info, err := d.Info(); err == nil && info.ModTime().After(latest) {
			latest = info.ModTime()
		}
		return nil
	})
	return latest
}

// removeWorkspace deletes the workspace, also the parts an agent made
// unwritable.
func removeWorkspace(workspace string) error {
	if !filepath.IsAbs(workspace) || filepath.Dir(workspace) == workspace {
		return fmt.Errorf("refusing to remove %q", workspace)
	}
	if err := os.RemoveAll(workspace); err == nil {
		return nil
	}
	root, err := os.OpenRoot(workspace)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	// A directory is made writable before it is read, so the walk gets into
	// the ones that were closed.
	_ = root.Chmod(".", 0o700)
	_ = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() && err == nil {
			_ = root.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(workspace)
}

// giveTo makes uid the owner of a fresh workspace. Only root can, and only
// root needs to: anybody else runs the sandbox under their own number.
func giveTo(workspace string, uid, gid int) error {
	return filepath.WalkDir(workspace, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, gid)
	})
}
