package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// runnableRemotely reports whether RunRemote may run c: remote, or local with
// a lode.remote-when condition.
func runnableRemotely(c *cobra.Command) bool {
	return isRemote(c) || (isLocal(c) && c.Annotations[annotationRemoteWhen] != "")
}

func walkLeaves(c *cobra.Command, fn func(*cobra.Command)) {
	if !c.HasSubCommands() {
		fn(c)
		return
	}
	for _, s := range c.Commands() {
		walkLeaves(s, fn)
	}
}

// TestRemoteChecksMatchAnnotations: every lode.remote-when annotation has its
// check in remoteChecks, and every check names a command in the tree.
func TestRemoteChecksMatchAnnotations(t *testing.T) {
	root := newRootCmd()
	walkLeaves(root, func(c *cobra.Command) {
		if c.Annotations[annotationRemoteWhen] != "" && remoteChecks[commandPath(c)] == nil {
			t.Errorf("%s: lode.remote-when %q has no entry in remoteChecks", commandPath(c), c.Annotations[annotationRemoteWhen])
		}
	})
	for path := range remoteChecks {
		c, _, err := root.Find(strings.Fields(path))
		if err != nil || commandPath(c) != path {
			t.Errorf("remoteChecks names %q, which is not a command", path)
		}
	}
}

// pathish matches a flag name, usage or Use line that suggests a path on disk.
var pathish = regexp.MustCompile(`(?i)(^|[^a-z])(files?|paths?|dir|directory|out|output|anchors|sidecar|worktree|checkout|disk)([^a-z]|$)`)

// notPath is every flag or positional that pathish matches on a command
// RunRemote may run, and that names no path on the caller's machine.
var notPath = map[string]string{
	"task claim --worktree":                   "the lease's session key, checked in remoteChecks (WL-REQ-265)",
	"doc lint [file]":                         "checked in remoteChecks: only - runs remotely",
	"review comment --anchor-text":            "the line's text",
	"review comment --anchor":                 "repo:path:side:line names a line of the change, read from no disk",
	"doc rename --no-files":                   "a bool that skips the checkout",
	"rule rename --no-files":                  "a bool that skips the checkout",
	"task rename --no-files":                  "a bool that skips the checkout",
	"milestone rename --no-files":             "a bool that skips the checkout",
	"deliverable rename --no-files":           "a bool that skips the checkout",
	"task add --no-upload":                    "a bool",
	"task edit --no-upload":                   "a bool",
	"doc show --editable":                     "a bool",
	"skill recommend --text":                  "free text",
	"review add --base-ref":                   "a sha",
	"rule add --heading <text> --file <body>": "--file is marked with pathFlag",
	"show --pager":                            "a bool",
	"task show --pager":                       "a bool",
	"task add --follow-up-to":                 "a task id",
	"task add --parent":                       "a task id",
	"task follow-up --of":                     "a task id",
	"task parent --under":                     "a task id",
	"doc edit --update-section-anchors":       "a bool",
	"doc add --update-section-anchors":        "a bool",
}

// TestPathFlagsAreClassified fails on a flag or positional that looks like a
// path, on a command RunRemote may run, that is neither marked with pathFlag
// nor listed in notPath. The MCP lode tool answers invalid only for marked
// flags, so an unmarked path flag would read the server's disk.
func TestPathFlagsAreClassified(t *testing.T) {
	walkLeaves(newRootCmd(), func(c *cobra.Command) {
		if !runnableRemotely(c) {
			return
		}
		path := commandPath(c)
		if use := strings.TrimPrefix(c.Use, c.Name()); pathish.MatchString(use) {
			if _, ok := notPath[path+" "+strings.TrimSpace(use)]; !ok {
				t.Errorf("%s: Use %q takes what looks like a path; classify it in notPath or remoteChecks", path, c.Use)
			}
		}
		c.Flags().VisitAll(func(f *pflag.Flag) {
			if !pathish.MatchString(f.Name) && !pathish.MatchString(f.Usage) {
				return
			}
			if len(f.Annotations[annotationPath]) > 0 {
				return
			}
			if _, ok := notPath[path+" --"+f.Name]; !ok {
				t.Errorf("%s --%s (%q) looks like a path: mark it with pathFlag or list it in notPath", path, f.Name, f.Usage)
			}
		})
	})
}

