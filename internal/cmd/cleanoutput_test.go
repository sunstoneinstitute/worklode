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
// what somebody wrote to a terminal: a clipboard write and a hidden line. The
// output for a person has none of it, and --json has every byte.
func TestOthersTextIsClean(t *testing.T) {
	const evil = "evil\x1b]52;c;ZXZpbA==\x07 \x1b[8mhidden\u009b8m"
	task := model.TaskDetail{Task: model.Task{ID: "WL-1", Project: "worklode", State: "draft",
		Title: evil, Body: "first\n\tsecond " + evil}}
	list, err := json.Marshal(model.TaskListResponse{Tasks: []model.Task{task.Task}})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	refusal, _ := json.Marshal(map[string]string{"error": evil})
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
// cleaner (cli.Raw, cli.Exact) or the process's own output. Each is JSON, bytes
// that somebody feeds back, a child program that gets the terminal, or links
// that lode itself adds to clean text.
var roundTheCleaner = map[string]int{
	"channel.go":         1, // an MCP server's JSON
	"doc.go":             3, // lint's JSON, and a body to edit or to anchor
	"doctodo.go":         1, // links; docTodoLinks.link cleans the text
	"event.go":           1, // JSON
	"exitcode.go":        2, // where the cleaner is put on (Main), and an error as JSON
	"graph.go":           2, // N-Triples
	"review.go":          2, // crit
	"root.go":            1, // printRaw: --json
	"runplan.go":         1, // an MCP server's JSON
	"secretsceremony.go": 2, // op
	"worklisten.go":      1, // JSON
}

// TestOutputPassesTheCleaner: the root command puts cli.Printable on its
// output, so what a command prints to cmd.OutOrStdout or cmd.ErrOrStderr cannot
// drive a person's terminal. A new way round it has to be looked at.
func TestOutputPassesTheCleaner(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(packageDir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no source files: %v", err)
	}
	got := map[string]int{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, _ := sel.X.(*ast.Ident)
			if pkg == nil {
				return true
			}
			switch pkg.Name + "." + sel.Sel.Name {
			case "cli.Raw", "cli.Exact", "os.Stdout", "fmt.Print", "fmt.Printf", "fmt.Println":
				got[filepath.Base(path)]++
			}
			return true
		})
	}
	if !maps.Equal(got, roundTheCleaner) {
		t.Errorf("uses of cli.Raw, cli.Exact, os.Stdout and fmt.Print by file:\n%v\nwant\n%v\n"+
			"Print a person's text to cmd.OutOrStdout() and JSON with printJSON or printRaw. "+
			"If this one has to go round the cleaner, say why in roundTheCleaner.", got, roundTheCleaner)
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
