package meter

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"golang.org/x/mod/sumdb/dirhash"
)

// fakeRegistries stands in for the Go proxy, npm and PyPI, below /go/, /npm/
// and /pypi/.
type fakeRegistries struct {
	srv *httptest.Server

	mu     sync.Mutex
	files  map[string]string
	asked  []string
	header []http.Header
	before func(http.ResponseWriter, *http.Request) // runs first when set
}

const (
	gomod  = "module example.com/Upper/one\n"
	tarOne = "the package one"
	wheel  = "a wheel, more or less"
	source = "the source of the same"
)

func hexHash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func integrity(s string) string {
	h := sha512.Sum512([]byte(s))
	return "sha512-" + base64.StdEncoding.EncodeToString(h[:])
}

func h1(t *testing.T, files map[string]string) string {
	t.Helper()
	var names []string
	for name := range files {
		names = append(names, name)
	}
	sum, err := dirhash.Hash1(names, func(name string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(files[name])), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func newFakeRegistries(t *testing.T) (*fakeRegistries, []LockFile) {
	inZip := map[string]string{"example.com/Upper/one@v1.2.3/go.mod": gomod, "example.com/Upper/one@v1.2.3/a.go": "package one\n"}
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for name, text := range inZip {
		w, _ := z.Create(name)
		io.WriteString(w, text)
	}
	z.Close()
	f := &fakeRegistries{}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	page := fmt.Sprintf(`{"meta":{"api-version":"1.3"},"name":"some-tool","versions":["1.0","2.0"],"files":[
		{"filename":"some_tool-1.0-py3-none-any.whl","hashes":{"sha256":%q},"url":"%s/files/w","requires-python":">=3.8","yanked":false,"core-metadata":{"sha256":"00"}},
		{"filename":"some_tool-1.0.tar.gz","hashes":{"sha256":%q},"url":"%s/files/s","requires-python":null,"yanked":"old"},
		{"filename":"some_tool-2.0.tar.gz","hashes":{"sha256":%q},"url":"%s/files/other","yanked":false}]}`,
		hexHash(wheel), f.srv.URL, hexHash(source), f.srv.URL, hexHash("another"), f.srv.URL)
	f.files = map[string]string{
		"/go/example.com/!upper/one/@v/v1.2.3.mod": gomod,
		"/go/example.com/!upper/one/@v/v1.2.3.zip": archive.String(),
		"/npm/one/-/one-1.0.0.tgz":                 tarOne,
		"/npm/@scope/two/-/two-2.0.0-rc.1.tgz":     "the package two",
		"/pypi/some-tool/":                         page,
		"/files/w":                                 wheel,
		"/files/s":                                 source,
		"/files/other":                             "another",
	}
	return f, []LockFile{
		{"go.sum", "example.com/Upper/one v1.2.3 " + h1(t, inZip) + "\nexample.com/Upper/one v1.2.3/go.mod " + h1(t, map[string]string{"go.mod": gomod}) + "\n"},
		{"web/pnpm-lock.yaml", "lockfileVersion: '9.0'\n\npackages:\n\n  one@1.0.0:\n    resolution: {integrity: " + integrity(tarOne) + "}\n\n" +
			"  '@scope/two@2.0.0-rc.1':\n    resolution: {integrity: " + integrity("the package two") + "}\n"},
		{"requirements.txt", "Some_Tool==1.0 \\\n    --hash=sha256:" + hexHash(wheel) + " \\\n    --hash=sha256:" + hexHash(source) + "\n"},
	}
}

func (f *fakeRegistries) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.asked, f.header = append(f.asked, r.Method+" "+r.RequestURI), append(f.header, r.Header)
	text, ok := f.files[r.URL.Path]
	before := f.before
	f.mu.Unlock()
	if before != nil {
		before(w, r)
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	io.WriteString(w, text)
}

func (f *fakeRegistries) use(m *Meter) {
	for name := range m.packages.registries {
		m.packages.registries[name] = f.srv.URL + "/" + name + "/"
	}
	m.packages.client.Transport = f.srv.Client().Transport
}

// requests returns what was asked for since the last call.
func (f *fakeRegistries) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	asked := f.asked
	f.asked = nil
	return asked
}

func locksFor(locks map[int64][]LockFile) func(*Config) {
	return func(c *Config) {
		c.Locks = func(agent int64) ([]LockFile, error) { return locks[agent], nil }
	}
}

// pack is an answer to a package manager.
type pack struct {
	code   int
	status string // the whole status line's end
	kind   string
	body   string
}

func (b *bed) pack(agent int64, method, path string) pack {
	b.t.Helper()
	req, err := http.NewRequest(method, "http://meter"+path, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Cookie", "secret=1")
	req.Header.Set("User-Agent", "secret")
	resp, err := b.socketClient(agent).Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, path, err)
	}
	return pack{resp.StatusCode, resp.Status, resp.Header.Get("Content-Type"), string(body)}
}

