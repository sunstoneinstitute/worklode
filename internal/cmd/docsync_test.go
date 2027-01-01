package cmd

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestDocSync: `lode doc sync` lists the specs an older server left behind, refuses
// --apply to somebody who does not lead the project, and moves them for its lead.
// A second run and a closed project each get a line of their own, and exit 0
// (WL-REQ-1298).
func TestDocSync(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	run := func(args ...string) string {
		t.Helper()
		out, err := runLode(t, args...)
		if err != nil {
			t.Fatalf("lode %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}
	want := func(out string, lines ...string) {
		t.Helper()
		out = strings.Join(strings.Fields(out), " ")
		for _, line := range lines {
			if !strings.Contains(out, line) {
				t.Errorf("output lacks %q:\n%s", line, out)
			}
		}
	}
	sync := []string{"doc", "sync", "--project", "proj"}
	want(run(sync...), "Nothing to move: every spec of proj shows the newest accepted text of its rules.")

	run("doc", "add", "--project", "proj", "--kind", "spec", "--slug", "one", "--file", writeDocFile(t, docSpecTwoSections))
	run("doc", "accept", "one")
	run("rule", "edit", "PROJ-REQ-1", "--file", writeDocFile(t, "Newer.\n"))
	run("rule", "accept", "PROJ-REQ-1")
	db := st.DBForTests()
	if _, err := db.Exec(`UPDATE doc_rules SET rule_version = 1`); err != nil {
		t.Fatal(err)
	}

	want(run(sync...), "Older rule text than the newest accepted one in 1 spec of proj. Nothing has moved yet: --apply does it.",
		"SPEC STATUS SECTION RULE RULE STATUS SHOWN ACCEPTED", "PROJ-SPEC-1 accepted 1 PROJ-REQ-1 accepted 1 2")
	var list model.DocSync
	if err := json.Unmarshal([]byte(run(append(sync, "--json")...)), &list); err != nil || len(list.Specs) != 1 || list.Applied {
		t.Errorf("--json = %+v, %v", list, err)
	}

	ctx := t.Context()
	if err := st.CreateActor(ctx, "bo", "human", "Bo", false); err != nil {
		t.Fatal(err)
	}
	token, err := st.CreateToken(ctx, "bo", "t", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LODE_TOKEN", token)
	want(run(sync...), "PROJ-SPEC-1 accepted 1")
	apply := append(sync, "--apply")
	_, err = runLode(t, apply...)
	var refused *cli.ClientError
	if !errors.As(err, &refused) || refused.Status != 403 || !strings.Contains(err.Error(), "only the project's lead or an administrator can") {
		t.Errorf("--apply by somebody who does not lead = %v", err)
	}
	if _, err := db.Exec(`INSERT INTO project_participants (project_id, actor_id, role, is_lead, added_at) VALUES ('proj', 'bo', 'editor', true, now())`); err != nil {
		t.Fatal(err)
	}
	want(run(apply...), "Moved 1 spec of proj to the newest accepted text of the rules. A draft gets no new version.",
		"SPEC STATUS OLD NEW RULES", "PROJ-SPEC-1 accepted 2 3 PROJ-REQ-1 v2")
	want(run("doc", "show", "one"), "Newer.")
	for _, args := range [][]string{apply, sync} {
		want(run(args...), "Nothing to move")
	}
	if err := json.Unmarshal([]byte(run(append(apply, "--json")...)), &list); err != nil || len(list.Specs) != 0 || !list.Applied {
		t.Errorf("--apply --json with nothing to move = %+v, %v", list, err)
	}

	if _, err := db.Exec(`UPDATE projects SET closed_at = now(), closed_by = 'bo'`); err != nil {
		t.Fatal(err)
	}
	want(run(sync...), "Project proj is closed. Its specs keep the text they had.")
	if _, err := runLode(t, apply...); !errors.As(err, &refused) || refused.Status != 409 || !strings.Contains(err.Error(), "this project is closed") {
		t.Errorf("--apply on a closed project = %v", err)
	}
	if _, err := runLode(t, "doc", "sync", "--project=", "--apply"); !errors.Is(err, errNoProject) {
		t.Errorf("--apply on every project = %v, want %v", err, errNoProject)
	}
}
