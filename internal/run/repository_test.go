package run

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// repositoryFiles calls look with every file of this repository that the
// wanted ending fits.
func repositoryFiles(t *testing.T, ending string, look func(name, text string)) {
	t.Helper()
	const root = "../.."
	n := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".worktrees", "node_modules", "testdata", "dist":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ending) || !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		n++
		look(filepath.ToSlash(rel), string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 10 {
		t.Fatalf("only %d files end in %s, so this test looks in the wrong place", n, ending)
	}
}

// A package that can start programs is on the list of those that let their
// caller say which, or was looked at and does not.
func TestStartersAreKnown(t *testing.T) {
	const module = "github.com/sunstoneinstitute/worklode/"
	fixed := []string{ // they start what they name themselves
		"internal/cli", "internal/cmd", "internal/derive", "internal/ffmpeg", "internal/gate", "internal/githooks", "internal/localbus", "internal/statusline",
		"internal/worktree",
	}
	p := DefaultPolicy()
	starts := map[string]string{}
	repositoryFiles(t, ".go", func(name, text string) {
		dir := path.Dir(name)
		if strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "cmd/") || matchAny(p.Starters, module+dir) || slices.Contains(fixed, dir) {
			return
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, text, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range f.Imports {
			if what, err := strconv.Unquote(im.Path.Value); err == nil && (p.importDoes(what) == doesStart || p.importDoes(what) == doesLoad) {
				starts[dir] = what
			}
		}
	})
	for dir, what := range starts {
		t.Errorf("%s imports %s. When a caller can say what it starts, add it to Policy.Starters; otherwise to the list in this test.", dir, what)
	}
}

// A document that agents are sent to is one of their instructions.
func TestDocumentsForAgentsAreHeld(t *testing.T) {
	reDoc := regexp.MustCompile(`\bdocs/[\w/.-]+\.md\b`)
	p := DefaultPolicy()
	told := p.Paths[slices.IndexFunc(p.Paths, func(r PathRule) bool { return r.Reason == "what agents are told" })]
	repositoryFiles(t, ".md", func(name, text string) {
		if !matchAny(told.Globs, name) || strings.HasPrefix(name, "docs/") {
			return
		}
		for _, doc := range reDoc.FindAllString(text, -1) {
			if _, err := os.Stat(filepath.Join("../..", doc)); err == nil && !matchAny(told.Globs, doc) {
				t.Errorf("%s sends agents to %s, which a run may change without a person. Add it to \"what agents are told\" in DefaultPolicy.", name, doc)
			}
		}
	})
}
