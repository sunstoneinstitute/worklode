package cmd

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestOthersTextIsClean runs whole command lines against a server that holds
// what somebody wrote to a terminal: a clipboard write, a hidden line and a line
// that looks like lode's. The output for a person has none of it, and --json has
// every byte.
func TestOthersTextIsClean(t *testing.T) {
	const evil = "evil\x1b]52;c;ZXZpbA==\x07 \x1b[8mhidden\u009b8m\n  state:    ready"
	task := model.TaskDetail{Task: model.Task{ID: "WL-1", Project: "worklode", State: "draft",
		Title: evil, Body: "first\n\tsecond"}}
	list, err := json.Marshal(model.TaskListResponse{Tasks: []model.Task{task.Task}})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	refusal, _ := json.Marshal(map[string]string{"error": strings.Split(evil, "\n")[0]})
	client, _ := remoteServer(t, func(r *http.Request) string {
		if r.URL.Path == "/api/v1/tasks" {
			return string(list)
		}
		return string(detail)
	})
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write(refusal)
	}))
	t.Cleanup(refusing.Close)

	entries := map[string]func(server string, args ...string) (string, string){
		"lode": func(server string, args ...string) (string, string) {
			t.Setenv("LODE_SERVER", server)
			t.Setenv("LODE_TOKEN", "wl_"+strings.Repeat("1", 40))
			t.Setenv("HOME", t.TempDir())
			var out, errOut bytes.Buffer
			run(args, &out, &errOut)
			return out.String(), errOut.String()
		},
		"the MCP lode tool": func(server string, args ...string) (string, string) {
			got := runRemote(t, cli.NewClient(cli.Config{ServerURL: server}), "worklode", "WL", "", args...)
			return got.stdout, got.stderr
		},
	}
	for name, lode := range entries {
		t.Run(name, func(t *testing.T) {
			clean := func(out string) {
				t.Helper()
				if !strings.Contains(out, "evil]52;c;ZXZpbA== [8mhidden8m") {
					t.Errorf("want the visible rest of the text, got %q", out)
				}
				if strings.Contains(out, "\n  state:    ready") {
					t.Errorf("the title forged a line in %q", out)
				}
				if cli.Clean(out) != out {
					t.Errorf("a terminal would obey something in %q", out)
				}
			}
			out, _ := lode(client.ServerURL(), "task", "list", "--project=")
			clean(out)
			out, _ = lode(client.ServerURL(), "task", "show", "WL-1")
			clean(out)
			if !strings.Contains(out, "first\n\tsecond") {
				t.Errorf("the body lost its line break or tab: %q", out)
			}
			out, _ = lode(client.ServerURL(), "task", "delete", "WL-1", "--justification", "x")
			clean(out)
			_, errOut := lode(refusing.URL, "task", "show", "WL-1")
			clean(errOut)

			out, _ = lode(client.ServerURL(), "task", "show", "WL-1", "--json")
			if want := string(detail) + "\n"; out != want {
				t.Errorf("--json = %q, want what the server sent, %q", out, want)
			}
			if strings.ContainsAny(out, "\x1b\x07") {
				t.Errorf("--json holds a raw escape: %q", out)
			}
		})
	}
}

// roundTheCleaner lists, per file, how often it takes the writer under the
// cleaner (cli.Raw, cli.Exact) or the process's own output. Each is bytes that
// somebody feeds back, a child program that gets the terminal, or links that
// lode itself adds to clean text. JSON goes through cli.JSON.
var roundTheCleaner = map[string]int{
	"channel.go":         1, // an MCP server's JSON
	"doc.go":             2, // a body to edit or to anchor
	"doctodo.go":         1, // links; docTodoLinks.link cleans the text
	"exitcode.go":        1, // where the cleaner is put on (Main)
	"graph.go":           2, // N-Triples
	"review.go":          2, // crit
	"runplan.go":         1, // an MCP server's JSON
	"secretsceremony.go": 2, // op
}

