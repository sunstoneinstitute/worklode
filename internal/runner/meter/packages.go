package meter

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/sumdb/dirhash"
)

// packagesPath is where the meter serves packages, on each agent's socket. A
// registry has its own directory in it: go, npm and pypi.
const packagesPath = "/packages/"

// packages serves what the lock files name, and nothing else.
//
// A registry looks harmless, but a request to one can carry data out: the Go
// proxy asks the host in a module's path for the module, and with npm and PyPI
// everybody can publish names and read how often each was fetched. So a request
// here only picks one of the files that a person has agreed to. The meter asks
// the registry for it in its own words, once for all agents on the host.
type packages struct {
	m      *Meter
	cache  *cache
	client *http.Client
	ctx    context.Context // ends with the meter
	end    context.CancelFunc
	// Tests replace these.
	registries map[string]string
	largest    int64 // the go command has the same limit for modules
}

func newPackages(m *Meter, dir string) (*packages, error) {
	c, err := newCache(dir)
	if err != nil {
		return nil, err
	}
	p := &packages{m: m, cache: c, largest: 500 << 20, registries: map[string]string{
		"go": "https://proxy.golang.org/", "npm": "https://registry.npmjs.org/", "pypi": "https://pypi.org/simple/",
	}}
	p.ctx, p.end = context.WithCancel(context.Background())
	p.client = &http.Client{
		Transport: &http.Transport{
			Proxy: m.cfg.Proxy, DialContext: m.transport.DialContext, ForceAttemptHTTP2: true,
			TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: time.Minute,
			MaxIdleConnsPerHost: 64, IdleConnTimeout: 90 * time.Second,
		},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if r.URL.Scheme != "https" || len(via) >= 5 {
				return errors.New("the registry sends the meter elsewhere")
			}
			return nil
		},
	}
	return p, nil
}

// allowedPackages is what an agent may fetch.
func (m *Meter) allowedPackages(agentID int64) (*pins, error) {
	var locks []LockFile
	if m.cfg.Locks != nil {
		var err error
		if locks, err = m.cfg.Locks(agentID); err != nil {
			return nil, fmt.Errorf("the lock files of the agent's project: %w", err)
		}
	}
	pins, err := readLocks(locks)
	if err != nil {
		m.log.Error("a lock file cannot be read; the agent does not get all its packages", "agent", agentID, "err", err)
	}
	return pins, nil
}

func (p *packages) close() {
	p.end()
	p.cache.close()
	p.client.CloseIdleConnections()
}

// How a package that a lock file names was served.
const (
	packageCached   = "cached"
	packageFetched  = "fetched"
	packageMismatch = "mismatch" // the registry sent something else than the lock file names
	packageFailed   = "failed"   // the registry could not be reached or did not have it
)

var packageOutcomes = []string{packageCached, packageFetched, packageMismatch, packageFailed}

// errMismatch means that a file does not have the hash in the lock file.
var errMismatch = errors.New("what the registry sent does not have the hash that the lock file gives")

// newDependency is what an agent has to do when it needs another package.
// Programs show it in different places, so it is in the status line and in the
// body.
const newDependency = "A new dependency needs a person: report the task as blocked, and name the package and its version"

// serve answers one request of an agent.
func (p *packages) serve(w http.ResponseWriter, r *http.Request, a *account) {
	want := strings.TrimPrefix(r.URL.Path, packagesPath)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		p.m.cfg.Metrics.refused(refusedPackage)
		http.Error(w, "The meter hands out packages and takes nothing in.", http.StatusMethodNotAllowed)
		return
	}
	a.mu.Lock()
	pins := a.pins
	a.mu.Unlock()

	registry, below, _ := strings.Cut(want, "/")
	file, ok := pins.files[want]
	var err error
	switch part := strings.Split(strings.TrimSuffix(below, "/"), "/"); {
	case ok && file.text != "":
		_, _ = io.WriteString(w, file.text)
	case ok:
		err = p.send(w, r, registry, file.from+" "+file.hash, func(to *os.File) error {
			return p.fetch(to, p.registries[registry]+file.from, file.hash)
		})
	case registry == "pypi" && len(part) == 2 && part[0] == "simple" && pins.pypi[part[1]] != nil:
		err = p.sendIndex(w, r, part[1], pins.pypi[part[1]])
	case registry == "pypi" && len(part) == 4 && part[0] == "files" && pins.pypi[part[1]] != nil:
		err = p.sendPython(w, r, part[1], pins.pypi[part[1]], part[2], part[3])
	default:
		err = errNotPinned
	}
	switch {
	case err == nil:
	case errors.Is(err, errNotPinned):
		p.m.cfg.Metrics.refused(refusedPackage)
		p.m.log.Warn("the meter refused a package", "agent", a.agent, "package", clip(want))
		// Not 404: uv would say no more than that there is no such package.
		refusePackage(w, r, http.StatusGone, "Not in the lock files. "+newDependency,
			clip(want)+" is not in the lock files of the commit that this task started from. Nothing else can be fetched. "+newDependency+".")
	case errors.Is(err, errMismatch):
		p.m.log.Error("a package registry sent something else than the lock file names", "agent", a.agent, "package", clip(want))
		refusePackage(w, r, http.StatusBadGateway, "Wrong hash", clip(want)+": "+errMismatch.Error()+". Report the task as blocked on it.")
	case r.Context().Err() == nil:
		p.m.log.Warn("a package cannot be fetched", "agent", a.agent, "package", clip(want), "err", err)
		refusePackage(w, r, http.StatusBadGateway, "The meter cannot fetch this package now", "The meter cannot fetch "+clip(want)+" now. Try once more, and report the task as blocked on it when that fails too.")
	}
}

