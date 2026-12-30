package sim

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/docker/worker"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// TestExportIsTheScripts: the simulator's export of a workspace holds what the
// real one's does (docker/worker/export.sh), for the workspaces it has.
func TestExportIsTheScripts(t *testing.T) {
	script, err := worker.Files.ReadFile("export.sh")
	if err != nil {
		t.Fatal(err)
	}
	h := &Hub{w: &World{}}
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	h.must(root, "agent", "init", "-q", "-b", "task", ws)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ws, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(name, text string) string {
		write(name, text)
		h.must(ws, "agent", "add", "-A")
		h.must(ws, "agent", "commit", "-q", "-m", name)
		return h.must(ws, "agent", "rev-parse", "HEAD")
	}
	commit("a", "first\n")
	base := commit("a", "second\n")
	m := &machine{w: &World{hub: h}, dir: root}
	b := &box{spec: runner.Spec{Workspace: ws, Branch: "task", Agent: model.RunAgent{ID: 1}}, base: base}

	// refs reads a bundle into a copy of the runner's repository, and gives
	// each ref's tree: the commits of the snapshot differ in their author.
	refs := func(bundle []byte) string {
		t.Helper()
		dir := t.TempDir()
		file := filepath.Join(dir, "bundle")
		if err := os.WriteFile(file, bundle, 0o600); err != nil {
			t.Fatal(err)
		}
		into := filepath.Join(dir, "into.git")
		h.must(root, "agent", "init", "-q", "--bare", into)
		h.must(into, "agent", "fetch", "-q", ws, base+":refs/base")
		h.must(into, "agent", "fetch", "-q", file, "refs/*:refs/got/*")
		return h.must(into, "agent", "for-each-ref", "--format=%(refname) %(tree)", "refs/got")
	}
	for _, step := range []struct {
		name string
		do   func()
		want int // refs in the bundle
	}{
		{"nothing done", func() {}, 1},
		{"a commit", func() { commit("b", "work\n") }, 1},
		{"uncommitted lines", func() { write("b", "work\nmore\n"); write("new", "file\n") }, 2},
	} {
		step.do()
		var ours bytes.Buffer
		if err := m.export(b, &ours); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-s", "--", ws, "task", base, t.TempDir())
		cmd.Stdin = bytes.NewReader(script)
		var errs bytes.Buffer
		cmd.Stderr = &errs
		theirs, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: export.sh: %v: %s", step.name, err, &errs)
		}
		got, want := refs(ours.Bytes()), refs(theirs)
		if got != want || strings.Count(got, "\n")+1 != step.want {
			t.Errorf("%s: the bundles differ, or hold other than %d refs:\nours:\n%s\nthe script's:\n%s", step.name, step.want, got, want)
		}
	}
}