// remoteServer answers every API call with body, recording each request line.
func remoteServer(t *testing.T, body func(r *http.Request) string) (*cli.Client, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.String()+" "+string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body(r))
	}))
	t.Cleanup(srv.Close)
	return cli.NewClient(cli.Config{ServerURL: srv.URL, Token: "wl_" + strings.Repeat("1", 40)}), &seen
}

type remoteRun struct {
	code           int
	class          string
	err            error
	stdout, stderr string
}

func runRemote(t *testing.T, c *cli.Client, project, key, stdin string, args ...string) remoteRun {
	t.Helper()
	var out, errOut bytes.Buffer
	code, class, err := RunRemote(t.Context(), c, project, key, args, strings.NewReader(stdin), &out, &errOut)
	return remoteRun{code, class, err, out.String(), errOut.String()}
}

func remoteKind(err error) cli.RemoteErrorKind {
	var re *cli.RemoteError
	if errors.As(err, &re) {
		return re.Kind
	}
	return 0
}

func TestRunRemoteRefusesAndRejects(t *testing.T) {
	c, seen := remoteServer(t, func(*http.Request) string { return `{}` })
	tests := []struct {
		args []string
		want cli.RemoteErrorKind
	}{
		{[]string{"install"}, cli.RemoteRefused},
		{[]string{"work", "next"}, cli.RemoteRefused},
		{[]string{"next"}, cli.RemoteRefused},
		{[]string{"task", "claim", "WL-1"}, cli.RemoteRefused},
		{[]string{"task", "claim", "WL-1", "--worktree", "/home/me/repo"}, cli.RemoteInvalid},
		{[]string{"task", "claim", "WL-1", "--worktree", "host:/home/me/repo"}, cli.RemoteInvalid},
		{[]string{"task", "claim", "WL-1", "--worktree", "mcp:../x"}, cli.RemoteInvalid},
		{[]string{"doc", "lint", "spec.md"}, cli.RemoteInvalid},
		{[]string{"doc", "rename", "WL-SPEC-1", "WL-SPEC-2"}, cli.RemoteRefused},
		{[]string{"doc", "rename", "WL-SPEC-1", "WL-SPEC-2", "--no-files", "--rewrite-prs"}, cli.RemoteRefused},
		{[]string{"review", "add", "WL-1"}, cli.RemoteRefused},
		{[]string{"review", "comment", "1", "--anchor", "r:a.go:additions:1", "--intent", "note", "--body", "b"}, cli.RemoteRefused},
		{[]string{"event", "tail", "--follow"}, cli.RemoteRefused},
		{[]string{"run", "start", "--budget", "40", "--for", "8h", "--yes"}, cli.RemoteRefused},
		{[]string{"doc", "add", "--kind", "spec", "--slug", "s", "--file", "spec.md"}, cli.RemoteInvalid},
		{[]string{"task", "add", "--title", "t", "--body-file", "/etc/passwd"}, cli.RemoteInvalid},
		{[]string{"rule", "supersede", "--map", "map.txt"}, cli.RemoteInvalid},
		{[]string{"doc", "show", "WL-SPEC-1", "--anchors", "a.json"}, cli.RemoteInvalid},
		{[]string{"doc", "show", "WL-SPEC-1", "--out", "body.md"}, cli.RemoteInvalid},
		{[]string{"graph", "triples", "--output", "g.nt"}, cli.RemoteInvalid},
		{[]string{"__complete", "task", ""}, cli.RemoteRefused},
	}
	for _, tc := range tests {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			r := runRemote(t, c, "", "", "", tc.args...)
			if got := remoteKind(r.err); got != tc.want || r.code != 2 || r.class != "usage" {
				t.Fatalf("kind = %d code = %d class = %q err = %v, want kind %d, 2 (usage)", got, r.code, r.class, r.err, tc.want)
			}
			if r.stdout != "" || strings.TrimSpace(r.stderr) != r.err.Error() {
				t.Errorf("a gated command wrote: stdout %q stderr %q, want only the error on stderr", r.stdout, r.stderr)
			}
			if tc.want == cli.RemoteRefused && !strings.Contains(r.err.Error(), "needs the lode binary on the caller's machine") {
				t.Errorf("refusal = %q, want it to say the command needs the lode binary", r.err)
			}
		})
	}
	if len(*seen) != 0 {
		t.Errorf("gated commands called the server: %q", *seen)
	}
}

