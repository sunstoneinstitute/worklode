package disttest

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// internal/trypage is lode-server for the "try Worklode" web page. Its login
// provider lets anyone sign in as anyone, so it must not reach anything that
// is shipped.

func TestShippedExecutablesDoNotImportTrypage(t *testing.T) {
	mains, err := exec.Command("go", "list", modulePath+"/cmd/...").Output()
	if err != nil {
		t.Fatalf("go list cmd/...: %v", err)
	}
	args := append([]string{"list", "-deps"}, strings.Fields(string(mains))...)
	deps, err := exec.Command("go", args...).Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	if !strings.Contains(string(deps), modulePath+"/internal/api") {
		t.Fatal("go list -deps did not report internal/api; are the entry points still there?")
	}
	if strings.Contains(string(deps), modulePath+"/internal/trypage") {
		t.Error("a shipped executable depends on internal/trypage")
	}
}

// Every Go file there needs js, wasm and the trypage tag, so no ordinary
// build, for any platform, compiles one.
func TestTrypageNeedsItsBuildTag(t *testing.T) {
	files, err := filepath.Glob("../trypage/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no files in internal/trypage (err %v)", err)
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(src), "//go:build js && wasm && trypage\n") {
			t.Errorf("%s does not start with the trypage build constraint", f)
		}
	}
}

// Only web/trypage/build.mjs passes the tag.
func TestNoShippedBuildPassesTheTrypageTag(t *testing.T) {
	root := "../.."
	tag := regexp.MustCompile(`-tags[ =]\S*trypage`)
	var files []string
	for _, pattern := range []string{"Makefile", "Dockerfile*", ".goreleaser*", ".github/workflows/*", "scripts/*", "deploy/*"} {
		found, _ := filepath.Glob(filepath.Join(root, pattern))
		files = append(files, found...)
	}
	if len(files) < 5 {
		t.Fatalf("found only %d build files", len(files))
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			continue // a directory
		}
		if tag.Match(src) {
			t.Errorf("%s builds with the trypage tag", f)
		}
	}
}
