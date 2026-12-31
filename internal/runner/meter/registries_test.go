package meter

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// port leads to an agent's socket, as in a sandbox.
func (b *bed) port(agent int64) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer in.Close()
				out, err := net.Dial("unix", filepath.Join(b.m.SocketDir(agent), SocketName))
				if err != nil {
					return
				}
				defer out.Close()
				go func() { _, _ = io.Copy(out, in); _ = out.(*net.UnixConn).CloseWrite() }()
				_, _ = io.Copy(in, out)
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// TestRealRegistries installs packages with the real programs from the real
// registries, with no other way out than the meter. It needs the network. With
// METER_TEST_REPOSITORY=1 it also builds this repository and installs its web
// app, which fetches several hundred packages.
func TestRealRegistries(t *testing.T) {
	quick := &http.Client{Timeout: 10 * time.Second}
	for _, url := range []string{"https://proxy.golang.org/golang.org/x/sync/@v/v0.24.0.info", "https://registry.npmjs.org/-/ping", "https://pypi.org/simple/six/"} {
		resp, err := quick.Get(url)
		if err != nil {
			t.Skipf("no registry: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Skipf("%s answers %d", url, resp.StatusCode)
		}
	}
	const six = `six==1.17.0 \
    --hash=sha256:4721f391ed90541fddacab5acf947aa0d3dc7d27b2e1e8eda2be8970586c3274 \
    --hash=sha256:ff70335d468e7eb6ec65b95b99d3a2836546063f63acc5171de367e834932a81
`
	const npm = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true
  excludeLinksFromLockfile: false

importers:

  .:
    dependencies:
      ms:
        specifier: 2.1.3
        version: 2.1.3

packages:

  ms@2.1.3:
    resolution: {integrity: sha512-6FlzubTLZG3J2a/NVCAleEhjzq5oxgHyaCU9yYXvcLsvoVaHJq/s5xXI6/XXP6tz7R9xAOtHnSO/tXtF3WRTlA==}

snapshots:

  ms@2.1.3: {}
`
	metrics, _, _ := meterMetrics()
	b := newBed(t, func(c *Config) {
		c.Metrics = metrics
		c.Locks = func(int64) ([]LockFile, error) {
			return append(ownLocks(t), LockFile{"py/requirements.txt", six}, LockFile{"small/pnpm-lock.yaml", npm}), nil
		}
	}, nil)
	base, key := b.port(1), b.open(1, 0)
	write := func(files map[string]string) string {
		dir := t.TempDir()
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	home := t.TempDir()
	// run starts a program as in a sandbox, and returns what it wrote.
	run := func(t *testing.T, dir string, more []string, name string, args ...string) (string, error) {
		t.Helper()
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skip(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Dir = dir
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GOPATH=" + filepath.Join(home, "go"), "GOFLAGS=-modcacherw", "GOTOOLCHAIN=local"}, more...)
		for _, env := range []map[string]string{AgentEnv(base, key, 1000), PackageEnv(base)} {
			for k, v := range env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err = cmd.Run()
		return out.String(), err
	}
	good := func(t *testing.T, dir string, name string, args ...string) {
		t.Helper()
		if out, err := run(t, dir, nil, name, args...); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	bad := func(t *testing.T, dir, says, name string, args ...string) {
		t.Helper()
		out, err := run(t, dir, nil, name, args...)
		if err == nil || !strings.Contains(strings.Join(strings.Fields(out), " "), says) {
			t.Errorf("%s %s: %v\n%s", name, args, err, out)
		}
	}

	t.Run("go", func(t *testing.T) {
		dir := write(map[string]string{
			"go.mod":  "module small\n\ngo 1.26.0\n\nrequire golang.org/x/sync v0.24.0\n",
			"main.go": "package main\n\nimport _ \"golang.org/x/sync/errgroup\"\n\nfunc main() {}\n",
		})
		good(t, dir, "go", "mod", "tidy")
		good(t, dir, "go", "list", "-deps", "./...")
		bad(t, dir, "report the task as blocked", "go", "get", "rsc.io/quote@v1.5.2")
		bad(t, dir, "report the task as blocked", "go", "run", "rsc.io/quote@latest")
	})
	t.Run("pnpm", func(t *testing.T) {
		dir := write(map[string]string{"package.json": `{"name":"small","dependencies":{"ms":"2.1.3"}}`, "pnpm-lock.yaml": npm})
		good(t, dir, "pnpm", "install", "--frozen-lockfile")
		if _, err := os.Stat(filepath.Join(dir, "node_modules/ms/index.js")); err != nil {
			t.Error(err)
		}
		bad(t, dir, "report the task as blocked", "pnpm", "add", "left-pad@1.3.0")
	})
	t.Run("npm", func(t *testing.T) {
		bad(t, write(map[string]string{"package.json": `{"name":"small"}`}), "report the task as blocked", "npm", "install", "left-pad@1.3.0")
	})
	t.Run("pip", func(t *testing.T) {
		if exec.Command("python3", "-m", "pip", "--version").Run() != nil {
			t.Skip("no pip")
		}
		dir := write(map[string]string{"requirements.txt": six})
		good(t, dir, "python3", "-m", "pip", "download", "--no-cache-dir", "--require-hashes", "-r", "requirements.txt", "-d", "out")
		// pip keeps the meter's answer to itself.
		bad(t, dir, "left-pad", "python3", "-m", "pip", "download", "--no-cache-dir", "left-pad")
	})
	t.Run("uv", func(t *testing.T) {
		dir := write(map[string]string{"requirements.txt": six})
		good(t, dir, "uv", "pip", "install", "--target", "out", "--require-hashes", "-r", "requirements.txt")
		bad(t, dir, "report the task as blocked", "uv", "pip", "install", "--target", "out", "left-pad")
	})
	t.Run("this repository", func(t *testing.T) {
		if os.Getenv("METER_TEST_REPOSITORY") == "" {
			t.Skip("METER_TEST_REPOSITORY is not set")
		}
		good(t, "../../..", "go", "build", "-trimpath", "./...")
		web := map[string]string{}
		for _, name := range []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"} {
			text, err := os.ReadFile("../../../web/app/" + name)
			if err != nil {
				t.Fatal(err)
			}
			web[name] = string(text)
		}
		dir := write(web)
		if err := os.Mkdir(filepath.Join(dir, "public"), 0o755); err != nil {
			t.Fatal(err)
		}
		good(t, dir, "pnpm", "install", "--frozen-lockfile")
		if _, err := os.Stat(filepath.Join(dir, "node_modules/.bin/vite")); err != nil {
			t.Error(err)
		}
	})
	for _, registry := range []string{"go", "npm", "pypi"} {
		for _, outcome := range packageOutcomes {
			t.Logf("%s %s: %v", registry, outcome, testutil.ToFloat64(metrics.packages.WithLabelValues(registry, outcome)))
		}
	}
	if logs := b.logs.String(); strings.Contains(logs, "cannot be fetched") {
		t.Error(logs)
	}
}