func TestPackages(t *testing.T) {
	f, locks := newFakeRegistries(t)
	b := newBed(t, locksFor(map[int64][]LockFile{1: locks, 2: locks}), f.use)
	b.open(1, 0)
	b.open(2, 0)
	b.m.Pause() // a pause is about money
	index := `{"meta":{"api-version":"1.3"},"name":"some-tool","files":[` +
		`{"filename":"some_tool-1.0-py3-none-any.whl","url":"/packages/pypi/files/some-tool/sha256:` + hexHash(wheel) + `/some_tool-1.0-py3-none-any.whl","hashes":{"sha256":"` + hexHash(wheel) + `"},"requires-python":"\u003e=3.8","yanked":false},` +
		`{"filename":"some_tool-1.0.tar.gz","url":"/packages/pypi/files/some-tool/sha256:` + hexHash(source) + `/some_tool-1.0.tar.gz","hashes":{"sha256":"` + hexHash(source) + `"},"yanked":"old"}]}` + "\n"
	for _, c := range []struct{ path, body, asks string }{
		{"/packages/go/example.com/!upper/one/@v/v1.2.3.info", `{"Version":"v1.2.3"}`, ""},
		{"/packages/go/example.com/!upper/one/@v/v1.2.3.mod", gomod, "GET /go/example.com/%21upper/one/@v/v1.2.3.mod"},
		{"/packages/go/example.com/!upper/one/@v/v1.2.3.zip", f.files["/go/example.com/!upper/one/@v/v1.2.3.zip"], "GET /go/example.com/%21upper/one/@v/v1.2.3.zip"},
		{"/packages/npm/one/-/one-1.0.0.tgz?secret=1", tarOne, "GET /npm/one/-/one-1.0.0.tgz"},
		{"/packages/npm/@scope/two/-/two-2.0.0-rc.1.tgz", "the package two", "GET /npm/@scope/two/-/two-2.0.0-rc.1.tgz"},
		{"/packages/pypi/simple/some-tool/", index, "GET /pypi/some-tool/"},
		{"/packages/pypi/files/some-tool/sha256:" + hexHash(wheel) + "/some_tool-1.0-py3-none-any.whl", wheel, "GET /files/w"},
		{"/packages/pypi/files/some-tool/sha256:" + hexHash(source) + "/some_tool-1.0.tar.gz", source, "GET /files/s"},
	} {
		if got := b.pack(1, "GET", c.path); got.code != 200 || got.body != c.body {
			t.Errorf("%s: %+v, want %q", c.path, got, c.body)
		}
		if asked := strings.Join(f.requests(), ", "); strings.ReplaceAll(asked, "/!", "/%21") != c.asks {
			t.Errorf("%s asked for %q, want %q", c.path, asked, c.asks)
		}
		// The second time, and for every other launch, it is there already.
		for agent := range int64(2) {
			if got := b.pack(agent+1, "GET", c.path); got.code != 200 || got.body != c.body {
				t.Errorf("%s again: %+v", c.path, got)
			}
		}
		if got := b.pack(1, "HEAD", c.path); got.code != 200 || got.body != "" {
			t.Errorf("HEAD %s: %+v", c.path, got)
		}
		if asked := f.requests(); len(asked) > 0 {
			t.Errorf("%s again asked for %q", c.path, asked)
		}
	}
	for _, h := range f.header {
		if h.Get("Cookie") != "" || h.Get("User-Agent") == "secret" {
			t.Errorf("the registry got the agent's headers: %v", h)
		}
	}
	// A restarted meter has the files too, and nobody can change them.
	b.m.Shutdown()
	b.start()
	b.open(1, 0)
	if got := b.pack(1, "GET", "/packages/npm/one/-/one-1.0.0.tgz"); got.body != tarOne || len(f.requests()) > 0 {
		t.Errorf("after a restart: %+v", got)
	}
	entries, err := os.ReadDir(filepath.Join(b.cfg.Dir, "packages"))
	if err != nil || len(entries) != 7 {
		t.Errorf("%d files are kept, %v", len(entries), err)
	}
	for _, e := range entries {
		if info, _ := e.Info(); info.Mode().Perm() != 0o400 {
			t.Errorf("%s has mode %v", e.Name(), info.Mode())
		}
	}
}

