package cmd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// TestWithClientCallsInjectedClient runs a command the way the MCP lode tool
// will (WL-REQ-1862): a fresh tree, a client and project from the context,
// output to buffers. The configured server must see nothing, the injected
// project must scope the call, and the process's real stdout must stay empty.
func TestWithClientCallsInjectedClient(t *testing.T) {
	configured := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("configured server called: %s %s", r.Method, r.URL)
		http.Error(w, "wrong server", http.StatusTeapot)
	}))
	t.Cleanup(configured.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LODE_SERVER", configured.URL)
	t.Setenv("LODE_TOKEN", "wl_"+strings.Repeat("0", 40))

	var gotProject string
	injected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tasks" {
			t.Errorf("injected server: unexpected %s %s", r.Method, r.URL)
		}
		gotProject = r.URL.Query().Get("project")
		io.WriteString(w, `{"tasks":[]}`)
	}))
	t.Cleanup(injected.Close)

	// The pager must never be consulted: a terminal-less run pages nothing.
	old := pagerFn
	pagerFn = func(bool, io.Writer, io.Writer) (io.Writer, func()) {
		t.Error("pager consulted under WithClient")
		return nil, func() {}
	}
	t.Cleanup(func() { pagerFn = old })

	realOut := captureStdout(t)

	root := newRootCmd()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"task", "list", "--json"})
	client := cli.NewClient(cli.Config{ServerURL: injected.URL, Token: "wl_" + strings.Repeat("1", 40)})
	err := root.ExecuteContext(WithClient(context.Background(), client, "injected-proj", ""))

	if got := realOut(); got != "" {
		t.Errorf("wrote to the process's stdout: %q", got)
	}
	if err != nil {
		t.Fatalf("task list: %v (stderr %q)", err, errOut.String())
	}
	if gotProject != "injected-proj" {
		t.Errorf("project = %q, want the injected project", gotProject)
	}
	if !strings.Contains(out.String(), `"tasks"`) {
		t.Errorf("command output = %q, want the server's JSON", out.String())
	}
}

// captureStdout points os.Stdout at a pipe until the returned func is called,
// which restores it and returns what was written.
func captureStdout(t *testing.T) func() string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	restored := false
	restore := func() string {
		if restored {
			return ""
		}
		restored = true
		os.Stdout = orig
		w.Close()
		return <-done
	}
	t.Cleanup(func() { restore() })
	return restore
}
