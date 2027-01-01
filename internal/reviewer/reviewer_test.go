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

// fakeAgent installs a stand-in for Claude Code that records how it was run.
// It answers with output as the reader's structured answer, and gives finding i
// weights[i] when asked to weigh.
func fakeAgent(t *testing.T, output string, weights ...float64) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "claude")
	ws := []map[string]any{}
	for i, w := range weights {
		ws = append(ws, map[string]any{"finding": i, "why": "because", "real": 1, "fix": w})
	}
	for name, out := range map[string]any{"read": json.RawMessage(output), "weigh": map[string]any{"weights": ws}} {
		ans, err := json.Marshal(map[string]any{"is_error": false, "structured_output": out, "total_cost_usd": 0.25})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".answer"), ans, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\ncase \"$*\" in *'\"weights\"'*) d=" + dir + "/weigh ;; *) d=" + dir + "/read ;; esac\n" +
		"printf '%s\\n' \"$@\" >$d.args\nenv >$d.env\npwd >$d.pwd\ncat >$d.stdin\ncat $d.answer\n"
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

// TestReviewVerdict: the weigher decides, not the reader's own severity. The
// findings stop the change by their combined weight, the smallest ones are left
// out of what must be settled, and an earlier finding the reader does not clear
// stops it too.
func TestReviewVerdict(t *testing.T) {
	t.Parallel()
	found := func(titles ...string) string {
		var fs []map[string]any
		for _, n := range titles {
			fs = append(fs, map[string]any{"file": "a.go", "line": 1, "title": n, "detail": "d", "failure": "f", "severity": "blocker", "confidence": 1})
		}
		b, err := json.Marshal(map[string]any{"summary": "s", "findings": fs, "needs_person": []string{}, "resolved": []int{7, 7, 9}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	old := []Earlier{{ID: 7, File: "a.go", Line: 1, Text: "old"}}
	for _, tc := range []struct {
		name, output string
		weights      []float64
		earlier      []Earlier
		want         string
		stops        []string // in the order reported
		resolved     []int64
		cost         float64
	}{
		{"clean", found(), nil, nil, "approved", nil, nil, 0.25},
		{"all light", found("a", "b"), []float64{0.4, 0.49}, nil, "approved", nil, nil, 0.5},
		{"one heavy", found("a", "b", "c"), []float64{0.1, 0.3, 0.8}, nil, "changes_requested", []string{"c", "b"}, nil, 0.5},
		{"several middling", found("a", "b", "c"), []float64{0.5, 0.5, 0.5}, nil, "changes_requested", []string{"a", "b", "c"}, nil, 0.5},
		{"many small", found("a", "b", "c", "d", "e", "f", "g", "h", "i", "j"), slices.Repeat([]float64{0.2}, 10), nil, "approved", nil, nil, 0.5},
		{"earlier gone", found(), nil, old, "approved", nil, []int64{7}, 0.25},
		{"earlier still open", found(), nil, append(old, Earlier{ID: 8}), "changes_requested", nil, []int64{7}, 0.25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bin, _ := fakeAgent(t, tc.output, tc.weights...)
			r, err := Review(t.Context(), Change{Diff: "diff --git a/a.go b/a.go\n", Tree: t.TempDir(), Earlier: tc.earlier}, Options{Model: "sonnet", Bin: bin})
			if err != nil {
				t.Fatal(err)
			}
			var stops []string
			for _, f := range r.Findings {
				if f.Stops {
					stops = append(stops, f.Title)
				}
			}
			if r.Verdict != tc.want || !slices.Equal(stops, tc.stops) || !slices.Equal(r.Resolved, tc.resolved) || r.CostUSD != tc.cost {
				t.Errorf("verdict %q stops %v resolved %v cost %v, want %q %v %v %v", r.Verdict, stops, r.Resolved, r.CostUSD, tc.want, tc.stops, tc.resolved, tc.cost)
			}
		})
	}
	for name, weights := range map[string][]float64{"a finding without a weight": {0.1}, "a weight in percent": {0.1, 40}, "a weight below zero": {-1, 0.1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bin, _ := fakeAgent(t, found("a", "b"), weights...)
			if r, err := Review(t.Context(), Change{Diff: "diff --git a/a.go b/a.go\n", Tree: t.TempDir()}, Options{Model: "sonnet", Bin: bin}); err == nil {
				t.Errorf("verdict %q, want an error", r.Verdict)
			}
		})
	}
	// The later weight would silently replace the first and let the change through.
	t.Run("two weights for one finding", func(t *testing.T) {
		t.Parallel()
		bin, dir := fakeAgent(t, found("a"), 0.95)
		answer := strings.Replace(read(t, dir, "weigh.answer"), `"weights":[`, `"weights":[{"finding":0,"why":"because","real":1,"fix":0.05},`, 1)
		if err := os.WriteFile(filepath.Join(dir, "weigh.answer"), []byte(answer), 0o600); err != nil {
			t.Fatal(err)
		}
		if r, err := Review(t.Context(), Change{Diff: "diff --git a/a.go b/a.go\n", Tree: t.TempDir()}, Options{Model: "sonnet", Bin: bin}); err == nil || !strings.Contains(err.Error(), "two weights") {
			t.Errorf("verdict %q, error %v", r.Verdict, err)
		}
	})
}

// TestWeighInput: the weigher reads the diff of the files the findings name,
// under the old or the new name, and the names of the others.
func TestWeighInput(t *testing.T) {
	t.Parallel()
	c := Change{Title: "T", Body: "B", Diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n+in a\n" +
		"diff --git a/old.go b/new.go\nrename from old.go\nrename to new.go\n@@ -1 +1 @@\n+in new\n" +
		"diff --git a/gone.go b/gone.go\n--- a/gone.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-in gone\n" +
		"diff --git a/p q.png b/p q.png\nBinary files differ\n"}
	in := weighInput(c, []Finding{{File: "old.go", Line: 3, Title: "X"}, {File: "gone.go", Line: 1, Title: "Y"}})
	for _, want := range []string{"+in new", "-in gone", "a.go\nnew.go\ngone.go\np q.png\n", "[0] old.go:3 X", "[1] gone.go:1 Y"} {
		if !strings.Contains(in, want) {
			t.Errorf("input lacks %q", want)
		}
	}
	if strings.Contains(in, "+in a") {
		t.Error("input holds the diff of a file no finding names")
	}
}

// TestAgentIsConfined: the agent gets file-reading tools only, takes no
// configuration from the change it reads, and none of this machine's other
// credentials.
func TestAgentIsConfined(t *testing.T) {
	t.Setenv("GH_TOKEN", "secret-gh")
	t.Setenv("LODE_TOKEN", "secret-lode")
	t.Setenv("ANTHROPIC_API_KEY", "own-key")
	bin, dir := fakeAgent(t, `{"summary":"s","findings":[{"file":"x","line":1,"title":"t","detail":"d","failure":"f"}],"needs_person":[]}`, 0.1)
	tree, spent := t.TempDir(), 0.0
	r, err := Review(t.Context(), Change{Title: "T", Body: "B", Diff: "diff --git a/x b/x\n+line", Tree: tree, Unread: []string{"g.go"}}, Options{Model: "sonnet", Bin: bin, Spent: func(usd float64) { spent += usd }})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NeedsPerson) != 1 || !strings.HasPrefix(r.NeedsPerson[0], "g.go ") {
		t.Errorf("needs a person %q, want the file the agents were not shown", r.NeedsPerson)
	}
	if spent != 0.5 {
		t.Errorf("spent $%v, want both agents counted", spent)
	}
	for _, stage := range []string{"read", "weigh"} {
		args := read(t, dir, stage+".args")
		for _, want := range []string{"--tools\nRead,Grep,Glob\n", "--setting-sources\n\n", "--strict-mcp-config\n", "--disable-slash-commands\n", "--permission-mode\ndefault\n"} {
			if !strings.Contains(args, want) {
				t.Errorf("%s: arguments lack %q", stage, want)
			}
		}
		env := read(t, dir, stage+".env")
		if strings.Contains(env, "secret-") || !strings.Contains(env, "ANTHROPIC_API_KEY=own-key") {
			t.Errorf("%s: the agent must see its own key and no other credential", stage)
		}
		if got, _ := filepath.EvalSymlinks(strings.TrimSpace(read(t, dir, stage+".pwd"))); got != must(filepath.EvalSymlinks(tree)) {
			t.Errorf("%s: the agent ran in %q, want the exported tree", stage, got)
		}
		if in := read(t, dir, stage+".stdin"); !strings.Contains(in, "<change_title>\nT\n") || !strings.Contains(in, "+line") {
			t.Errorf("%s: prompt lacks the change:\n%s", stage, in)
		}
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
	var spent []float64
	o := Options{Model: "sonnet", Bin: bin, Spent: func(usd float64) { spent = append(spent, usd) }}
	if _, err := Review(t.Context(), Change{Diff: "x", Tree: t.TempDir()}, o); err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Errorf("a failing agent = %v, want its own words", err)
	}
	o.Bin = filepath.Join(t.TempDir(), "absent")
	if _, err := Review(t.Context(), Change{Diff: "x", Tree: t.TempDir()}, o); err == nil {
		t.Error("a missing agent should be an error")
	}
	if !slices.Equal(spent, []float64{unknownCost, 0}) {
		t.Errorf("spent %v, want a guess for the agent that died and nothing for the one that never ran", spent)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Review(ctx, Change{Diff: "x", Tree: t.TempDir()}, Options{Model: "sonnet", Bin: bin}); !errors.Is(err, context.Canceled) {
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
	write("known.go", "// Code generated by x. DO NOT EDIT.\nbefore\n")
	git("add", "-A")
	git("commit", "-qm", "base")
	git("checkout", "-qb", "change")
	write("a.go", "two\n")
	write("go.sum", "y\n")
	write("claims.go", "// Code generated by hand. DO NOT EDIT.\nhidden\n")
	write("known.go", "// Code generated by x. DO NOT EDIT.\nafter\n")
	write("é.go", "accent\n")
	if err := os.Symlink("/etc/passwd", filepath.Join(repo, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.go", filepath.Join(repo, "in")); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "Change a\n\nBecause.")
	git("commit", "-qm", "Then more", "--allow-empty")
	git("checkout", "-q", "main")
	write("later.go", "not in the change\n")
	git("add", "-A")
	git("commit", "-qm", "main moved")

	dir := t.TempDir()
	c, err := Load(t.Context(), repo, "main", "change", dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != "Change a" || c.Body != "Because.\n\nThen more" {
		t.Errorf("message = %q %q", c.Title, c.Body)
	}
	if !strings.Contains(c.Diff, "+two") || strings.Contains(c.Diff, "later.go") {
		t.Errorf("diff:\n%s", c.Diff)
	}
	if strings.Contains(c.Diff, "+y") || !strings.Contains(c.Diff, "[lockfile file, hunks left out]") {
		t.Errorf("the lockfile should keep its header only:\n%s", c.Diff)
	}
	if strings.Contains(c.Diff, "+hidden") || strings.Contains(c.Diff, "+after") || !strings.Contains(c.Diff, "+++ b/é.go") {
		t.Errorf("generated files should lose their hunks, and names stay as they are:\n%s", c.Diff)
	}
	if !slices.Equal(c.Unread, []string{"claims.go"}) {
		t.Errorf("unread = %v, want the file this change marks as generated", c.Unread)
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