func TestRunRemoteRunsRemoteForms(t *testing.T) {
	c, seen := remoteServer(t, func(r *http.Request) string {
		switch {
		case strings.HasSuffix(r.URL.Path, "/claim"):
			return `{"lease":{"expires_at":"2026-12-25T12:00:00Z"},"branch":"WL-1-x"}`
		case r.URL.Path == "/api/v1/projects/worklode":
			return `{"id":"worklode","key":"WL"}`
		}
		return `{}`
	})
	r := runRemote(t, c, "worklode", "WL", "", "task", "claim", "1", "--worktree", "mcp:session-1")
	if r.err != nil || !strings.Contains(r.stdout, "claimed WL-1") {
		t.Fatalf("task claim --worktree mcp:… = %d %v\nstdout %q\nstderr %q", r.code, r.err, r.stdout, r.stderr)
	}
	if !strings.Contains(strings.Join(*seen, "\n"), `"worktree":"mcp:session-1"`) {
		t.Errorf("claim did not send the session key: %q", *seen)
	}

	r = runRemote(t, c, "worklode", "WL", "the body\n", "task", "add", "--title", "t", "--body-file", "-")
	if r.err != nil {
		t.Fatalf("task add --body-file - = %v (stderr %q)", r.err, r.stderr)
	}
	if !strings.Contains(strings.Join(*seen, "\n"), "the body") {
		t.Errorf("stdin did not reach the write: %q", *seen)
	}
}

func TestRunRemoteHelpAndNoArgs(t *testing.T) {
	c, _ := remoteServer(t, func(*http.Request) string { return `{}` })
	for _, args := range [][]string{{"task", "gap", "--help"}, {"help", "task", "gap"}, {"install", "--help"}} {
		r := runRemote(t, c, "", "", "", args...)
		if r.err != nil || r.code != 0 || !strings.Contains(r.stdout, "Usage:") {
			t.Errorf("%v = %d %v, stdout %q", args, r.code, r.err, r.stdout)
		}
	}
	// nil args must not fall back to the process's own os.Args.
	var out bytes.Buffer
	if code, _, err := RunRemote(t.Context(), c, "", "", nil, strings.NewReader(""), &out, io.Discard); code != 0 || err != nil || !strings.Contains(out.String(), "Available Commands") {
		t.Errorf("nil args = %d %v %q, want the root help", code, err, out.String())
	}
}

func TestRunRemoteNonZeroExit(t *testing.T) {
	c, _ := remoteServer(t, func(*http.Request) string { return `{}` })
	r := runRemote(t, c, "", "", "", "task", "show")
	if r.code != 2 || r.class != "usage" || r.err == nil || !strings.Contains(r.stderr, r.err.Error()) {
		t.Fatalf("task show without an id = %d %v, stderr %q", r.code, r.err, r.stderr)
	}
}

// TestRunRemoteFailureClasses: each WL-REQ-1965 class comes back from
// RunRemote with its exit code, and --json adds the error line to stderr, as
// the lode binary does.
func TestRunRemoteFailureClasses(t *testing.T) {
	show := []string{"task", "show", "WL-1", "--json"}
	for _, tc := range []struct {
		name   string
		server string
		args   []string
		code   int
		class  string
	}{
		{"400", serverAt(t, 400), show, 1, "other"},
		{"unknown command", closedPort(t), []string{"bogus", "--json"}, 2, "usage"},
		{"local command", closedPort(t), []string{"work", "next", "--json"}, 2, "usage"},
		{"401", serverAt(t, 401), show, 3, "unauthenticated"},
		{"403", serverAt(t, 403), show, 4, "forbidden"},
		{"404", serverAt(t, 404), show, 5, "not_found"},
		{"409", serverAt(t, 409), show, 6, "conflict"},
		{"closed port", closedPort(t), show, 7, "unreachable"},
		{"503", serverAt(t, 503), show, 7, "unreachable"},
		{"500", serverAt(t, 500), show, 8, "server_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cli.NewClient(cli.Config{ServerURL: tc.server, Token: "wl_" + strings.Repeat("1", 40)})
			r := runRemote(t, c, "", "", "", tc.args...)
			if r.code != tc.code || r.class != tc.class {
				t.Fatalf("= %d (%s), want %d (%s); stderr:\n%s", r.code, r.class, tc.code, tc.class, r.stderr)
			}
			lines := strings.Split(strings.TrimSpace(r.stderr), "\n")
			var got struct {
				Error struct{ Class string } `json:"error"`
			}
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &got); err != nil || got.Error.Class != tc.class {
				t.Errorf("last stderr line = %q (%v), want the JSON error with class %q", lines[len(lines)-1], err, tc.class)
			}
		})
	}
}