// TestOutputPassesTheCleaner: the root command puts cli.Printable on its
// output, so what a command prints to cmd.OutOrStdout or cmd.ErrOrStderr cannot
// drive a person's terminal. A new way round it has to be looked at.
func TestOutputPassesTheCleaner(t *testing.T) {
	got := map[string]int{}
	eachNode(t, func(file string, n ast.Node) {
		switch selector(n) {
		case "cli.Raw", "cli.Exact", "os.Stdout", "fmt.Print", "fmt.Printf", "fmt.Println":
			got[file]++
		}
	})
	if !maps.Equal(got, roundTheCleaner) {
		t.Errorf("uses of cli.Raw, cli.Exact, os.Stdout and fmt.Print by file:\n%v\nwant\n%v\n"+
			"Print a person's text to cmd.OutOrStdout() and JSON with printJSON, printRaw or cli.JSON. "+
			"If this one has to go round the cleaner, say why in roundTheCleaner.", got, roundTheCleaner)
	}
}

// severalLines lists, per file, how often it prints a text with fmt, which
// leaves its line breaks. -1 is any number.
var severalLines = map[string]int{
	"commandref.go":      -1, // writes a markdown file
	"doctodo.go":         -1, // docTodoRowFor and link put every text on one line
	"docrender.go":       1,  // an error of lode's own
	"exitcode.go":        2,  // an error, and it as JSON
	"gate.go":            1,  // the gate's report
	"graph.go":           1,  // N-Triples
	"install.go":         -1, // paths and words of this machine
	"reviewchange.go":    1,  // a diff
	"secretsceremony.go": 1,  // a line of an env file
}

// TestNamesStayOnOneLine: a title, a name or a branch is printed with
// cli.Fprintf or cli.Fprintln, which keep it on its line. With fmt it could
// print a line that looks like lode's.
func TestNamesStayOnOneLine(t *testing.T) {
	got := map[string]int{}
	eachNode(t, func(file string, n ast.Node) {
		call, ok := n.(*ast.CallExpr)
		if !ok || !strings.HasPrefix(selector(call.Fun), "fmt.Fprint") || severalLines[file] < 0 {
			return
		}
		if to, ok := call.Args[0].(*ast.UnaryExpr); ok && to.Op == token.AND {
			return // a buffer; what is printed of it is looked at there
		}
		for _, arg := range call.Args[1:] {
			if _, ok := arg.(*ast.BasicLit); !ok {
				got[file]++
				return
			}
		}
	})
	want := maps.Clone(severalLines)
	maps.DeleteFunc(want, func(_ string, n int) bool { return n < 0 })
	if !maps.Equal(got, want) {
		t.Errorf("texts printed with fmt.Fprint, Fprintf or Fprintln by file:\n%v\nwant\n%v\n"+
			"Use cli.Fprintf or cli.Fprintln. If the text has several lines, say so in severalLines.", got, want)
	}
}

// TestDocTodoLinksCleanText: the to-do table writes its links round the
// cleaner, so it cleans every text itself.
func TestDocTodoLinksCleanText(t *testing.T) {
	const evil = "evil\x1b[8m\x1b]8;;http://127.0.0.1/\x07"
	var buf bytes.Buffer
	links := docTodoLinks("https://worklode.example")
	var items []designdoc.TodoItem
	for _, typ := range []string{designdoc.TodoPlanDraft, designdoc.TodoBlocked, designdoc.TodoUnexecuted} {
		items = append(items, designdoc.TodoItem{Type: typ, Doc: "WL-SPEC-1 " + evil, Anchor: evil, Heading: evil,
			Plan: "WL-PLAN-2 " + evil, Detail: evil})
	}
	writeDocTodoTable(cli.Printable(&buf), links, "WL-SPEC-1", items,
		designdoc.Diagnostics{Unfollowed: []string{evil}, Cycles: []string{evil}, Notes: []string{evil}})
	out := buf.String()
	for _, ref := range []string{"WL-SPEC-1", "WL-PLAN-2"} {
		link := cli.Hyperlink(string(links)+"/"+ref, ref)
		if !strings.Contains(out, link) {
			t.Errorf("no link to %s in %q", ref, out)
		}
		out = strings.ReplaceAll(out, link, ref)
	}
	if cli.Clean(out) != out {
		t.Errorf("a terminal would obey something in %q", out)
	}
}

// eachNode calls f for every node of this package's source, tests left out.
func eachNode(t *testing.T, f func(file string, n ast.Node)) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(packageDir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no source files: %v", err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(src, func(n ast.Node) bool {
			f(filepath.Base(path), n)
			return true
		})
	}
}

// selector is n as "package.Name", or "".
func selector(n ast.Node) string {
	if sel, ok := n.(*ast.SelectorExpr); ok {
		if pkg, ok := sel.X.(*ast.Ident); ok {
			return pkg.Name + "." + sel.Sel.Name
		}
	}
	return ""
}
