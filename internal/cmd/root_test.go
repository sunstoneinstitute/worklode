package cmd

import (
	"strings"
	"testing"
)

// TestShortcuts holds WL-REQ-305 L9: the top-level aliases are exactly the ones
// the `shortcuts` table names, each one resolving to a real nested command,
// and the table is the only place a top-level alias is declared.
func TestShortcuts(t *testing.T) {
	groupTopLevel()

	if len(shortcuts) > 3 {
		t.Errorf("WL-REQ-305 L9 closes the shortcut list at three; the table has %d. "+
			"Adding a fourth requires amending L9.", len(shortcuts))
	}

	for _, s := range shortcuts {
		path := strings.Join(s.target, " ")
		if len(s.target) < 2 {
			t.Errorf("shortcut %q: a shortcut aliases a nested command", path)
			continue
		}
		if s.reason == "" {
			t.Errorf("shortcut %q: needs the L9 reason it earns a shortcut", path)
		}

		// The target is a real, runnable command.
		target, rest := resolve(rootCmd, s.target)
		if len(rest) > 0 || target == rootCmd {
			t.Errorf("shortcut %q: `lode %s` is not a command", path, path)
			continue
		}
		if !target.Runnable() {
			t.Errorf("shortcut %q: `lode %s` is not runnable", path, path)
		}

		// And it is registered at the root, under the shortcuts heading.
		name := s.target[len(s.target)-1]
		top := findSub(rootCmd, name)
		if top == nil {
			t.Errorf("shortcut %q: `lode %s` is not registered at the root", path, name)
			continue
		}
		if top.GroupID != shortcutGroupID {
			t.Errorf("shortcut %q: `lode %s` is not in the shortcuts help group", path, name)
		}
		if s.argTarget != nil {
			at, rest := resolve(rootCmd, s.argTarget)
			if at == rootCmd || len(rest) > 1 || (len(rest) == 1 && at.Flags().Lookup(strings.TrimPrefix(rest[0], "--")) == nil) {
				t.Errorf("shortcut %q: argTarget `lode %s` is not a command", path, strings.Join(s.argTarget, " "))
			}
		}
		if top.Short != target.Short {
			t.Errorf("shortcut %q: `lode %s` and `lode %s` describe themselves differently",
				path, name, path)
		}
	}

	// No top-level alias outside the table. Cobra's Aliases is how `lode
	// ready` got in unnoticed; the table is meant to be the visible closed
	// set instead.
	for _, c := range rootCmd.Commands() {
		if isCobraGenerated(c.Name()) {
			continue
		}
		if len(c.Aliases) > 0 {
			t.Errorf("`lode %s` declares Aliases %v: top-level aliases belong in the "+
				"shortcuts table in root.go (061 §1 L9)", c.Name(), c.Aliases)
		}
	}
}

// TestHelpGroups checks `lode --help` puts the shortcuts under their own
// heading and leaves everything else under the ordinary one, rather than
// cobra's "Additional Commands:" fallback.
func TestHelpGroups(t *testing.T) {
	groupTopLevel()

	var out strings.Builder
	rootCmd.SetOut(&out)
	defer rootCmd.SetOut(nil)
	if err := rootCmd.Help(); err != nil {
		t.Fatalf("lode --help: %v", err)
	}
	help := out.String()

	for _, want := range []string{"Available Commands:", "Shortcuts:\n  board", "\n  next", "\n  status"} {
		if !strings.Contains(help, want) {
			t.Errorf("lode --help is missing %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "Additional Commands:") {
		t.Errorf("lode --help has ungrouped top-level commands:\n%s", help)
	}
	// Each shortcut is listed once, under its own heading.
	for _, name := range []string{"board", "next", "status"} {
		if n := strings.Count(help, "\n  "+name+" "); n != 1 {
			t.Errorf("%q appears %d times in lode --help, want 1:\n%s", name, n, help)
		}
	}
}