// errNotPinned means that no lock file names what was asked for.
var errNotPinned = errors.New("not in the lock files")

// refusePackage writes the answer itself, because net/http has no way to set
// the status line's text, and pnpm shows nothing else.
func refusePackage(w http.ResponseWriter, r *http.Request, status int, line, body string) {
	kind := "text/plain; charset=utf-8" // the go command shows no other
	if strings.HasPrefix(r.URL.Path, packagesPath+"npm/") {
		quoted, _ := json.Marshal(map[string]string{"error": body})
		kind, body = "application/json", string(quoted)
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, body, status)
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(buf, "HTTP/1.1 %d %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", status, line, kind, len(body))
	if r.Method != http.MethodHead {
		_, _ = buf.WriteString(body)
	}
	_ = buf.Flush()
}

// open returns a stored file, and has it fetched first when it is not there.
func (p *packages) open(ctx context.Context, registry, key string, fill func(*os.File) error) (*os.File, error) {
	f, filled, err := p.cache.get(ctx, registry+" "+key, func(to *os.File) error {
		err := fill(to)
		switch {
		case err == nil:
			p.m.cfg.Metrics.packaged(registry, packageFetched)
		case errors.Is(err, errMismatch):
			p.m.cfg.Metrics.packaged(registry, packageMismatch)
		case p.ctx.Err() == nil:
			p.m.cfg.Metrics.packaged(registry, packageFailed)
		}
		return err
	})
	if err == nil && !filled {
		p.m.cfg.Metrics.packaged(registry, packageCached)
	}
	return f, err
}

