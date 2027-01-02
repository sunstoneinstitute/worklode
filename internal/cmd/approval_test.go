package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestApprovalDecide covers `lode approval decide` (WL-REQ-1608): a verdict
// resolves the row and renders it, and the store's own-work refusal reaches
// the caller as an error.
func TestApprovalDecide(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)

	var id int64
	if _, _, err := st.RecordEvent(context.Background(), "cli", "seed-decide", "test.seed", []byte(`{}`),
		func(tx *sql.Tx, _ int64) error {
			if _, err := store.InsertAwaitingApproval(tx, st.Now(), "deliverable", "DEL-1", "r1", "", nil, nil, nil); err != nil {
				return err
			}
			a, err := store.ApprovalByKey(tx, "deliverable", "DEL-1", "r1", "")
			if a != nil {
				id = a.ID
			}
			return err
		}); err != nil {
		t.Fatalf("seed approval: %v", err)
	}
	if _, err := runLode(t, "approval", "decide", strconv.FormatInt(id, 10), "--verdict", "approve", "--revision", "r0"); err == nil ||
		!strings.Contains(err.Error(), "changed after you read it") {
		t.Errorf("deciding an older revision: err = %v, want the refusal", err)
	}
	out, err := runLode(t, "approval", "decide", strconv.FormatInt(id, 10),
		"--verdict", "request_changes", "--revision", "r1", "--note", "needs tests")
	if err != nil {
		t.Fatalf("approval decide: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "changes_requested") || !strings.Contains(out, "alice") || !strings.Contains(out, "needs tests") {
		t.Errorf("approval decide output = %q, want changes_requested by alice with the note", out)
	}

	task := addTask(t, "--project", "proj", "--title", "My own work")
	out, err = runLode(t, "approval", "add", "task", task.ID, "--revision", "abc", "--json")
	if err != nil {
		t.Fatalf("approval add: %v\noutput: %s", err, out)
	}
	var a model.Approval
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if _, err := runLode(t, "approval", "decide", strconv.FormatInt(a.ID, 10), "--verdict", "approve"); err == nil ||
		!strings.Contains(err.Error(), "you authored this change") {
		t.Errorf("deciding own work: err = %v, want the authorship refusal", err)
	}
}

// TestApprovalAddRequirement covers `lode approval add` end to end (WL-SPEC-75
// §13.6): the ad-hoc requirement round-trips to the server and renders, a
// document target is named by any reference rather than by its "doc:<id>"
// entity id, and naming both a role and an actor is refused.
func TestApprovalAddRequirement(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	task := addTask(t, "--project", "proj", "--title", "Needs a second pair of eyes")
	out, err := runLode(t, "approval", "add", "task", task.ID,
		"--role", "science-leads", "--lane", "science", "--revision", "abc123")
	if err != nil {
		t.Fatalf("approval add: %v\noutput: %s", err, out)
	}
	for _, want := range []string{task.ID, "science-leads", "awaiting", "abc123"} {
		if !strings.Contains(out, want) {
			t.Errorf("approval add output = %q, want it to name %q", out, want)
		}
	}

	// A document is named by reference; the CLI resolves it to the
	// "doc:<id>" entity id the approvals table stores.
	specFile := writeDocFile(t, docTestBody)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--slug", "adhoc-spec", "--file", specFile); err != nil {
		t.Fatalf("doc add: %v", err)
	}
	out, err = runLode(t, "approval", "add", "doc", "adhoc-spec", "--actor", "alice", "--json")
	if err != nil {
		t.Fatalf("approval add doc: %v\noutput: %s", err, out)
	}
	var a model.Approval
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if a.EntityKind != "doc" || !strings.HasPrefix(a.EntityID, "doc:") {
		t.Errorf("approval = %+v, want a doc: entity id", a)
	}
	if a.SubjectRevision == "" {
		t.Error("a document requirement must bind to the document's current version")
	}

	// Both a role and an actor is a refusal, not a silent preference.
	if _, err := runLode(t, "approval", "add", "task", task.ID,
		"--role", "science-leads", "--actor", "alice"); err == nil {
		t.Error("approval add --role --actor: want an error, got nil")
	}
}

