package cmd

import (
	"cmp"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
)

// wantLocal is the local list of WL-REQ-1863, by command path below `lode`.
// Every other leaf is remote.
var wantLocal = map[string]bool{
	"install": true, "uninstall": true, "login": true, "logout": true, "doctor": true,
	"channel serve": true,
	"secret exec":   true, "secret status": true, "secret purge": true,
	"doc import": true, "graph derive": true, "gate check": true, "skill install": true,
	"task attach": true,
	"work next":   true, "next": true, "work resume": true, "work status": true,
	"status": true, "work submit": true, "work block": true, "work listen": true,
	"secret pack": true, "review exec": true, "review import": true, "project resolve": true,
	"review check": true, "review serve": true,
	// Local except in a stated case (the lode.remote-when annotation):
	"doc rename": true, "rule rename": true, "task rename": true, // remote with --no-files
	"milestone rename": true, "deliverable rename": true, // and no --rewrite-main or --rewrite-prs
	"review submit": true, "review set": true, // remote for a document review
	"task claim": true, // remote only with --worktree
	"doc lint":   true, // remote only given "-"
}

func TestEveryLeafIsMarkedRemoteOrLocal(t *testing.T) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if !c.HasSubCommands() {
			path := strings.TrimPrefix(c.CommandPath(), "lode ")
			r, l := isRemote(c), isLocal(c)
			switch {
			case r == l:
				t.Errorf("%s: want exactly one of remote() or local() in its Annotations (WL-REQ-1863), got remote=%v local=%v", path, r, l)
			case l != wantLocal[path]:
				t.Errorf("%s: local=%v, but WL-REQ-1863 says local=%v", path, l, wantLocal[path])
			}
			return
		}
		for _, s := range c.Commands() {
			walk(s)
		}
	}
	walk(newRootCmd())
}

// TestFileFlagReadsStdinWhenDash: every file flag a remote command takes reads
// standard input when given "-", so the MCP lode tool can pass content in
// (WL-REQ-1863). The server answers every request with {} and records the
// request bodies: the sentinel must reach a write.
func TestFileFlagReadsStdinWhenDash(t *testing.T) {
	const sentinel = "STDIN-SENTINEL"
	tests := []struct {
		name  string
		args  []string
		stdin string // defaults to the sentinel alone
	}{
		{"doc add", []string{"doc", "add", "--project", "p", "--kind", "spec", "--slug", "s", "--file", "-"}, ""},
		{"doc edit", []string{"doc", "edit", "WL-SPEC-1", "--file", "-"}, ""},
		{"rule add", []string{"rule", "add", "--project", "p", "--heading", "H", "--file", "-"}, ""},
		{"rule edit", []string{"rule", "edit", "WL-RULE-1", "--heading", "H", "--file", "-"}, ""},
		{"rule supersede", []string{"rule", "supersede", "--project", "p", "--map", "-"}, "WL-RULE-1 -> " + sentinel + "\n"},
		{"task add", []string{"task", "add", "--project", "p", "--title", "t", "--body-file", "-"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, r.Method+" "+r.URL.Path+" "+string(b))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte("{}"))
			}))
			defer srv.Close()
			t.Setenv("LODE_SERVER", srv.URL)
			t.Setenv("LODE_TOKEN", "test-token")

			in := cmp.Or(tc.stdin, sentinel+"\n")
			out, err := runLodeIn(t, strings.NewReader(in), tc.args...)
			mu.Lock()
			defer mu.Unlock()
			for _, b := range bodies {
				if !strings.HasPrefix(b, "GET ") && strings.Contains(b, sentinel) {
					return
				}
			}
			t.Fatalf("no write carried the stdin text (err=%v)\noutput: %s\nrequests: %q", err, out, bodies)
		})
	}
}

func TestDocLintReadsStdinWhenDash(t *testing.T) {
	out, err := runLodeIn(t, strings.NewReader("# Title\n\nText.\n"), "doc", "lint", "-")
	if err != nil {
		t.Fatalf("doc lint -: %v\n%s", err, out)
	}
	if !strings.Contains(out, "no problems") {
		t.Fatalf("output = %q, want a clean lint of the piped text", out)
	}
}
