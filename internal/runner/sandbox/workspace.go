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
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// This file is everything the host does with a workspace an agent has had in
// its hands. All of it goes through os.Root, which refuses to leave the
// directory whatever symlinks are in it, and none of it runs git. For a workspace
// in a volume docker/worker/look.py does the same, see volume.go.

const (
	resultFile = ".git/.worklode-result"
	logFile    = ".git/worklode-agent.log"
	// maxResult is far more than a pull request's body may hold.
	maxResult = 1 << 20
	// maxLog is how much is kept of one agent's log: its end, where the reason
	// is when it died.
	maxLog = 1 << 20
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
	return parseResult(b)
}

func parseResult(b []byte) *runner.Result {
	var res runner.Result
	if json.Unmarshal(b, &res) != nil || res.Outcome == "" {
		return nil
	}
	return &res
}

// keepLog copies the end of a dead agent's log to dir before the workspace goes.
// It is the only record of why an agent died, and it is a help, never a reason
// to keep a workspace: what cannot be copied is left out. The agent wrote it, so
// it is cleaned of everything a terminal would obey.
func keepLog(workspace, dir string, agentID int64) {
	if dir == "" {
		return
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return
	}
	defer root.Close()
	f, err := root.OpenFile(logFile, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	b, err := io.ReadAll(io.NewSectionReader(f, max(0, info.Size()-maxLog), maxLog))
	if err == nil {
		writeLog(dir, agentID, b)
	}
}

func writeLog(dir string, agentID int64, b []byte) {
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(b), "?"))
	_ = replaceFile(filepath.Join(dir, strconv.FormatInt(agentID, 10)+".log"), []byte(text), 0o600)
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