func (p *packages) send(w http.ResponseWriter, r *http.Request, registry, key string, fill func(*os.File) error) error {
	f, err := p.open(r.Context(), registry, key, fill)
	if err != nil {
		return err
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", time.Time{}, f)
	return nil
}

// fetch gets a file from a registry, and checks it unless pin is empty.
func (p *packages) fetch(to *os.File, from, pin string) error {
	ctx, cancel := context.WithTimeout(p.ctx, 15*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return err
	}
	if pin == "" {
		req.Header.Set("Accept", pypiJSON)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return p.m.clean(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the registry answered %d", resp.StatusCode)
	}
	n, err := io.Copy(to, io.LimitReader(resp.Body, p.largest+1))
	switch {
	case err != nil:
		return p.m.clean(err)
	case n > p.largest:
		return errTooLarge
	case pin == "":
		return nil
	}
	return checkHash(to, from, pin)
}

// checkHash compares a file with the hash that its lock file gives.
func checkHash(f *os.File, name, pin string) error {
	if strings.HasPrefix(pin, "h1:") {
		var got string
		var err error
		if strings.HasSuffix(name, ".mod") {
			got, err = dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) { return os.Open(f.Name()) })
		} else {
			got, err = dirhash.HashZip(f.Name(), dirhash.Hash1)
		}
		if err != nil || got != pin {
			return errMismatch
		}
		return nil
	}
	h, want := parseHash(pin)
	if h == nil {
		return errors.New("the lock file has no hash that the meter can check")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if string(h.Sum(nil)) != string(want) {
		return errMismatch
	}
	return nil
}

// parseHash reads npm's integrity, of which the strongest hash counts, and
// Python's sha256:<hex>.
func parseHash(pin string) (hash.Hash, []byte) {
	if digits, ok := strings.CutPrefix(pin, "sha256:"); ok {
		want, _ := hex.DecodeString(digits)
		return sha256.New(), want
	}
	for _, kind := range []struct {
		name string
		make func() hash.Hash
	}{{"sha512-", sha512.New}, {"sha384-", sha512.New384}, {"sha256-", sha256.New}, {"sha1-", sha1.New}} {
		for _, one := range strings.Fields(pin) {
			if coded, ok := strings.CutPrefix(one, kind.name); ok {
				coded, _, _ = strings.Cut(coded, "?")
				want, _ := base64.StdEncoding.DecodeString(coded)
				return kind.make(), want
			}
		}
	}
	return nil, nil
}

// pypiJSON is the form in which the meter reads and writes a Python index. pip
// and uv ask for it first.
const pypiJSON = "application/vnd.pypi.simple.v1+json"

// pythonIndex is a package's page in a Python index.
type pythonIndex struct {
	Meta struct {
		Version string `json:"api-version"`
	} `json:"meta"`
	Name  string       `json:"name"`
	Files []pythonFile `json:"files"`
}

type pythonFile struct {
	Filename string            `json:"filename"`
	URL      string            `json:"url"`
	Hashes   map[string]string `json:"hashes"`
	Requires string            `json:"requires-python,omitempty"`
	Yanked   json.RawMessage   `json:"yanked,omitempty"`
}

// index returns a package's page with the files that a lock file names. Lock
// files give hashes and pip's do not say which file has one, so the meter needs
// the page to find it. The page has no hash itself, but every file is checked.
func (p *packages) index(ctx context.Context, name string, hashes map[string]bool) (*pythonIndex, error) {
	key := name + " " + strings.Join(slices.Sorted(maps.Keys(hashes)), " ")
	f, err := p.open(ctx, "pypi", key, func(to *os.File) error {
		if err := p.fetch(to, p.registries["pypi"]+name+"/", ""); err != nil {
			return err
		}
		var page pythonIndex
		if _, err := to.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := json.NewDecoder(to).Decode(&page); err != nil {
			return fmt.Errorf("the page of %s cannot be read: %w", name, err)
		}
		page.Files = slices.DeleteFunc(page.Files, func(f pythonFile) bool {
			return !hashes["sha256:"+f.Hashes["sha256"]] || !strings.HasPrefix(f.URL, "https://")
		})
		if len(page.Files) == 0 { // do not keep such a page
			return fmt.Errorf("the page of %s has none of the files in the lock files", name)
		}
		short, err := json.Marshal(page)
		if err != nil {
			return err
		}
		if err := to.Truncate(0); err != nil {
			return err
		}
		_, err = to.WriteAt(short, 0)
		return err
	})
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var page pythonIndex
	if err := json.NewDecoder(f).Decode(&page); err != nil {
		return nil, err
	}
	return &page, nil
}

func (p *packages) sendIndex(w http.ResponseWriter, r *http.Request, name string, hashes map[string]bool) error {
	page, err := p.index(r.Context(), name, hashes)
	if err != nil {
		return err
	}
	for i, f := range page.Files {
		page.Files[i].URL = packagesPath + "pypi/files/" + name + "/sha256:" + f.Hashes["sha256"] + "/" + f.Filename
	}
	w.Header().Set("Content-Type", pypiJSON)
	return json.NewEncoder(w).Encode(page)
}

func (p *packages) sendPython(w http.ResponseWriter, r *http.Request, name string, hashes map[string]bool, pin, filename string) error {
	page, err := p.index(r.Context(), name, hashes)
	if err != nil {
		return err
	}
	for _, f := range page.Files {
		if "sha256:"+f.Hashes["sha256"] == pin && f.Filename == filename {
			return p.send(w, r, "pypi", pin, func(to *os.File) error { return p.fetch(to, f.URL, pin) })
		}
	}
	return errNotPinned
}

// PackageEnv is the environment that makes package managers in a sandbox fetch
// from the meter. base is the address inside the sandbox that leads to the
// agent's socket, as for AgentEnv.
func PackageEnv(base string) map[string]string {
	npm, pypi := base+packagesPath+"npm/", base+packagesPath+"pypi/simple/"
	return map[string]string{
		"GOPROXY": base + packagesPath + "go",
		// The meter has checked every module against go.sum. The checksum
		// database would be asked for modules by their paths, and with that
		// for whatever is in them.
		"GOSUMDB": "off",
		// pnpm reads the second one since version 11, npm and older ones the first.
		"npm_config_registry":  npm,
		"pnpm_config_registry": npm,
		// Otherwise pnpm looks up the age of every package in the lock file.
		"pnpm_config_minimum_release_age": "0",
		"npm_config_audit":                "false",
		"npm_config_fund":                 "false",
		"npm_config_update_notifier":      "false",
		"PIP_INDEX_URL":                   pypi,
		"PIP_DISABLE_PIP_VERSION_CHECK":   "1",
		"UV_DEFAULT_INDEX":                pypi,
	}
}