// TestPackageNotInLockFiles asks for what could carry data out.
func TestPackageNotInLockFiles(t *testing.T) {
	f, locks := newFakeRegistries(t)
	b := newBed(t, locksFor(map[int64][]LockFile{1: locks}), f.use)
	b.open(1, 0)
	b.open(2, 0) // has no lock files
	const sum = "/sha256:"
	paths := []string{
		"/packages/go/secret.evil.example/x/@v/v1.0.0.info",
		"/packages/go/secret.evil.example/x/@v/list",
		"/packages/go/example.com/!upper/one/@v/list",
		"/packages/go/example.com/!upper/one/@latest",
		"/packages/go/example.com/!upper/one/@v/v1.2.4.zip",
		"/packages/go/example.com/Upper/one/@v/v1.2.3.zip",
		"/packages/go/sumdb/sum.golang.org/supported",
		"/packages/go/sumdb/sum.golang.org/lookup/secret.evil.example/x@v1.0.0",
		"/packages/npm/one",
		"/packages/npm/one/latest",
		"/packages/npm/@scope%2Fsecret",
		"/packages/npm/one/-/one-1.0.1.tgz",
		"/packages/npm/one/-/../../secret/-/secret-1.0.0.tgz",
		"/packages/npm/-/ping",
		"/packages/pypi/simple/",
		"/packages/pypi/simple/secret/",
		"/packages/pypi/files/some-tool" + sum + hexHash("another") + "/some_tool-2.0.tar.gz",
		"/packages/pypi/files/some-tool" + sum + hexHash(wheel) + "/secret.whl",
		"/packages/pypi/files/secret" + sum + hexHash(wheel) + "/some_tool-1.0-py3-none-any.whl",
		"/packages/",
		"/packages/files/w",
	}
	for i, path := range append(paths, "/packages/npm/one/-/one-1.0.0.tgz") {
		agent := int64(1)
		if i == len(paths) {
			agent = 2
		}
		got := b.pack(agent, "GET", path)
		told := got.body
		if strings.HasPrefix(path, "/packages/npm/") {
			var said struct{ Error string }
			if err := json.Unmarshal([]byte(told), &said); err != nil || got.kind != "application/json" {
				t.Errorf("%s: %+v, %v", path, got, err)
			}
			told = said.Error
		} else if got.kind != "text/plain; charset=utf-8" {
			t.Errorf("%s: %+v", path, got)
		}
		if got.code != 410 || !strings.Contains(got.status, "report the task as blocked, and name the package") ||
			!strings.Contains(told, "is not in the lock files") || !strings.Contains(told, "report the task as blocked") {
			t.Errorf("%s: %+v", path, got)
		}
	}
	for _, method := range []string{"PUT", "POST", "DELETE"} {
		if got := b.pack(1, method, "/packages/npm/one/-/one-1.0.0.tgz"); got.code != 405 {
			t.Errorf("%s: %+v", method, got)
		}
	}
	// The Python file with another name needed the page to be told apart.
	if asked := f.requests(); !slices.Equal(asked, []string{"GET /pypi/some-tool/"}) {
		t.Errorf("the registries were asked for %q", asked)
	}
}

// TestRegistryTunnel makes sure that the meter is the only way to a registry.
func TestRegistryTunnel(t *testing.T) {
	n := newNetwork(t)
	hosts := []string{"proxy.golang.org", "sum.golang.org", "index.golang.org", "registry.npmjs.org", "registry.yarnpkg.com", "pypi.org", "test.pypi.org", "upload.pypi.org", "files.pythonhosted.org"}
	for _, h := range hosts {
		n.names[h] = []string{publicIP}
	}
	b := newBed(t, hostsFor(map[int64][]string{1: hosts}), n.use) // as if from egress.txt
	b.open(1, 0)
	for _, h := range hosts {
		_, r, resp := b.tunnel(1, h+":443", tlsHello(h, nil))
		body, _ := io.ReadAll(io.LimitReader(r, resp.ContentLength))
		if resp.StatusCode != 403 || !strings.Contains(string(body), "gets the packages in the lock files from the meter") {
			t.Errorf("%s: %d %s", h, resp.StatusCode, body)
		}
	}
	if len(n.dialed) > 0 {
		t.Errorf("the meter dialed %q", n.dialed)
	}
}

