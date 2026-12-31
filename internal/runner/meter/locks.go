package meter

import (
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

// LockFile is a file that names packages by version and hash.
type LockFile struct {
	Path string // in the repository
	Text string
}

// IsLockFile reports whether the meter reads the file with this path. It knows
// go.sum, pnpm-lock.yaml, uv.lock, and pip's requirements*.txt, of which it takes
// the lines with a hash. Every such file must be one that run.ReviewReason
// leaves to a person: otherwise an agent could land names of its own, and the
// next agent could fetch them.
func IsLockFile(p string) bool {
	switch base := path.Base(p); base {
	case "go.sum", "go.work.sum", "pnpm-lock.yaml", "uv.lock":
		return true
	default:
		return strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt")
	}
}

// pins is what the lock files allow a launch to fetch. A request is only
// looked up here, and nothing of it is sent on.
type pins struct {
	files map[string]pinned          // by their paths below /packages/
	pypi  map[string]map[string]bool // a package's hashes, whatever files they are of
}

// pinned is one file at a registry.
type pinned struct {
	from string // below the registry's address
	hash string // as the lock file writes it
	text string // the whole file, when the meter needs no registry for it
}

// readLocks reads every lock file. What was read before an error counts, so one
// bad file does not keep a launch from the packages of the others.
func readLocks(files []LockFile) (*pins, error) {
	p := &pins{files: map[string]pinned{}, pypi: map[string]map[string]bool{}}
	var bad []error
	for _, f := range files {
		read := p.readRequirements
		switch path.Base(f.Path) {
		case "go.sum", "go.work.sum":
			read = p.readGoSum
		case "pnpm-lock.yaml":
			read = p.readPnpm
		case "uv.lock":
			read = p.readUv
		}
		if err := read(f.Text); err != nil {
			bad = append(bad, fmt.Errorf("%s: %w", f.Path, err))
		}
	}
	return p, errors.Join(bad...)
}

// readGoSum pins a module's go.mod and, where go.sum has a hash for it, its
// source.
func (p *pins) readGoSum(text string) error {
	for i, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		bad := fmt.Errorf("line %d cannot be read", i+1)
		part := strings.Fields(line)
		if len(part) != 3 {
			return bad
		}
		version, modOnly := strings.CutSuffix(part[1], "/go.mod")
		name, err := module.EscapePath(part[0])
		if err != nil {
			return bad
		}
		escaped, err := module.EscapeVersion(version)
		if err != nil {
			return bad
		}
		file := name + "/@v/" + escaped
		if modOnly {
			p.files["go/"+file+".mod"] = pinned{from: file + ".mod", hash: part[2]}
		} else {
			p.files["go/"+file+".zip"] = pinned{from: file + ".zip", hash: part[2]}
		}
		// go.sum has no hash for this one, and nothing in it is needed.
		p.files["go/"+file+".info"] = pinned{text: fmt.Sprintf("{\"Version\":%q}", version)}
	}
	return nil
}

var npmName = regexp.MustCompile(`^(@[A-Za-z0-9~_-][A-Za-z0-9._~-]*/)?[A-Za-z0-9~_-][A-Za-z0-9._~-]*$`)

// readPnpm pins what comes from the npm registry. A package from a git host or
// a web address is not the meter's to serve: a project that has one allows the
// host in .worklode/egress.txt.
func (p *pins) readPnpm(text string) error {
	docs := yaml.NewDecoder(strings.NewReader(text))
	for {
		var lock struct {
			Packages map[string]struct {
				Resolution struct {
					Integrity string `yaml:"integrity"`
					Tarball   string `yaml:"tarball"`
				} `yaml:"resolution"`
			} `yaml:"packages"`
		}
		if err := docs.Decode(&lock); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		for key, pkg := range lock.Packages {
			key, _, _ = strings.Cut(strings.TrimPrefix(key, "/"), "(")
			at := strings.LastIndex(key, "@")
			if at <= 0 || pkg.Resolution.Integrity == "" || pkg.Resolution.Tarball != "" {
				continue
			}
			name, version := key[:at], key[at+1:]
			if !npmName.MatchString(name) || !semver.IsValid("v"+version) {
				continue
			}
			file := name + "/-/" + path.Base(name) + "-" + version + ".tgz"
			p.files["npm/"+file] = pinned{from: file, hash: pkg.Resolution.Integrity}
		}
	}
}

func (p *pins) readUv(text string) error {
	type file struct {
		Hash string `toml:"hash"`
	}
	var lock struct {
		Package []struct {
			Name   string `toml:"name"`
			Source struct {
				Registry string `toml:"registry"`
			} `toml:"source"`
			Sdist  file   `toml:"sdist"`
			Wheels []file `toml:"wheels"`
		} `toml:"package"`
	}
	if err := toml.Unmarshal([]byte(text), &lock); err != nil {
		return err
	}
	for _, pkg := range lock.Package {
		if strings.TrimSuffix(pkg.Source.Registry, "/") != "https://pypi.org/simple" {
			continue
		}
		for _, f := range append(pkg.Wheels, pkg.Sdist) {
			p.python(pkg.Name, f.Hash)
		}
	}
	return nil
}

var (
	requirement     = regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9._-]*)\s*(?:\[[^\]]*\])?\s*==`)
	requirementHash = regexp.MustCompile(`--hash[= ](sha256:[0-9a-f]{64})`)
)

func (p *pins) readRequirements(text string) error {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\\\n", " "), "\n") {
		if m := requirement.FindStringSubmatch(line); m != nil {
			for _, h := range requirementHash.FindAllStringSubmatch(line, -1) {
				p.python(m[1], h[1])
			}
		}
	}
	return nil
}

var (
	pythonName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	pythonHash = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	pythonDash = regexp.MustCompile(`[-_.]+`)
)

// python pins a file of a package by its hash alone: a requirements file does
// not say what the file is called.
func (p *pins) python(name, hash string) {
	name = pythonDash.ReplaceAllString(strings.ToLower(name), "-")
	if !pythonName.MatchString(name) || !pythonHash.MatchString(hash) {
		return
	}
	if p.pypi[name] == nil {
		p.pypi[name] = map[string]bool{}
	}
	p.pypi[name][hash] = true
}
