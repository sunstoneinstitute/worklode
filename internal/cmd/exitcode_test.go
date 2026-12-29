package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExitCodeRejectsNonChildError(t *testing.T) {
	if _, ok := ExitCode(errors.New("not a child")); ok {
		t.Fatal("non-child error recognized")
	}
}

// serverAt answers every request with status.
func serverAt(t *testing.T, status int) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(`{"error":"nope"}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// closedPort is a URL nothing listens on.
func closedPort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return "http://" + addr
}

func runExit(t *testing.T, server string, args ...string) (int, string) {
	t.Setenv("LODE_SERVER", server)
	t.Setenv("LODE_TOKEN", "wl_test")
	t.Setenv("HOME", t.TempDir())
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	return code, errOut.String()
}

// TestExitCodes: each WL-REQ-1965 failure class exits with its code.
func TestExitCodes(t *testing.T) {
	show := []string{"task", "show", "WL-1"}
	cases := []struct {
		name   string
		server func(*testing.T) string
		args   []string
		want   int
	}{
		{"400 is other", func(t *testing.T) string { return serverAt(t, 400) }, show, 1},
		{"unknown command", func(t *testing.T) string { return closedPort(t) }, []string{"bogus"}, 2},
		{"unknown subcommand", func(t *testing.T) string { return closedPort(t) }, []string{"task", "bogus"}, 2},
		{"unknown flag", func(t *testing.T) string { return closedPort(t) }, []string{"task", "show", "--bogus", "WL-1"}, 2},
		{"missing argument", func(t *testing.T) string { return closedPort(t) }, []string{"task", "show"}, 2},
		{"401", func(t *testing.T) string { return serverAt(t, 401) }, show, 3},
		{"403", func(t *testing.T) string { return serverAt(t, 403) }, show, 4},
		{"404", func(t *testing.T) string { return serverAt(t, 404) }, show, 5},
		{"409", func(t *testing.T) string { return serverAt(t, 409) }, show, 6},
		{"closed port", closedPort, show, 7},
		{"502", func(t *testing.T) string { return serverAt(t, 502) }, show, 7},
		{"503", func(t *testing.T) string { return serverAt(t, 503) }, show, 7},
		{"504", func(t *testing.T) string { return serverAt(t, 504) }, show, 7},
		{"500", func(t *testing.T) string { return serverAt(t, 500) }, show, 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stderr := runExit(t, tc.server(t), tc.args...)
			if code != tc.want {
				t.Errorf("exit = %d, want %d; stderr:\n%s", code, tc.want, stderr)
			}
		})
	}
}

// TestJSONFailureShape: with --json, a failure's last stderr line is the
// WL-REQ-1965 error object.
func TestJSONFailureShape(t *testing.T) {
	type failure struct {
		Error struct {
			Class   string `json:"class"`
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	for _, tc := range []struct {
		name, server string
		args         []string
		class        string
		status       int
	}{
		{"not found", serverAt(t, 404), []string{"task", "show", "WL-1", "--json"}, "not_found", 404},
		{"unreachable", closedPort(t), []string{"task", "show", "WL-1", "--json"}, "unreachable", 0},
		{"usage", closedPort(t), []string{"bogus", "--json"}, "usage", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr := runExit(t, tc.server, tc.args...)
			lines := strings.Split(strings.TrimSpace(stderr), "\n")
			var got failure
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &got); err != nil {
				t.Fatalf("last stderr line is not JSON: %v\n%s", err, stderr)
			}
			if got.Error.Class != tc.class || got.Error.Status != tc.status || got.Error.Message == "" {
				t.Errorf("error = %+v, want class %q status %d and a message", got.Error, tc.class, tc.status)
			}
		})
	}
}

// TestNoJSONWithoutFlag: without --json, stderr carries only the message.
func TestNoJSONWithoutFlag(t *testing.T) {
	_, stderr := runExit(t, serverAt(t, 404), "task", "show", "WL-1")
	if strings.Contains(stderr, `"class"`) {
		t.Errorf("stderr has the JSON shape without --json:\n%s", stderr)
	}
}
