package cmd

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestShortcuts holds WL-REQ-305 L9: the top-level aliases are exactly the ones
// the `shortcuts` table names, each one resolving to a real nested command,
// and the table is the only place a top-level alias is declared.
func TestShortcuts(t *testing.T) {
	root := newRootCmd()

	if len(shortcuts) > 3 {
		t.Errorf("WL-REQ-305 L9 closes the shortcut list at three; the table has %d. "+
			"Adding a fourth requires amending L9.", len(shortcuts))
	}

	for _, s := range shortcuts {
		path := strings.Join(s.target, " ")
		if len(s.target) < 2 {
			t.Errorf("shortcut %q: a shortcut aliases a nested command", path)
			continue
		}
		if s.reason == "" {
			t.Errorf("shortcut %q: needs the L9 reason it earns a shortcut", path)
		}

		// The target is a real, runnable command.
		target, rest := resolve(root, s.target)
		if len(rest) > 0 || target == root {
			t.Errorf("shortcut %q: `lode %s` is not a command", path, path)
			continue
		}
		if !target.Runnable() {
			t.Errorf("shortcut %q: `lode %s` is not runnable", path, path)
		}

		// And it is registered at the root, under the shortcuts heading.
		name := s.target[len(s.target)-1]
		top := findSub(root, name)
		if top == nil {
			t.Errorf("shortcut %q: `lode %s` is not registered at the root", path, name)
			continue
		}
		if top.GroupID != shortcutGroupID {
			t.Errorf("shortcut %q: `lode %s` is not in the shortcuts help group", path, name)
		}
		if s.argTarget != nil {
			at, rest := resolve(root, s.argTarget)
			if at == root || len(rest) > 1 || (len(rest) == 1 && at.Flags().Lookup(strings.TrimPrefix(rest[0], "--")) == nil) {
				t.Errorf("shortcut %q: argTarget `lode %s` is not a command", path, strings.Join(s.argTarget, " "))
			}
		}
		if top.Short != target.Short {
			t.Errorf("shortcut %q: `lode %s` and `lode %s` describe themselves differently",
				path, name, path)
		}
	}

	// No top-level alias outside the table. Cobra's Aliases is how `lode
	// ready` got in unnoticed; the table is meant to be the visible closed
	// set instead.
	for _, c := range root.Commands() {
		if isCobraGenerated(c.Name()) {
			continue
		}
		if len(c.Aliases) > 0 {
			t.Errorf("`lode %s` declares Aliases %v: top-level aliases belong in the "+
				"shortcuts table in root.go (061 §1 L9)", c.Name(), c.Aliases)
		}
	}
}

// TestHelpGroups checks `lode --help` puts the shortcuts under their own
// heading and leaves everything else under the ordinary one, rather than
// cobra's "Additional Commands:" fallback.
func TestHelpGroups(t *testing.T) {
	var out strings.Builder
	root := newRootCmd()
	root.SetOut(&out)
	if err := root.Help(); err != nil {
		t.Fatalf("lode --help: %v", err)
	}
	help := out.String()

	for _, want := range []string{"Available Commands:", "Shortcuts:\n  board", "\n  next", "\n  status"} {
		if !strings.Contains(help, want) {
			t.Errorf("lode --help is missing %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "Additional Commands:") {
		t.Errorf("lode --help has ungrouped top-level commands:\n%s", help)
	}
	// Each shortcut is listed once, under its own heading.
	for _, name := range []string{"board", "next", "status"} {
		if n := strings.Count(help, "\n  "+name+" "); n != 1 {
			t.Errorf("%q appears %d times in lode --help, want 1:\n%s", name, n, help)
		}
	}
}

// searchQueryStub serves GET /api/v1/search with no hits and records each request's
// query string.
func searchQueryStub(t *testing.T) *sync.Map {
	t.Helper()
	var seen sync.Map
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/search" {
			http.NotFound(w, r)
			return
		}
		seen.Store(r.URL.Query().Get("q"), r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"hits":[]}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "wl_"+strings.Repeat("0", 40))
	return &seen
}

// TestRootCmdIsFreshPerCall checks that flags parsed by one run of the tree do
// not carry into the next (WL-REQ-1862): the second search passes no flags and
// must send none of the first one's.
func TestRootCmdIsFreshPerCall(t *testing.T) {
	seen := searchQueryStub(t)

	out, err := runLode(t, "search", "first", "--kind", "task", "--limit", "5", "--project", "p1", "--json")
	if err != nil {
		t.Fatalf("first search: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != `{"hits":[]}` {
		t.Fatalf("first search with --json printed %q, want the raw body", out)
	}
	out, err = runLode(t, "search", "second")
	if err != nil {
		t.Fatalf("second search: %v\n%s", err, out)
	}
	if strings.Contains(out, "hits") {
		t.Errorf("second search printed raw JSON %q: --json carried over", out)
	}
	q, _ := seen.Load("second")
	got := q.(url.Values)
	for _, k := range []string{"kind", "limit", "project"} {
		if got.Has(k) {
			t.Errorf("second search sent %s=%q: the first run's flag carried over", k, got.Get(k))
		}
	}
}

// TestRootCmdConcurrentRuns runs two trees at once with different flags; under
// -race it fails if they share any flag state.
func TestRootCmdConcurrentRuns(t *testing.T) {
	seen := searchQueryStub(t)

	var wg sync.WaitGroup
	for i, kind := range []string{"doc", "skill"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range 20 {
				q := fmt.Sprintf("%s-%d", kind, n)
				args := []string{"search", q, "--kind", kind, "--limit", strconv.Itoa(i + 1)}
				root := newRootCmd()
				root.SetOut(io.Discard)
				root.SetErr(io.Discard)
				root.SetArgs(args)
				if err := root.Execute(); err != nil {
					t.Errorf("%v: %v", args, err)
				}
			}
		}()
	}
	wg.Wait()

	for i, kind := range []string{"doc", "skill"} {
		for n := range 20 {
			q := fmt.Sprintf("%s-%d", kind, n)
			v, ok := seen.Load(q)
			if !ok {
				t.Fatalf("no request for %q", q)
			}
			got := v.(url.Values)
			if got.Get("kind") != kind || got.Get("limit") != strconv.Itoa(i+1) {
				t.Errorf("%q sent kind=%q limit=%q, want %s and %d", q, got.Get("kind"), got.Get("limit"), kind, i+1)
			}
		}
	}
}
