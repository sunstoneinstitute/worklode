package cmd

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestDoneDeclarationCommands drives WL-REQ-1615's four commands against a real
// server: the task flags store a list, NULL and {}, and the project field
// replaces its list.
func TestDoneDeclarationCommands(t *testing.T) {
	st, c := testServer(t, api.Config{}, nil)
	ctx := context.Background()
	if err := st.CreateProject(ctx, "proj", "Proj", "PROJ"); err != nil {
		t.Fatal(err)
	}
	task := createTaskInState(t, st, c, "fixture", "ready")
	del, _, err := c.CreateDeliverable(ctx, "proj", model.CreateDeliverableInput{Name: "Dataset"})
	if err != nil {
		t.Fatal(err)
	}

	stored := func() []string {
		t.Helper()
		got, err := st.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Deliverables
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := runLode(t, args...)
		if err != nil {
			t.Fatalf("lode %v: %v\n%s", args, err, out)
		}
		return out
	}

	run("task", "edit", task.ID, "--deliverable", "merge", "--deliverable", del.ID)
	if got := stored(); !reflect.DeepEqual(got, []string{"merge", del.ID}) {
		t.Errorf("--deliverable twice stored %#v", got)
	}
	if out := run("task", "show", task.ID); !strings.Contains(out, "deliverables: merge, "+del.ID) {
		t.Errorf("task show does not name the override:\n%s", out)
	}
	run("task", "edit", task.ID, "--priority", "low")
	if got := stored(); !reflect.DeepEqual(got, []string{"merge", del.ID}) {
		t.Errorf("an unrelated edit changed the declaration to %#v", got)
	}
	run("task", "edit", task.ID, "--deliverable", "manual")
	if got := stored(); !reflect.DeepEqual(got, []string{"manual"}) {
		t.Errorf("--deliverable did not replace the list: %#v", got)
	}
	run("task", "edit", task.ID, "--deliverable-none")
	if got := stored(); got == nil || len(got) != 0 {
		t.Errorf("--deliverable-none stored %#v, want an empty list", got)
	}
	if out := run("task", "brief", task.ID); strings.Contains(out, "done when:") {
		t.Errorf("brief of a task that declares nothing:\n%s", out)
	}
	run("task", "edit", task.ID, "--deliverable-inherit")
	if got := stored(); got != nil {
		t.Errorf("--deliverable-inherit stored %#v, want nil", got)
	}
	if out := run("task", "show", task.ID); strings.Contains(out, "deliverables:") {
		t.Errorf("task show of an inheriting task names a declaration:\n%s", out)
	}

	if out := run("project", "set", "default-deliverables", del.ID, "merge", "proj"); strings.TrimSpace(out) != "default deliverables: "+del.ID+", merge" {
		t.Errorf("project set default-deliverables printed %q", out)
	}
	if out := run("task", "brief", task.ID); !strings.Contains(out, "done when:\n  Dataset (deliverable "+del.ID+")") {
		t.Errorf("brief does not show the project default:\n%s", out)
	}
	if out := run("project", "show", "--project", "proj"); !strings.Contains(out, "default deliverables: "+del.ID+", merge") {
		t.Errorf("project show:\n%s", out)
	}
	var p model.Project
	if err := json.Unmarshal([]byte(run("project", "set", "default-deliverables", "proj", "--json")), &p); err != nil {
		t.Fatal(err)
	}
	if p.DefaultDeliverables == nil || len(p.DefaultDeliverables) != 0 {
		t.Errorf("no refs left %#v, want an empty list", p.DefaultDeliverables)
	}
	if out, err := runLode(t, "project", "set", "default-deliverables", "review", "proj"); err == nil || !strings.Contains(out+err.Error(), `"review"`) {
		t.Errorf("an unknown reference = %v, %s", err, out)
	}
}

// TestTaskEditDeliverableFlagsExclude: two of the three flags contradict each
// other, and the command says so before it calls the server.
func TestTaskEditDeliverableFlagsExclude(t *testing.T) {
	t.Setenv("LODE_SERVER", "http://127.0.0.1:1")
	for _, flags := range [][]string{
		{"--deliverable", "merge", "--deliverable-none"},
		{"--deliverable", "merge", "--deliverable-inherit"},
		{"--deliverable-none", "--deliverable-inherit"},
	} {
		_, err := runLode(t, append([]string{"task", "edit", "WL-1"}, flags...)...)
		if err == nil || !strings.Contains(err.Error(), "none of the others can be") {
			t.Errorf("%v = %v, want a mutual exclusion error", flags, err)
		}
	}
}
