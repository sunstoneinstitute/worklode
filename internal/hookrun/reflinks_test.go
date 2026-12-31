package hookrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hyperlinkTerminal makes cli.TerminalHyperlinks say yes for one test. TestMain
// pins TMUX for the package, so every other test runs with the hint off and
// asserts against output that does not depend on the developer's terminal.
func hyperlinkTerminal(t *testing.T) {
	t.Helper()
	t.Setenv("TMUX", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TERM_PROGRAM", "ghostty")
}

// TestSessionStartRefLinkHint: on a terminal known to render OSC 8, the brief
// carries the instruction to print ids as links to the configured server.
func TestSessionStartRefLinkHint(t *testing.T) {
	_, c, _ := newRealServer(t)
	root := initGitRepo(t)
	taskID, wtDir, _ := setupLeasedWorktree(t, c, root, "Linkable")
	hyperlinkTerminal(t)

	stdout, _ := runSessionStart(t, wtDir, "s-link")
	ctx := additionalContext(t, stdout)

	server := os.Getenv("LODE_SERVER")
	if server == "" {
		t.Fatal("precondition: test server did not set LODE_SERVER")
	}
	if !strings.Contains(ctx, server+"/<id>") {
		t.Fatalf("additionalContext missing the %s/<id> instruction: %q", server, ctx)
	}
	// A markdown link, which the harness's renderer turns into the escape.
	// Asking the agent for the escape bytes themselves got them printed raw
	// (WL-854), so the escape must not appear in the hint at all.
	if !strings.Contains(ctx, "[WL-7]("+server+"/WL-7)") {
		t.Fatalf("additionalContext missing the markdown link form: %q", ctx)
	}
	for _, ref := range []string{"WL-REQ-12", "WL-RULE-12", "WL-US-12"} {
		if !strings.Contains(ctx, ref) {
			t.Fatalf("additionalContext does not name the rule ref form %s: %q", ref, ctx)
		}
	}
	if strings.Contains(ctx, `\x1b]8;;`) || strings.Contains(ctx, "\x1b]8;;") {
		t.Fatalf("additionalContext asks the agent to emit escape bytes: %q", ctx)
	}
	if !strings.Contains(ctx, taskID) {
		t.Fatalf("hint displaced the brief; no task id in %q", ctx)
	}
}

// TestSessionStartRefLinkHintUnknownTerminal: an unknown terminal gets no
// hint, because a terminal that does not render the escape prints it raw.
func TestSessionStartRefLinkHintUnknownTerminal(t *testing.T) {
	_, c, _ := newRealServer(t)
	root := initGitRepo(t)
	_, wtDir, _ := setupLeasedWorktree(t, c, root, "Unlinkable")
	t.Setenv("TMUX", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TERM_PROGRAM", "dumb-term")

	ctx := additionalContext(t, mustStdout(runSessionStart(t, wtDir, "s-nolink")))
	if strings.Contains(ctx, "OSC 8") {
		t.Fatalf("unknown terminal got the hint: %q", ctx)
	}
}

// TestSessionStartRefLinksDisabled: ref_links = false in the repo config turns
// the hint off on a terminal that would otherwise get it.
func TestSessionStartRefLinksDisabled(t *testing.T) {
	_, c, _ := newRealServer(t)
	root := initGitRepo(t)
	taskID, wtDir, _ := setupLeasedWorktree(t, c, root, "Opted out")
	hyperlinkTerminal(t)

	if err := os.MkdirAll(filepath.Join(root, ".worklode"), 0o755); err != nil {
		t.Fatalf("create .worklode: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".worklode", "config.toml"),
		[]byte("ref_links = false\n"), 0o644); err != nil {
		t.Fatalf("write repo config: %v", err)
	}

	ctx := additionalContext(t, mustStdout(runSessionStart(t, wtDir, "s-optout")))
	if strings.Contains(ctx, "OSC 8") {
		t.Fatalf("ref_links = false still emitted the hint: %q", ctx)
	}
	if !strings.Contains(ctx, taskID) {
		t.Fatalf("brief missing from additionalContext: %q", ctx)
	}
}

// mustStdout drops the stderr half of a runSessionStart result.
func mustStdout(stdout, _ string) string { return stdout }

// writeClaudeSettings writes a Claude Code settings file at path.
func writeClaudeSettings(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestRefLinkHintLodePane: the hint is dropped only for Claude Code with
// lode-pane enabled in the user or project settings file (WL-REQ-1944).
func TestRefLinkHintLodePane(t *testing.T) {
	enabled := `{"enabledPlugins":{"lode-pane@lode":true}}`
	disabled := `{"enabledPlugins":{"lode-pane@lode":false}}`
	cases := []struct {
		name, harness, user, project string
		wantHint                     bool
	}{
		{"no settings", "", "", "", true},
		{"disabled", "", disabled, disabled, true},
		{"codex with pane enabled", "codex", enabled, enabled, true},
		{"user enabled", "", enabled, "", false},
		{"project enabled", "claude-code", "", enabled, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hyperlinkTerminal(t)
			t.Setenv("LODE_SERVER", "http://lode.test")
			home := t.TempDir()
			t.Setenv("HOME", home)
			root := initGitRepo(t)
			if tc.user != "" {
				writeClaudeSettings(t, filepath.Join(home, ".claude", "settings.json"), tc.user)
			}
			if tc.project != "" {
				writeClaudeSettings(t, filepath.Join(root, ".claude", "settings.json"), tc.project)
			}
			got := refLinkHint(Options{Harness: tc.harness}, root)
			if (got != "") != tc.wantHint {
				t.Fatalf("hint = %q, want hint %v", got, tc.wantHint)
			}
		})
	}
}
