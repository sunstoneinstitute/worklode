// Package plantest stands in for Claude Code on the runner's machine, so that a
// night on a person's plan can be tried without a login and without a model.
package plantest

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

//go:embed claude.py
var claude []byte

// Claude is an installed stand-in.
type Claude struct{ dir string }

// Start is one start of it.
type Start struct {
	Args []string
	Env  map[string]string
	Dir  string
	InIt []string `json:"in_it"` // what was in the directory
}

// Install puts the stand-in in dir under the name claude. claude.py says what it
// does and what can be set.
func Install(dir string) (Claude, error) {
	return Claude{dir}, os.WriteFile(filepath.Join(dir, "claude"), claude, 0o755) //nolint:gosec // it is a program
}

// Program is the path of the stand-in.
func (c Claude) Program() string { return filepath.Join(c.dir, "claude") }

// Set replaces what the stand-in says of the account and its limits.
func (c Claude) Set(settings map[string]any) error {
	b, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	name := filepath.Join(c.dir, "claude.json")
	if err := os.WriteFile(name+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(name+".new", name)
}

// Starts are all starts so far, but for those that only asked for the login.
func (c Claude) Starts() ([]Start, error) {
	b, err := os.ReadFile(filepath.Join(c.dir, "starts.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []Start
	for line := range strings.Lines(string(b)) {
		var s Start
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			return nil, err
		}
		all = append(all, s)
	}
	return all, nil
}