// TestBadPackage has registries that send something else than the lock files
// name, or not all of it.
func TestBadPackage(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, tarOne) }))
	defer plain.Close()
	const one, module, python = "/packages/npm/one/-/one-1.0.0.tgz", "/packages/go/example.com/!upper/one/@v/v1.2.3", "/packages/pypi/files/some-tool/sha256:"
	for name, c := range map[string]struct {
		path   string
		change func(*fakeRegistries)
		says   string
	}{
		"npm":         {one, func(f *fakeRegistries) { f.files["/npm/one/-/one-1.0.0.tgz"] += "!" }, "does not have the hash"},
		"go.mod":      {module + ".mod", func(f *fakeRegistries) { f.files["/go/example.com/!upper/one/@v/v1.2.3.mod"] += "!" }, "does not have the hash"},
		"module":      {module + ".zip", func(f *fakeRegistries) { f.files["/go/example.com/!upper/one/@v/v1.2.3.zip"] = "no zip" }, "does not have the hash"},
		"wheel":       {python + hexHash(wheel) + "/some_tool-1.0-py3-none-any.whl", func(f *fakeRegistries) { f.files["/files/w"] = "another" }, "does not have the hash"},
		"gone":        {one, func(f *fakeRegistries) { delete(f.files, "/npm/one/-/one-1.0.0.tgz") }, "cannot fetch"},
		"broken page": {"/packages/pypi/simple/some-tool/", func(f *fakeRegistries) { f.files["/pypi/some-tool/"] = "<html>" }, "cannot fetch"},
		"too large":   {one, func(f *fakeRegistries) { f.files["/npm/one/-/one-1.0.0.tgz"] = strings.Repeat("x", 5000) }, "cannot fetch"},
		"page without TLS": {python + hexHash(wheel) + "/some_tool-1.0-py3-none-any.whl", func(f *fakeRegistries) {
			f.files["/pypi/some-tool/"] = strings.ReplaceAll(f.files["/pypi/some-tool/"], "https://", "http://")
		}, "cannot fetch"},
		"another page": {"/packages/pypi/simple/some-tool/", func(f *fakeRegistries) { f.files["/pypi/some-tool/"] = `{"files":[]}` }, "cannot fetch"},
		"half of it": {one, func(f *fakeRegistries) {
			f.before = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "15")
				io.WriteString(w, tarOne[:7])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
		}, "cannot fetch"},
		"sent away from TLS": {one, func(f *fakeRegistries) {
			f.before = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, plain.URL, http.StatusFound) }
		}, "cannot fetch"},
	} {
		t.Run(name, func(t *testing.T) {
			f, locks := newFakeRegistries(t)
			b := newBed(t, locksFor(map[int64][]LockFile{1: locks}), func(m *Meter) { f.use(m); m.packages.largest = 4000 })
			b.open(1, 0)
			good := f.files
			f.files = map[string]string{}
			for k, v := range good {
				f.files[k] = v
			}
			c.change(f)
			for range 2 { // the first answer must not be kept
				if got := b.pack(1, "GET", c.path); got.code != 502 || !strings.Contains(got.body, c.says) {
					t.Fatalf("%+v", got)
				}
			}
			f.mu.Lock()
			f.files, f.before = good, nil
			f.mu.Unlock()
			if got := b.pack(1, "GET", c.path); got.code != 200 {
				t.Errorf("from a registry that is right again: %+v", got)
			}
			left, _ := filepath.Glob(filepath.Join(b.cfg.Dir, "packages", "new-*"))
			if len(left) > 0 {
				t.Errorf("left behind: %q", left)
			}
		})
	}
}