// TestApprovalWithdraw covers `lode approval withdraw` (WL-REQ-1607), and that
// adding one to a deliverable names the roles the project's flow uses, also in
// completion.
func TestApprovalWithdraw(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	d, _, err := c.CreateDeliverable(t.Context(), "proj", model.CreateDeliverableInput{Name: "Story + social"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ApplyApprovalFlow(t.Context(), "proj", "story", nil); err != nil {
		t.Fatal(err)
	}

	add := func(args ...string) string {
		t.Helper()
		out, err := runLode(t, append([]string{"approval", "add", "deliverable", d.ID}, args...)...)
		if err != nil {
			t.Fatalf("approval add %v: %v\noutput: %s", args, err, out)
		}
		return out
	}
	for _, c := range []struct {
		args  []string
		roles bool // the flow's roles are named
		slip  bool // and the one given is none of them
	}{
		{[]string{"--lane", "legal", "--role", "editrs"}, true, true},
		{[]string{"--lane", "style", "--role", "editors"}, true, false},
		{[]string{"--lane", "open"}, true, false},
		{[]string{"--lane", "alice", "--actor", "alice"}, false, false},
	} {
		out := add(c.args...)
		if strings.Contains(out, "review flow uses: ") != c.roles || strings.Contains(out, `no role "editrs"`) != c.slip ||
			c.roles && !strings.Contains(out, "editors, ") {
			t.Errorf("approval add %v = %q", c.args, out)
		}
	}
	out, err := runLode(t, "__complete", "approval", "add", "deliverable", d.ID, "--role", "ed")
	if err != nil || !strings.HasPrefix(out, "editors\n") {
		t.Errorf("complete --role = %q, %v", out, err)
	}

	rows, _, err := c.ListApprovals(t.Context(), model.ApprovalListParams{EntityKind: "deliverable", EntityID: d.ID})
	if err != nil {
		t.Fatal(err)
	}
	var own []string
	for _, a := range rows.Approvals {
		if *a.CreatedBy == "alice" {
			own = append(own, strconv.FormatInt(a.ID, 10))
		}
	}
	out, err = runLode(t, "__complete", "approval", "withdraw", "")
	if err != nil || strings.Count(out, "Story + social") != len(own) || len(own) != 4 {
		t.Errorf("complete withdraw = %q, %v, want %v", out, err, own)
	}
	if _, err := runLode(t, "approval", "withdraw", own[0]); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Errorf("without --reason: %v", err)
	}
	out, err = runLode(t, "approval", "withdraw", own[0], "--reason", "a slip")
	if err != nil || !strings.Contains(out, "withdrew approval "+own[0]+" on deliverable "+d.ID) {
		t.Errorf("approval withdraw = %q, %v", out, err)
	}
	if _, err := runLode(t, "approval", "withdraw", own[0], "--reason", "a slip"); err == nil {
		t.Error("withdrawing it twice succeeded")
	}
}

// TestApprovalDecideSaysTheDocumentWasAccepted: the last approval of a submitted
// plan accepts it, or says why it could not (WL-REQ-1659).
func TestApprovalDecideSaysTheDocumentWasAccepted(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	for _, tc := range []struct{ slug, body, want string }{
		{"good", docPlanMintBody, "so the document is now accepted."},
		{"bad", "# No tasks\n\nNothing to do.\n", "but the document was not accepted: "},
	} {
		if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "plan", "--slug", tc.slug, "--file", writeDocFile(t, tc.body)); err != nil {
			t.Fatalf("doc add %s: %v", tc.slug, err)
		}
		id, err := resolveDocID(context.Background(), c, tc.slug)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runLode(t, "doc", "submit", tc.slug); err != nil {
			t.Fatalf("doc submit %s: %v", tc.slug, err)
		}
		a, _, err := c.RequireApproval(context.Background(), model.RequireApprovalInput{EntityKind: "doc", EntityID: model.DocEntityID(id)})
		if err != nil {
			t.Fatal(err)
		}
		out, err := runLode(t, "approval", "decide", strconv.FormatInt(a.ID, 10), "--verdict", "approve")
		if err != nil {
			t.Fatalf("approval decide: %v\noutput: %s", err, out)
		}
		if !strings.Contains(out, "approved") || !strings.Contains(out, tc.want) {
			t.Errorf("%s: output = %q, want it to say %q", tc.slug, out, tc.want)
		}
	}
}
