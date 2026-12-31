package run

import (
	"go/parser"
	"go/scanner"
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

// Folders that WL-REQ-1325 or the owner's order names as a whole. A person
// decides about every file in them, so also about a new one.
var wholeFolders = []string{
	".claude", ".github", ".worklode", "cmd/lode-gate-check", "cmd/lode-hook", "cmd/lode-migrate", "cmd/lode-server", "deploy", "docker", "ns",
	"plugins", "scripts", "www",
	"internal/api/approvalflows", "internal/disttest", "internal/gate", "internal/gitexec", "internal/githooks", "internal/githubauth",
	"internal/graphserver", "internal/harness", "internal/hookcmd", "internal/hookrun", "internal/hooks", "internal/migrateapp", "internal/oidc",
	"internal/review", "internal/run", "internal/runner", "internal/serverapp", "internal/skillhash", "internal/skillstore", "internal/skillsync", "internal/watcher",
	"internal/worktree",
}

// Folders of which DefaultPolicy names single files, and why the rest of each
// may merge without a person.
var sharedFolders = map[string]string{
	".":    "Next to the listed files are only documents. A file of another kind is not known, so it waits.",
	"docs": "TestDocumentsForAgentsAreHeld finds each document that agents are sent to.",
	// The code of every feature stands here. A line about sign-in, permissions,
	// the limits of a run or stored data is held in any file, and
	// TestFilesAboutApprovalsAreDecided finds the files about approvals.
	"internal/api":    "",
	"internal/cli":    "",
	"internal/cmd":    "",
	"internal/mcp":    "",
	"internal/model":  "",
	"internal/ui":     "",
	"internal/kg/iri": "One of its tests is the setting of a check, and TestTestsOfTheSourceAreHeld finds those.",
	"internal/store":  "Any line of its code is held, and a test of it changes nothing that is stored.",
}

// heldByItself says why a change of one harmless line in the file needs a
// person.
func heldByItself(name string) string {
	return ReviewReason(Diff{Files: []DiffFile{file(name, "+	x()")}})
}

func TestWholeFolders(t *testing.T) {
	names := []string{"brandnew.go", "brandnew_test.go", "brandnew.md", "brandnew/brandnew.go", "testdata/brandnew.json"}
	for _, name := range names {
		if why := heldByItself("internal/orders/" + name); why != "" {
			t.Fatalf("a new file %s is held in any folder, so this test shows nothing: %s", name, why)
		}
	}
	for _, dir := range wholeFolders {
		if _, err := os.Stat(filepath.Join("../..", dir)); err != nil {
			t.Errorf("%s is gone, so the list in this test is old", dir)
		}
		for _, name := range names {
			if heldByItself(dir+"/"+name) == "" {
				t.Errorf("a new file %s/%s merges without a person, and the folder is held as a whole", dir, name)
			}
		}
	}
	for _, dir := range []string{"internal/store", "internal/blobstore"} {
		if heldByItself(dir+"/brandnew.go") == "" {
			t.Errorf("new code in %s merges without a person", dir)
		}
	}
}

// Naming one file of a folder leaves every later file of it unseen. So the
// folder is held as a whole, or somebody said why the rest of it is harmless.
func TestNamedFilesHaveADecidedFolder(t *testing.T) {
	var single []string
	for _, r := range DefaultPolicy().Paths {
		for _, g := range r.Globs {
			if !strings.HasPrefix(g, "**/") && !strings.HasSuffix(g, "/**") {
				single = append(single, g)
			}
		}
	}
	undecided := map[string]string{}
	repositoryFiles(t, "", func(name, _ string) {
		dir := path.Dir(name)
		if _, ok := sharedFolders[dir]; ok || !matchAny(single, name) {
			return
		}
		if !slices.ContainsFunc(wholeFolders, func(w string) bool { return dir == w || strings.HasPrefix(dir, w+"/") }) {
			undecided[dir] = name
		}
	})
	for dir, name := range undecided {
		t.Errorf("DefaultPolicy names %s, and a new file next to it would pass unseen. Hold %s/** and add it to wholeFolders, or say in sharedFolders why the rest is harmless.", name, dir)
	}
}

// The review gate has files in folders that hold every feature. A file there
// that speaks of approvals is held, or was looked at and decides nothing.
func TestFilesAboutApprovalsAreDecided(t *testing.T) {
	reAbout := regexp.MustCompile(`(?i)approv|verdict|reviewer|branch_?rule|review_?(gate|round|guide)|change_?review`)
	// They show approvals and reviewers, or ask the server for something. The
	// server decides, in the files that are held.
	harmless := []string{
		"internal/api/brief.go", "internal/api/cockpit.go", "internal/api/deliverables.go", "internal/api/home.go", "internal/api/inbox.go",
		"internal/api/metrics.go", "internal/api/morningbrief.go", "internal/api/openapi.go", "internal/api/progressmerge.go",
		"internal/api/render.go", "internal/api/rules.go", "internal/api/timeline.go", "internal/api/web.go", "internal/cli/docs.go",
		"internal/cli/tasks.go", "internal/cli/timeline.go", "internal/cmd/completion.go", "internal/cmd/doc.go", "internal/cmd/doctor.go",
		"internal/cmd/project.go", "internal/cmd/root.go", "internal/cmd/rule.go", "internal/cmd/task.go", "internal/model/brief.go",
		"internal/model/doc.go", "internal/model/inlineref.go", "internal/model/project.go", "internal/model/task.go",
		"internal/model/taskdetail.go", "internal/model/timeline.go", "internal/ui/views.go",
	}
	p := DefaultPolicy()
	seen := map[string]bool{}
	repositoryFiles(t, "", func(name, text string) {
		if _, ok := sharedFolders[path.Dir(name)]; !ok || !strings.HasPrefix(name, "internal/") || p.isTest(name) || strings.HasSuffix(name, "_templ.go") {
			return
		}
		if !reAbout.MatchString(withoutComments(name, text)) || heldByItself(name) != "" {
			return
		}
		seen[name] = true
		if !slices.Contains(harmless, name) {
			t.Errorf("%s speaks of approvals, and a run may change it without a person. When it has a part in who approves what, or in what an approval does, "+
				"add it to \"the review gate\" in DefaultPolicy; otherwise to the list in this test.", name)
		}
	})
	for _, name := range harmless {
		if !seen[name] {
			t.Errorf("%s is held, is gone, or speaks of approvals no longer. Take it off the list in this test.", name)
		}
	}
}

// withoutComments returns the words of a file that do something.
func withoutComments(name, text string) string {
	var b strings.Builder
	if !strings.HasSuffix(name, ".go") {
		for l := range strings.Lines(text) {
			if !strings.HasPrefix(strings.TrimSpace(l), "//") {
				b.WriteString(l)
			}
		}
		return b.String()
	}
	fs := token.NewFileSet()
	var s scanner.Scanner
	s.Init(fs.AddFile(name, -1, len(text)), []byte(text), nil, 0)
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return b.String()
		}
		b.WriteString(lit + " ")
	}
}

// A test that reads the source of the repository holds it to a rule, and
// carries the exceptions in itself.
func TestTestsOfTheSourceAreHeld(t *testing.T) {
	reReads := regexp.MustCompile(`"go/(ast|parser)"|(WalkDir|ReadDir|Glob)\((filepath\.Join\()?"\.`)
	partOf := []string{ // they look at one function of their own package
		"internal/api/inboxdot_test.go", "internal/store/ideas_test.go",
	}
	repositoryFiles(t, "_test.go", func(name, text string) {
		if reReads.MatchString(text) && !slices.Contains(partOf, name) && heldByItself(name) == "" {
			t.Errorf("%s reads the source, and a run may change it without a person. Add it to \"the settings of a check\" in DefaultPolicy, or to the list in this test.", name)
		}
	})
}