// TestPackageForMany lets many agents ask for one file at the same time, and
// the first one leave.
func TestPackageForMany(t *testing.T) {
	f, locks := newFakeRegistries(t)
	go1 := make(chan struct{})
	f.before = func(http.ResponseWriter, *http.Request) { <-go1 }
	b := newBed(t, locksFor(map[int64][]LockFile{1: locks, 2: locks}), f.use)
	b.open(1, 0)
	b.open(2, 0)
	ctx, leave := context.WithCancel(context.Background())
	left := make(chan struct{})
	go func() {
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://meter/packages/npm/one/-/one-1.0.0.tgz", nil)
		if resp, err := b.socketClient(1).Do(req); err == nil {
			resp.Body.Close()
			t.Error("there was an answer before there was a file")
		}
		close(left)
	}()
	eventually(t, "the first request", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asked) == 1 })
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			if got := b.pack(2, "GET", "/packages/npm/one/-/one-1.0.0.tgz"); got.body != tarOne {
				t.Errorf("%+v", got)
			}
		})
	}
	leave()
	<-left
	time.Sleep(20 * time.Millisecond)
	close(go1)
	all.Wait()
	if asked := f.requests(); len(asked) != 1 {
		t.Errorf("the registry was asked for %q", asked)
	}
}

func TestPackagesNeedTheSocket(t *testing.T) {
	f, locks := newFakeRegistries(t)
	b := newBed(t, func(c *Config) {
		locksFor(map[int64][]LockFile{1: locks, 2: locks})(c)
		c.Listen = "127.0.0.1:0"
	}, f.use)
	key := b.open(1, 0)
	req, _ := http.NewRequest("GET", "http://"+b.m.Addr().String()+"/packages/npm/one/-/one-1.0.0.tgz", nil)
	req.SetBasicAuth("agent", key)
	b.want(do(http.DefaultClient, req), 404, "")
	// A connection that the launch had before it ended.
	b.open(2, 0)
	a := b.m.account(2)
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
	if got := b.pack(2, "GET", "/packages/npm/one/-/one-1.0.0.tgz"); got.code != 403 {
		t.Errorf("after the end of the launch: %+v", got)
	}
	if asked := f.requests(); len(asked) > 0 {
		t.Errorf("the registry was asked for %q", asked)
	}
}

func TestPackageMetrics(t *testing.T) {
	metrics, _, up := meterMetrics()
	f, locks := newFakeRegistries(t)
	b := newBed(t, func(c *Config) {
		locksFor(map[int64][]LockFile{1: locks})(c)
		c.Metrics = metrics
	}, f.use)
	b.open(1, 0)
	counted := func(registry, outcome string, want float64) {
		t.Helper()
		if got := testutil.ToFloat64(metrics.packages.WithLabelValues(registry, outcome)); got != want {
			t.Errorf("%s %s: %v, want %v", registry, outcome, got, want)
		}
	}
	for range 3 {
		b.pack(1, "GET", "/packages/npm/one/-/one-1.0.0.tgz")
	}
	counted("npm", packageFetched, 1)
	counted("npm", packageCached, 2)
	f.mu.Lock()
	f.files["/go/example.com/!upper/one/@v/v1.2.3.mod"] = "another"
	delete(f.files, "/pypi/some-tool/")
	f.mu.Unlock()
	b.pack(1, "GET", "/packages/go/example.com/!upper/one/@v/v1.2.3.mod")
	counted("go", packageMismatch, 1)
	b.pack(1, "GET", "/packages/pypi/simple/some-tool/")
	counted("pypi", packageFailed, 1)
	if got := up(); got != "" {
		t.Errorf("refused although it is in a lock file: %q", got)
	}
	b.pack(1, "GET", "/packages/npm/two")
	b.pack(1, "PUT", "/packages/npm/two")
	b.tunnel(1, "registry.npmjs.org:443", "")
	if got := up(); got != "refused package 3" {
		t.Errorf("counted as %q", got)
	}
	if got := testutil.CollectAndCount(metrics.packages); got != 3*len(packageOutcomes) {
		t.Errorf("there are %d series", got)
	}
}

func TestLocksThatCannotBeHad(t *testing.T) {
	b := newBed(t, func(c *Config) {
		c.Locks = func(int64) ([]LockFile, error) { return nil, errors.New("no such commit") }
	}, nil)
	if _, err := b.m.Open(1, 0); err == nil || !strings.Contains(err.Error(), "no such commit") {
		t.Errorf("opened, %v", err)
	}
}
