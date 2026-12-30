package reviewer

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
)

// fakeAgent installs a stand-in for Claude Code that records how it was run
// and answers with output as its structured answer.
func fakeAgent(t *testing.T, output string) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "claude")
	ans, err := json.Marshal(map[string]any{"is_error": false, "structured_output": json.RawMessage(output), "total_cost_usd": 0.25})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "answer"), ans, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nd=" + dir + "\nprintf '%s\\n' \"$@\" >$d/args\nenv >$d/env\npwd >$d/pwd\ncat >$d/stdin\ncat $d/answer\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, dir
}

func read(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestReviewVerdict: only a blocker the reviewer is sure enough of stops a
// change, and an earlier finding it does not clear stops it too.
func TestReviewVerdict(t *testing.T) {
	t.Parallel()
	finding := func(sev, conf string) string {
		return `{"file":"a.go","line":1,"title":"t","detail":"d","failure":"f","severity":"` + sev + `","confidence":` + conf + `}`
	}
	earlier := []Earlier{{ID: 7, File: "a.go", Line: 1, Text: "old"}, {ID: 8, File: "a.go", Line: 2, Text: "older"}}
	for _, tc := range []struct {
		name, output, want string
		earlier            []Earlier
		resolved           []int64
	}{
		{"clean", `{"summary":"s","findings":[],"needs_person":[]}`, "approved", nil, nil},
		{"minor", `{"summary":"s","findings":[` + finding("minor", "1") + `],"needs_person":[]}`, "approved", nil, nil},
		{"unsure", `{"summary":"s","findings":[` + finding("blocker", "0.5") + `],"needs_person":[]}`, "approved", nil, nil},
		{"blocker", `{"summary":"s","findings":[` + finding("minor", "1") + `,` + finding("blocker", "0.9") + `],"needs_person":[]}`, "changes_requested", nil, nil},
		{"earlier still open", `{"summary":"s","findings":[],"needs_person":[],"resolved":[7]}`, "changes_requested", earlier, []int64{7}},
		{"earlier all gone", `{"summary":"s","findings":[],"needs_person":[],"resolved":[7,8,99]}`, "approved", earlier, []int64{7, 8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bin, _ := fakeAgent(t, tc.output)
			r, err := Review(t.Context(), Change{Diff: "diff --git a/a.go b/a.go\n", Tree: t.TempDir(), Earlier: tc.earlier}, Options{Bin: bin})
			if err != nil {
				t.Fatal(err)
			}
			if r.Verdict != tc.want || !slices.Equal(r.Resolved, tc.resolved) {
				t.Errorf("verdict %q resolved %v, want %q %v", r.Verdict, r.Resolved, tc.want, tc.resolved)
			}
			if r.CostUSD != 0.25 || r.Model != defaultModel {
				t.Errorf("cost %v model %q", r.CostUSD, r.Model)
			}
			if tc.name == "blocker" && r.Findings[0].Severity != "blocker" {
				t.Error("the finding that stops the change should come first")
			}
		})
	}
}

// TestAgentIsConfined: the agent gets file-reading tools only, takes no
// configuration from the change it reads, and none of this machine's other
// credentials.
func TestAgentIsConfined(t *testing.T) {
	t.Setenv("GH_TOKEN", "secret-gh")
	t.Setenv("LODE_TOKEN", "secret-lode")
	t.Setenv("ANTHROPIC_API_KEY", "own-key")
	bin, dir := fakeAgent(t, `{"summary":"s","findings":[],"needs_person":[]}`)
	tree := t.TempDir()
	if _, err := Review(t.Context(), Change{Title: "T", Body: "B", Diff: "diff --git a/x b/x\n+line", Tree: tree}, Options{Bin: bin}); err != nil {
		t.Fatal(err)
	}
	args := read(t, dir, "args")
	for _, want := range []string{"--tools\nRead,Grep,Glob\n", "--setting-sources\n\n", "--strict-mcp-config\n", "--disable-slash-commands\n", "--permission-mode\ndefault\n"} {
		if !strings.Contains(args, want) {
			t.Errorf("arguments lack %q", want)
		}
	}
	env := read(t, dir, "env")
	if strings.Contains(env, "secret-") || !strings.Contains(env, "ANTHROPIC_API_KEY=own-key") {
		t.Error("the agent must see its own key and no other credential")
	}
	if got, _ := filepath.EvalSymlinks(strings.TrimSpace(read(t, dir, "pwd"))); got != must(filepath.EvalSymlinks(tree)) {
		t.Errorf("the agent ran in %q, want the exported tree", got)
	}
	if in := read(t, dir, "stdin"); !strings.Contains(in, "<change_title>\nT\n") || !strings.Contains(in, "+line") {
		t.Errorf("prompt lacks the change:\n%s", in)
	}
	if got := read(t, tree, diffFile); !strings.Contains(got, "+line") {
		t.Errorf("diff file = %q", got)
	}
}

func must(s string, err error) string {
	if err != nil {
		panic(err)
	}
	return s
}

func TestReviewErrors(t *testing.T) {
	t.Parallel()
	if _, err := Review(t.Context(), Change{Diff: "\n", Tree: t.TempDir()}, Options{}); !errors.Is(err, ErrEmptyChange) {
		t.Errorf("empty change = %v", err)
	}
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho not signed in >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Review(t.Context(), Change{Diff: "x", Tree: t.TempDir()}, Options{Bin: bin}); err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Errorf("a failing agent = %v, want its own words", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Review(ctx, Change{Diff: "x", Tree: t.TempDir()}, Options{Bin: bin}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled = %v", err)
	}
}

// TestLoad: the change is the diff from the merge base, the tree is the head's
// files with no history, and generated files lose their hunks.
func TestLoad(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if err := gitexec.Run(repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("a.go", "one\n")
	write("go.sum", "x\n")
	git("add", "-A")
	git("commit", "-qm", "base")
	git("checkout", "-qb", "change")
	write("a.go", "two\n")
	write("go.sum", "y\n")
	if err := os.Symlink("/etc/passwd", filepath.Join(repo, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.go", filepath.Join(repo, "in")); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "Change a\n\nBecause.")
	git("checkout", "-q", "main")
	write("later.go", "not in the change\n")
	git("add", "-A")
	git("commit", "-qm", "main moved")

	dir := t.TempDir()
	c, err := Load(t.Context(), repo, "main", "change", dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != "Change a" || c.Body != "Because." {
		t.Errorf("message = %q %q", c.Title, c.Body)
	}
	if !strings.Contains(c.Diff, "+two") || strings.Contains(c.Diff, "later.go") {
		t.Errorf("diff:\n%s", c.Diff)
	}
	if strings.Contains(c.Diff, "+y") || !strings.Contains(c.Diff, "[lockfile file, hunks left out]") {
		t.Errorf("the lockfile should keep its header only:\n%s", c.Diff)
	}
	if read(t, dir, "a.go") != "two\n" || read(t, dir, "in") != "two\n" {
		t.Error("the tree should hold the head's files")
	}
	for _, gone := range []string{".git", "later.go", "out"} {
		if _, err := os.Lstat(filepath.Join(dir, gone)); err == nil {
			t.Errorf("%s should not be in the tree", gone)
		}
	}
}

// TestUntarStaysInside: no entry of the archive writes or links outside dir.
func TestUntarStaysInside(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	add := func(h tar.Header, body string) {
		h.Size, h.Mode = int64(len(body)), 0o644
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	add(tar.Header{Name: "../evil", Typeflag: tar.TypeReg}, "x")
	add(tar.Header{Name: "d/up", Typeflag: tar.TypeSymlink, Linkname: "../../secret"}, "")
	add(tar.Header{Name: "d/abs", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, "")
	// Each looks local by its text; together they climb out.
	add(tar.Header{Name: "a/b/top", Typeflag: tar.TypeSymlink, Linkname: "../.."}, "")
	add(tar.Header{Name: "climb", Typeflag: tar.TypeSymlink, Linkname: "a/b/top/../secret"}, "")
	add(tar.Header{Name: "d/ok", Typeflag: tar.TypeReg}, "y")
	add(tar.Header{Name: "fine", Typeflag: tar.TypeSymlink, Linkname: "d/ok"}, "")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	if err := os.WriteFile(filepath.Join(parent, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "tree")
	if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := untar(&b, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(parent, "evil")); err == nil {
		t.Error("wrote outside the tree")
	}
	for _, l := range []string{"d/up", "d/abs", "climb"} {
		if _, err := os.Lstat(filepath.Join(dir, l)); err == nil {
			t.Errorf("kept %s, a link out of the tree", l)
		}
	}
	if read(t, dir, "d", "ok") != "y" || read(t, dir, "fine") != "y" {
		t.Error("lost a file")
	}
}

func TestClip(t *testing.T) {
	t.Parallel()
	if got := clip("ab\ncd\nef\n", 7, "[cut]"); got != "ab\ncd\n[cut]\n" {
		t.Errorf("clip = %q", got)
	}
	if got := clip("short", 7, "[cut]"); got != "short" {
		t.Errorf("clip = %q", got)
	}
}
