//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestTaskRenameEndToEnd: `lode task rename` moves a task to a new id over
// the API, rewrites a rule citing it, keeps the old id resolving
// (WL-REQ-1945, WL-RULE-1946, WL-REQ-1947), and rewrites a tracked file in
// the checkout it runs in (WL-REQ-1948).
func TestTaskRenameEndToEnd(t *testing.T) {
	ctx := context.Background()
	st := store.OpenTestStore(t)
	handler, _, err := api.NewServer(st, api.Config{BootstrapToken: bootstrapToken})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: "rn", Name: "Rename", Key: "RN"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	task, _, err := admin.CreateTask(ctx, model.CreateTaskInput{Project: "rn", Title: "Target", Priority: "high", Kind: "feature"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, _, err := admin.AddRule(ctx, model.AddRuleInput{Project: "rn", Heading: "Names a task",
		Body: model.Markdown("Done in " + task.ID + ".")}); err != nil {
		t.Fatalf("add rule: %v", err)
	}

	// A throwaway checkout, so the file rewrite cannot touch this repo.
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"add", "notes.md"}} {
		if args[0] == "add" {
			if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("See "+task.ID+".\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(dir)
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", bootstrapToken)

	// --json explicitly: runLodeCLI reuses one root command, so a flag an
	// earlier test set would otherwise decide the output format.
	out, err := runLodeCLI(t, "task", "rename", task.ID, "RN-40", "--json")
	if err != nil {
		t.Fatalf("task rename: %v\n%s", err, out)
	}
	var res struct {
		Result model.RefRenameResult `json:"result"`
		Files  []struct {
			Path string `json:"path"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if len(res.Result.Renames) != 1 || res.Result.Renames[0].From != task.ID || res.Result.Renames[0].To != "RN-40" ||
		len(res.Files) != 1 || res.Files[0].Path != "notes.md" {
		t.Errorf("output = %q", out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "notes.md")); string(b) != "See RN-40.\n" {
		t.Errorf("file = %q", b)
	}
	r, _, err := admin.GetRule(ctx, "RN-REQ-1")
	if err != nil || !strings.Contains(string(r.Body), "Done in RN-40.") {
		t.Errorf("rule = %q, %v", r.Body, err)
	}
	got, _, err := admin.GetTask(ctx, task.ID)
	if err != nil || got.ID != "RN-40" {
		t.Errorf("old id resolves to %+v, %v", got, err)
	}
}
