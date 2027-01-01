package mcp_test

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const approvalInstruction = "Ask the user with your question tool (e.g. AskUserQuestion), offering these choices. Ask why when they request changes or reject, and pass the reason as the note; a note is optional when they approve. In a voice conversation, read the approval and the choices and wait for the verdict. Then call approval_decide with that verdict and confirmed=true."

func TestReviewTools(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice := f.connect(t, f.alice, oldProtocol, nil)
	bob := f.connect(t, f.bob, oldProtocol, nil)
	h := handleOf(t, call(t, alice, "project_use", map[string]any{"project": "WL", "confirmed": true}))
	api := f.client(f.alice)

	res := call(t, alice, "doc_add", map[string]any{"project": h, "kind": "spec", "title": "Reviewed thing", "body": "## 1. Scope {#sec-1}\n\nText.\n"})
	if res.IsError {
		t.Fatalf("doc_add = %s", text(res, 0))
	}
	doc, err := api.ResolveDoc(ctx, "WL-SPEC-1")
	if err != nil {
		t.Fatal(err)
	}
	res = call(t, alice, "approval_add", map[string]any{"project": h, "entity": "spec one", "approver": "bob"})
	if res.IsError {
		t.Fatalf("approval_add = %s", text(res, 0))
	}
	id, _ := strconv.ParseInt(strings.Fields(text(res, 0))[1], 10, 64)

	state := func(id int64) string {
		t.Helper()
		r, _, err := api.ListApprovals(ctx, model.ApprovalListParams{})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range r.Approvals {
			if a.ID == id {
				return a.State
			}
		}
		return "decided"
	}
	if res := call(t, bob, "approval_list", nil); res.IsError || !strings.Contains(text(res, 1), "Reviewed thing") {
		t.Fatalf("approval_list = %+v", res.Content)
	}

	// A verdict without confirmed=true decides nothing.
	res = call(t, bob, "approval_decide", map[string]any{"id": id, "verdict": "approve"})
	d := detail(t, res)
	if res.IsError || d["instruction"] != approvalInstruction || d["approver"] != "bob" || d["entity"] != "doc "+model.DocEntityID(doc.ID) || len(d["choices"].([]any)) != 3 {
		t.Fatalf("fallback = %+v", res.Content)
	}
	if s := state(id); s != "awaiting" {
		t.Fatalf("unconfirmed verdict left %q", s)
	}

	// Sending it back without a reason decides nothing and asks for one.
	if res := call(t, bob, "approval_decide", map[string]any{"id": id, "verdict": "request changes", "confirmed": true}); !res.IsError || !strings.Contains(text(res, 0), "Ask the user why") {
		t.Fatalf("decide without a reason = %+v", res.Content)
	}
	if s := state(id); s != "awaiting" {
		t.Fatalf("verdict without a reason left %q", s)
	}

	// The confirmed verdict decides it.
	if res := call(t, bob, "approval_decide", map[string]any{"id": id, "verdict": "request changes", "note": "tests", "confirmed": true}); res.IsError {
		t.Fatalf("confirmed decide = %s", text(res, 0))
	}
	if s := state(id); s != "decided" {
		t.Fatalf("confirmed verdict left %q", s)
	}

	// doc_reviewers sets and reads; approval_request opens bob's lane.
	if res := call(t, alice, "doc_reviewers", map[string]any{"project": h, "id": "spec 1", "reviewers": []string{"bob"}}); res.IsError {
		t.Fatalf("doc_reviewers set = %s", text(res, 0))
	}
	if res := call(t, alice, "doc_reviewers", map[string]any{"project": h, "id": "spec 1"}); res.IsError || !strings.Contains(text(res, 0), "reviewed by bob") {
		t.Fatalf("doc_reviewers = %+v", res.Content)
	}
	if res := call(t, alice, "approval_request", map[string]any{"project": h, "doc": "spec 1"}); res.IsError {
		t.Fatalf("approval_request = %s", text(res, 0))
	}
	r, _, _ := api.ListApprovals(ctx, model.ApprovalListParams{})
	var docID int64
	for _, a := range r.Approvals {
		if a.Lane != "" {
			docID = a.ID
		}
	}

	// Elicitation only for a capable client; the accepted retry decides.
	var asked []string
	accept := func(_ context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		asked = append(asked, req.Params.Message)
		return &sdk.ElicitResult{Action: "accept", Content: map[string]any{"verdict": "approve", "note": "fine"}}, nil
	}
	for _, c := range []*sdk.ClientSession{f.connect(t, f.bob, newProtocol, nil), f.connect(t, f.bob, oldProtocol, accept)} {
		if res := call(t, c, "approval_decide", map[string]any{"id": docID}); res.IsError || detail(t, res)["instruction"] != approvalInstruction {
			t.Fatalf("incapable client = %+v", res.Content)
		}
	}
	if len(asked) != 0 || state(docID) != "awaiting" {
		t.Fatalf("elicited %d times or decided", len(asked))
	}
	if res := call(t, f.connect(t, f.bob, newProtocol, accept), "approval_decide", map[string]any{"id": docID}); res.IsError {
		t.Fatalf("elicited decide = %s", text(res, 0))
	}
	if len(asked) != 1 || !strings.Contains(asked[0], "Reviewed thing") || !strings.Contains(asked[0], "revision 1") || !strings.Contains(asked[0], "bob") {
		t.Fatalf("elicitation = %q", asked)
	}
	if s := state(docID); s != "decided" {
		t.Fatalf("elicited verdict left %q", s)
	}

	// A role-gated row with stale group claims answers with the reconnect text.
	gated, _, err := api.RequireApproval(ctx, model.RequireApprovalInput{EntityKind: "doc", EntityID: model.DocEntityID(doc.ID), Lane: "ops", Role: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	res = call(t, bob, "approval_decide", map[string]any{"id": gated.ID, "verdict": "approve", "confirmed": true})
	if !res.IsError || !strings.Contains(text(res, 0), "Reconnect the Worklode connector") || f.count(t, "approval_decide", "refused") != 1 {
		t.Fatalf("stale groups = %+v", res.Content)
	}
}

// TestApprovalDecideRevision: a verdict binds the revision the user was
// shown (WL-REQ-1608), whether the client passes it or answers a form.
func TestApprovalDecideRevision(t *testing.T) {
	f := newFixture(t)
	bob := f.connect(t, f.bob, oldProtocol, nil)
	task, _, err := f.client(f.alice).CreateTask(t.Context(), model.CreateTaskInput{Project: "worklode", Title: "Approve me", Kind: "chore", Priority: "low"})
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := f.client(f.alice).RequireApproval(t.Context(), model.RequireApprovalInput{EntityKind: "task", EntityID: task.ID, Actor: "bob", Revision: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	moveTo := func(revision string) {
		t.Helper()
		if _, err := f.st.DBForTests().Exec(`UPDATE approvals SET subject_revision = $2 WHERE id = $1`, a.ID, revision); err != nil {
			t.Fatal(err)
		}
	}
	if d := detail(t, call(t, bob, "approval_decide", map[string]any{"id": a.ID})); d["revision"] != "r1" {
		t.Fatalf("shown revision = %v", d["revision"])
	}
	moveTo("r2")
	args := map[string]any{"id": a.ID, "verdict": "approve", "revision": "r1", "confirmed": true}
	if res := call(t, bob, "approval_decide", args); !res.IsError || !strings.Contains(text(res, 0), "changed after you read it") {
		t.Fatalf("a verdict on r1 with r2 waiting = %+v", res.Content)
	}
	// The row moves while the form is open.
	c := f.connect(t, f.bob, newProtocol, func(context.Context, *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		moveTo("r3")
		return &sdk.ElicitResult{Action: "accept", Content: map[string]any{"verdict": "approve"}}, nil
	})
	if res := call(t, c, "approval_decide", map[string]any{"id": a.ID}); !res.IsError || !strings.Contains(text(res, 0), "changed after you read it") {
		t.Fatalf("a form answered on r2 with r3 waiting = %+v", res.Content)
	}
	args["revision"] = "r3"
	if res := call(t, bob, "approval_decide", args); res.IsError || text(res, 0) != "Recorded approved on approval "+strconv.FormatInt(a.ID, 10)+"." {
		t.Fatalf("a verdict on r3 = %+v", res.Content)
	}
}

// WL-1227: approval_add on a task binds a revision, so the row can be decided.
func TestTaskApprovalDecides(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice := f.connect(t, f.alice, oldProtocol, nil)
	bob := f.connect(t, f.bob, oldProtocol, nil)
	h := handleOf(t, call(t, alice, "project_use", map[string]any{"project": "WL", "confirmed": true}))
	api := f.client(f.alice)

	task, _, err := api.CreateTask(ctx, model.CreateTaskInput{Project: "worklode", Title: "Approve me", Kind: "chore", Priority: "low"})
	if err != nil {
		t.Fatal(err)
	}
	res := call(t, alice, "approval_add", map[string]any{"project": h, "entity": task.ID, "approver": "bob"})
	if res.IsError {
		t.Fatalf("approval_add = %s", text(res, 0))
	}
	id, _ := strconv.ParseInt(strings.Fields(text(res, 0))[1], 10, 64)
	if res := call(t, bob, "approval_decide", map[string]any{"id": id, "verdict": "approve", "confirmed": true}); res.IsError {
		t.Fatalf("approval_decide = %s", text(res, 0))
	}
}

// TestApprovalDecideChangesRequested decides a changes_requested row through
// MCP (WL-REQ-1608) and lists approvals by each state.
func TestApprovalDecideChangesRequested(t *testing.T) {
	f := newFixture(t)
	alice := f.connect(t, f.alice, oldProtocol, nil)
	bob := f.connect(t, f.bob, oldProtocol, nil)
	h := handleOf(t, call(t, alice, "project_use", map[string]any{"project": "WL", "confirmed": true}))
	if res := call(t, alice, "doc_add", map[string]any{"project": h, "kind": "spec", "title": "Twice decided", "body": "## 1. Scope {#sec-1}\n\nText.\n"}); res.IsError {
		t.Fatalf("doc_add = %s", text(res, 0))
	}
	doc, err := f.client(f.alice).ResolveDoc(t.Context(), "WL-SPEC-1")
	if err != nil {
		t.Fatal(err)
	}
	// One row per lane: the key is (entity, revision, lane), so a second
	// requirement on the same lane would return the first row.
	add := func(lane string) int64 {
		t.Helper()
		a, _, err := f.client(f.alice).RequireApproval(t.Context(), model.RequireApprovalInput{
			EntityKind: "doc", EntityID: model.DocEntityID(doc.ID), Lane: lane, Actor: "bob"})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	decide := func(id int64, verdict string) {
		t.Helper()
		if res := call(t, bob, "approval_decide", map[string]any{"id": id, "verdict": verdict, "note": "why", "confirmed": true}); res.IsError {
			t.Fatalf("approval_decide %d %s = %s", id, verdict, text(res, 0))
		}
	}
	listed := func(state string, want int) {
		t.Helper()
		res := call(t, bob, "approval_list", map[string]any{"state": state})
		if res.IsError {
			t.Fatalf("approval_list %s = %s", state, text(res, 0))
		}
		if got := text(res, 0); !strings.HasPrefix(got, strconv.Itoa(want)+" approvals") && !(want == 0 && strings.HasPrefix(got, "No approvals")) {
			t.Fatalf("approval_list %s = %q, want %d", state, got, want)
		}
	}

	changed := add("changed")
	decide(changed, "request changes")
	listed("changes_requested", 1)
	listed("awaiting", 0)

	decide(changed, "approve")
	listed("changes_requested", 0)
	listed("approved", 1)

	rejected := add("rejected")
	decide(rejected, "reject")
	listed("rejected", 1)

	add("waiting")
	listed("awaiting", 1)
	listed("", 1)
}

// TestApprovalAddNamesTheRowItGot: the server answers a repeated request with
// the approval already there, which may be decided. Somebody else is asked too.
func TestApprovalAddNamesTheRowItGot(t *testing.T) {
	f := newFixture(t)
	alice := f.connect(t, f.alice, oldProtocol, nil)
	bob := f.connect(t, f.bob, oldProtocol, nil)
	h := handleOf(t, call(t, alice, "project_use", map[string]any{"project": "WL", "confirmed": true}))
	task, _, err := f.client(f.alice).CreateTask(t.Context(), model.CreateTaskInput{Project: "worklode", Title: "Approve me", Kind: "chore", Priority: "low"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(approver, want string) string {
		t.Helper()
		res := call(t, alice, "approval_add", map[string]any{"project": h, "entity": task.ID, "approver": approver})
		id := strings.Fields(text(res, 0) + " - -")[1]
		if got := strings.TrimPrefix(text(res, 0), "Approval "+id+" on "+task.ID); res.IsError || got != want {
			t.Errorf("approval_add %s = %q, want %q", approver, text(res, 0), want)
		}
		return id
	}
	decide := func(id, verdict string) {
		t.Helper()
		if res := call(t, bob, "approval_decide", map[string]any{"id": json.Number(id), "verdict": verdict, "note": "why", "confirmed": true}); res.IsError {
			t.Fatalf("approval_decide = %s", text(res, 0))
		}
	}

	id := add("bob", " now waits on bob.")
	if other := add("alice", " now waits on alice."); other == id {
		t.Errorf("alice got approval %s, which waits on bob", id)
	}
	decide(id, "request changes")
	if again := add("bob", " was already there. It is changes requested and waits on bob."); again != id {
		t.Errorf("asked bob again = approval %s, want %s", again, id)
	}
	decide(id, "approve")
	add("bob", " was already there. It is approved by bob.")
}

// TestApprovalDecideAcceptsTheDocument: approval_decide says that the last
// approval accepted the document, or why it did not (WL-REQ-1659, WL-REQ-1842).
func TestApprovalDecideAcceptsTheDocument(t *testing.T) {
	f := newFixture(t)
	bob := f.connect(t, f.bob, oldProtocol, nil)
	api := f.client(f.alice)
	for slug, tc := range map[string]struct{ body, want, status string }{
		"good": {"# Good\n\n## Tasks\n\n### Task 1 — Do it\n\n```yaml\nkind: chore\n```\n\nDo it.\n", "so the document is now accepted.", "accepted"},
		"bad":  {"# Bad\n\nNo tasks.\n", "but the document was not accepted: ", "draft"},
	} {
		doc, _, err := api.CreateDoc(t.Context(), model.CreateDocInput{Project: "worklode", Kind: "plan", Slug: slug, Body: model.Markdown(tc.body)})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := api.SubmitDoc(t.Context(), doc.ID); err != nil {
			t.Fatal(err)
		}
		a, _, err := api.RequireApproval(t.Context(), model.RequireApprovalInput{EntityKind: "doc", EntityID: model.DocEntityID(doc.ID), Actor: "bob"})
		if err != nil {
			t.Fatal(err)
		}
		res := call(t, bob, "approval_decide", map[string]any{"id": a.ID, "verdict": "approve", "confirmed": true})
		if res.IsError || !strings.HasPrefix(text(res, 0), "Recorded approved on approval ") || !strings.Contains(text(res, 0), tc.want) {
			t.Errorf("%s: approval_decide = %q, want %q", slug, text(res, 0), tc.want)
		}
		if got, err := api.ResolveDoc(t.Context(), doc.FormatRef()); err != nil || got.Status != tc.status {
			t.Errorf("%s is %s, %v, want %s", slug, got.Status, err, tc.status)
		}
	}
}
