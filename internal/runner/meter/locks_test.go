package meter

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/run"
)

func TestIsLockFile(t *testing.T) {
	for path, want := range map[string]bool{
		"go.sum": true, "tools/go.sum": true, "go.work.sum": true, "web/app/pnpm-lock.yaml": true, "py/uv.lock": true,
		"requirements.txt": true, "a/requirements-dev.txt": true, "dev-requirements.txt": false, "requirements/base.txt": false,
		"go.mod": false, "package.json": false, "my-go.sum": false, "uv.lock/x": false, "requirements.md": false,
	} {
		if IsLockFile(path) != want {
			t.Errorf("%s: %v", path, !want)
		}
	}
}

// TestLockFilesNeedAPerson compares the meter with the rules for what a run may
// merge on its own. An agent that could land a lock file the meter reads would
// choose what the next one may fetch.
func TestLockFilesNeedAPerson(t *testing.T) {
	for _, name := range []string{
		"go.sum", "go.work.sum", "pnpm-lock.yaml", "uv.lock", "requirements.txt", "requirements-dev.txt", "requirements_test.txt",
		"dev-requirements.txt", "test_requirements.txt", "my.requirements.txt",
	} {
		for _, dir := range []string{"", "docs/", "a/b/testdata/"} {
			for _, status := range []string{"A", "M"} {
				d := run.Diff{Files: []run.DiffFile{{Path: dir + name, Status: status, Added: []string{"# more"}}}}
				if IsLockFile(dir+name) && run.ReviewReason(d) == "" {
					t.Errorf("a run may merge %s (%s), which the meter reads", dir+name, status)
				}
			}
		}
	}
}

func TestReadLocks(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for name, c := range map[string]struct {
		file LockFile
		want []string // files with their hashes, or a package's hashes
		fail bool
	}{
		"go.sum": {file: LockFile{"go.sum", "example.com/A v1.0.0 h1:x=\nexample.com/A v1.0.0/go.mod h1:y=\n\nexample.com/b v2.0.0+incompatible/go.mod h1:z=\n"}, want: []string{
			"go/example.com/!a/@v/v1.0.0.info ", "go/example.com/!a/@v/v1.0.0.mod h1:y=", "go/example.com/!a/@v/v1.0.0.zip h1:x=",
			"go/example.com/b/@v/v2.0.0+incompatible.info ", "go/example.com/b/@v/v2.0.0+incompatible.mod h1:z=",
		}},
		"broken go.sum":  {file: LockFile{"x/go.sum", "example.com/a v1.0.0/go.mod h1:y=\n<<<<<<< HEAD\n"}, want: []string{"go/example.com/a/@v/v1.0.0.info ", "go/example.com/a/@v/v1.0.0.mod h1:y="}, fail: true},
		"no module path": {file: LockFile{"go.sum", "https://evil.example/?x v1.0.0 h1:x=\n"}, fail: true},
		"no version":     {file: LockFile{"go.sum", "example.com/a ../../x h1:x=\n"}, fail: true},
		"pnpm": {file: LockFile{"pnpm-lock.yaml", `
packages:
  /old@1.0.0(react@18.0.0):
    resolution: {integrity: sha512-old}
---
packages:
  '@s/n@1.0.0-rc.1':
    resolution: {integrity: sha512-n}
  peer@1.0.0(react@18.0.0(x@1.0.0)):
    resolution: {integrity: sha1-peer}
  https://codeload.github.com/a/b/tar.gz/abc:
    resolution: {tarball: https://codeload.github.com/a/b/tar.gz/abc}
  from-git@https://codeload.github.com/a/b/tar.gz/abc:
    resolution: {integrity: sha512-g, tarball: https://codeload.github.com/a/b/tar.gz/abc}
  elsewhere@1.0.0:
    resolution: {integrity: sha512-e, tarball: https://npm.example/elsewhere.tgz}
  no-hash@1.0.0:
    resolution: {}
  ../up@1.0.0:
    resolution: {integrity: sha512-u}
  local@file:../x:
    resolution: {integrity: sha512-l}
snapshots:
  other@1.0.0: {}
`}, want: []string{"npm/@s/n/-/n-1.0.0-rc.1.tgz sha512-n", "npm/old/-/old-1.0.0.tgz sha512-old", "npm/peer/-/peer-1.0.0.tgz sha1-peer"}},
		"no YAML": {file: LockFile{"pnpm-lock.yaml", "<<<<<<< HEAD\na: b\n"}, fail: true},
		"uv": {file: LockFile{"uv.lock", `
[[package]]
name = "one"
source = { registry = "https://pypi.org/simple" }
sdist = { url = "https://files.pythonhosted.org/x", hash = "sha256:` + a + `" }
wheels = [{ url = "https://files.pythonhosted.org/y", hash = "sha256:` + b + `" }, { hash = "md5:` + a + `" }, {}]
[[package]]
name = "ours"
source = { registry = "https://pypi.example/simple" }
sdist = { hash = "sha256:` + a + `" }
[[package]]
name = "local"
source = { virtual = "." }
`}, want: []string{"one sha256:" + a, "one sha256:" + b}},
		"no TOML": {file: LockFile{"uv.lock", "<<<<<<< HEAD\n"}, fail: true},
		"requirements": {file: LockFile{"requirements-dev.txt", "-r other.txt\n# a==1 --hash=sha256:" + a + "\n" +
			"One.Two[x,y] == 1.0 ; python_version > '3' \\\n --hash=sha256:" + a + " \\\n --hash=sha256:" + b + "\nno-hash==1.0\n" +
			"loose>=1 --hash=sha256:" + a + "\nweak==1 --hash=md5:" + a + "\n"}, want: []string{"one-two sha256:" + a, "one-two sha256:" + b}},
	} {
		p, err := readLocks([]LockFile{c.file, {"later/go.sum", "example.com/later v1.0.0/go.mod h1:l=\n"}})
		if (err != nil) != c.fail || err != nil && !strings.Contains(err.Error(), c.file.Path) {
			t.Errorf("%s: %v", name, err)
		}
		var got []string
		for path, f := range p.files {
			if !strings.HasPrefix(path, "go/example.com/later/") {
				got = append(got, path+" "+f.hash)
			}
		}
		for name, hashes := range p.pypi {
			for h := range hashes {
				got = append(got, name+" "+h)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if _, ok := p.files["go/example.com/later/@v/v1.0.0.mod"]; !ok {
			t.Errorf("%s: the next lock file was not read", name)
		}
	}
}

// ownLocks are the lock files of this repository.
func ownLocks(t *testing.T) []LockFile {
	var locks []LockFile
	for _, path := range []string{"go.sum", "web/app/pnpm-lock.yaml"} {
		text, err := os.ReadFile("../../../" + path)
		if err != nil {
			t.Fatal(err)
		}
		locks = append(locks, LockFile{path, string(text)})
	}
	return locks
}

func TestReadOwnLocks(t *testing.T) {
	locks := ownLocks(t)
	p, err := readLocks(locks)
	if err != nil {
		t.Fatal(err)
	}
	var tarballs int
	for path := range maps.Keys(p.files) {
		if strings.HasPrefix(path, "npm/") {
			tarballs++
		}
	}
	if want := strings.Count(locks[1].Text, "integrity: "); tarballs != want {
		t.Errorf("%d packages of %d", tarballs, want)
	}
}