func TestRunRemoteProjectRules(t *testing.T) {
	c, seen := remoteServer(t, func(r *http.Request) string {
		if strings.HasPrefix(r.URL.Path, "/api/v1/repos/") || r.URL.Path == "/api/v1/resolve-remote" {
			return `{"id":"rollout","key":"RO"}`
		}
		return `{"tasks":[]}`
	})
	for _, args := range [][]string{
		{"task", "list", "--project", "rollout"},
		{"task", "list", "--project", "RO"},
	} {
		r := runRemote(t, c, "worklode", "WL", "", args...)
		var re *cli.RemoteError
		if !errors.As(r.err, &re) || re.Kind != cli.RemoteOtherProject || re.Project != args[3] {
			t.Errorf("%v = %v, want cli.RemoteOtherProject naming %s", args, r.err, args[3])
		}
	}
	// No confirmed project: naming one is not a silent choice either.
	if r := runRemote(t, c, "", "", "", "task", "list", "--project", "worklode"); remoteKind(r.err) != cli.RemoteOtherProject {
		t.Errorf("--project with no confirmed project = %v", r.err)
	}
	// The confirmed project, by id or key, and --project= (every project) run.
	for _, args := range [][]string{
		{"task", "list", "--project", "worklode"},
		{"task", "list", "--project", "wl"},
		{"task", "list", "--project="},
	} {
		if r := runRemote(t, c, "worklode", "WL", "", args...); r.err != nil {
			t.Errorf("%v = %v (stderr %q)", args, r.err, r.stderr)
		}
	}
	// The confirmed project scopes a command with no --project.
	*seen = nil
	if r := runRemote(t, c, "worklode", "WL", "", "task", "list"); r.err != nil || !strings.Contains(strings.Join(*seen, "\n"), "project=worklode") {
		t.Errorf("task list = %v, requests %q", r.err, *seen)
	}
	// A bare number with no project is errNoProject; with one, it expands
	// through the injected key without the on-disk cache.
	if r := runRemote(t, c, "", "", "", "task", "show", "12"); !errors.Is(r.err, errNoProject) {
		t.Errorf("bare number without a project = %v, want errNoProject", r.err)
	}
	*seen = nil
	runRemote(t, c, "worklode", "WL", "", "task", "show", "12")
	if !strings.Contains(strings.Join(*seen, "\n"), "/tasks/WL-12") {
		t.Errorf("bare number with a project fetched %q, want WL-12", *seen)
	}
}

// TestRunRemoteConcurrent runs many calls at once, each in its own project
// with its own stdin, and checks each saw only its own (run under -race).
func TestRunRemoteConcurrent(t *testing.T) {
	c, _ := remoteServer(t, func(r *http.Request) string {
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			return string(b)
		}
		return `{"tasks":[]}`
	})
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			project := fmt.Sprintf("p%d", i)
			body := fmt.Sprintf("body-%d", i)
			r := runRemote(t, c, project, "", body, "task", "add", "--title", "t", "--body-file", "-", "--json")
			if r.err != nil {
				t.Errorf("call %d: %v (stderr %q)", i, r.err, r.stderr)
				return
			}
			if !strings.Contains(r.stdout, `"project":"`+project+`"`) || !strings.Contains(r.stdout, body) {
				t.Errorf("call %d saw another call's state: %s", i, r.stdout)
			}
		}()
	}
	wg.Wait()
}
