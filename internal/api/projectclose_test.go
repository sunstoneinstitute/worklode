package api_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/blobstore"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests hold a closed investigation to its rule: everything in it can be
// read, nothing can be changed, and only a task that was still open can be
// finished or dropped.

const closedSays = "this project is closed: only tasks that were still open can be finished or dropped"

// shut closes the project as it stands, without the walk to External
// Distribution that TestInvestigationWalk takes.
func (v *investigation) shut() {
	v.t.Helper()
	v.exec("shut-proj", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE projects SET closed_at = now(), closed_by = 'lena' WHERE id = 'proj'`)
		return err
	})
}

// staysOpen names every write route a closed project does not refuse, and why.
// TestClosedProjectRefusesEveryWrite fails on a route that is neither here nor
// among its probes, so a new route must answer the question.
var staysOpen = map[string]string{
	// A task that was still open can be finished or dropped.
	"POST /api/v1/tasks/{id}/complete":                  "finishes a task",
	"POST /api/v1/tasks/{id}/abandon":                   "drops a task",
	"POST /api/v1/tasks/{id}/release":                   "lets go of a claim",
	"POST /api/v1/tasks/{id}/renew":                     "keeps a claim until the task is finished",
	"POST /api/v1/tasks/{id}/lease/worktree":            "keeps a claim until the task is finished",
	"POST /api/v1/tasks/{id}/agent-session":             "the record of an agent's session",
	"POST /api/v1/tasks/{id}/agent-session/end":         "the record of an agent's session",
	"POST /api/v1/tasks/{id}/secrets-materialized":      "the record of an agent's session",
	"POST /api/v1/instructions/claim":                   "delivers what was already said",
	"POST /api/v1/merges":                               "a merged pull request finishes its task",
	"POST /api/v1/projects/{id}/progress/merge":         "a merged pull request finishes its task",
	"POST /api/v1/projects/{id}/progress/rally/discard": "drops the draft rally, which is a task",

	// Reports of what happened elsewhere.
	"POST /hooks/github":                       "signed report",
	"POST /hooks/flux":                         "signed report",
	"POST /hooks/catalog":                      "signed report",
	"POST /hooks/ci":                           "signed report",
	"POST /hooks/pipeline":                     "signed report",
	"POST /hooks/cms":                          "signed report",
	"POST /api/v1/artifact-reports":            "the prober's report",
	"POST /api/v1/projects/{id}/session-usage": "telemetry",
	"POST /otlp/v1/logs":                       "telemetry",

	// Nothing of the project changes.
	"POST /api/v1/home/reviewed":            "a person's own reading mark",
	"POST /api/v1/projects/{id}/preview":    "shows a text that nobody has saved",
	"POST /mcp":                             "calls the routes below",
	"POST /auth/oidc/token":                 "sign-in",
	"POST /auth/cli/token":                  "sign-in",
	"POST /oauth/consent":                   "sign-in",
	"POST /oauth/token":                     "sign-in",
	"POST /api/v1/locks/{kind}/{id}":        "an editor's lock; the save it is for is refused",
	"PUT /api/v1/locks/{kind}/{id}":         "an editor's lock; the save it is for is refused",
	"DELETE /api/v1/locks/{kind}/{id}":      "an editor's lock; the save it is for is refused",
	"POST /api/v1/locks/{kind}/{id}/unlock": "an editor's lock; the save it is for is refused",
	"POST /api/v1/tasks/{id}/tokens":        "a credential; the writes it is for are refused",
	"POST /api/v1/blobs":                    "a file no project holds yet",

	// Not about one project.
	"POST /api/v1/projects":                      "a new project",
	"POST /api/v1/actors":                        "people",
	"POST /api/v1/actors/{id}/tokens":            "people",
	"DELETE /api/v1/tokens":                      "people",
	"POST /api/v1/skills/recommend":              "a question",
	"POST /api/v1/skills/sync":                   "the skill registry",
	"POST /api/v1/blobs/gc":                      "server upkeep",
	"POST /api/v1/event-subscribers/{name}/seek": "server upkeep",
	"POST /api/v1/reconcile":                     "server upkeep",
	"POST /api/v1/derive":                        "server upkeep",
	"POST /api/v1/docs/covers/resolve":           "server upkeep",
	"POST /api/v1/tasks/claim-next":              "passes over closed projects, see TestClosedProjectIsPassedOver",

	// An idea has its own end, which intake keeps.
	"POST /api/v1/ideas":                   "an idea",
	"PATCH /api/v1/ideas/{id}":             "an idea",
	"POST /api/v1/ideas/{id}/share":        "an idea",
	"DELETE /api/v1/ideas/{id}":            "an idea",
	"POST /api/v1/ideas/{id}/litmus-tests": "an idea",
	"PUT /api/v1/ideas/{id}/pre-research":  "an idea",
	"POST /api/v1/ideas/{id}/sources":      "an idea",
	"POST /api/v1/intake/{id}/selection":   "an idea",
	"POST /api/v1/intake/{id}/gate1":       "an idea",
	"POST /api/v1/intake/{id}/gate2":       "an idea",
	"PUT /api/v1/intake/{id}/proposal":     "an idea",
	"POST /api/v1/intake/{id}/park":        "an idea",
	"POST /api/v1/intake/{id}/close":       "an idea",
}

// fromBrowser are the API routes whose answer is a person's own, so that they
// take a signed-in browser and no token.
var fromBrowser = map[string]bool{
	"POST /api/v1/approvals/{id}/note":                  true,
	"POST /api/v1/projects/{id}/lead-handoff/accept":    true,
	"POST /api/v1/projects/{id}/lead-handoff/authorize": true,
	"POST /api/v1/projects/{id}/progress/accept":        true,
	"POST /api/v1/projects/{id}/progress/plan":          true,
	"POST /api/v1/projects/{id}/progress/rally/add":     true,
	"POST /api/v1/projects/{id}/progress/rally/confirm": true,
	"POST /api/v1/projects/{id}/tasks/publish":          true,
}

// furnished is an investigation that holds one of everything.
type furnished struct {
	*investigation
	session                         string // a signed-in person's browser
	open, other, done, draft        string // tasks
	spec, second, plan              model.Doc
	rule, secondRule                string
	review, thread, remark          int64
	milestone, deliverable, article string
	document, invitation            string
	hash                            string
	approval                        int64
	question                        int64 // whether an approval still holds, open at the close
}

func (f *furnished) send(status int, method, path string, body, out any) {
	f.t.Helper()
	rr := doReq(f.t, f.h, method, path, f.alice, body)
	if rr.Code != status {
		f.t.Fatalf("%s %s = %d, want %d: %s", method, path, rr.Code, status, rr.Body.String())
	}
	if out != nil {
		decodeInto(f.t, rr, out)
	}
}

// furnish builds the investigation and everything in it, through the API.
func furnish(t *testing.T) *furnished {
	t.Helper()
	st, h, iss := newOIDCServer(t, api.Config{BlobStoreForTest: blobstore.NewFake()})
	if err := st.CreateActor(t.Context(), "alice", "human", "Alice", true); err != nil {
		t.Fatal(err)
	}
	alice, err := st.CreateToken(t.Context(), "alice", "test token", nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &furnished{investigation: buildInvestigation(t, st, h, nil, alice)}
	f.session = sessionFor(t, h, iss, map[string]any{"preferred_username": "mia", "name": "Mia",
		"groups": []string{"user", "editor"}, "githubUsername": "mia"})

	task := func(title string, more map[string]any) string {
		body := map[string]any{"project": "proj", "title": title, "priority": "medium", "kind": "feature", "body": "- [ ] ask\n"}
		for k, x := range more {
			body[k] = x
		}
		return createTaskViaAPI(t, h, alice, body)["id"].(string)
	}
	f.open, f.other = task("Call the waterworks", nil), task("Draw the map", nil)
	f.done, f.draft = task("Read the permit", nil), task("Ask the lawyer", map[string]any{"draft": true})
	f.send(http.StatusOK, "POST", "/api/v1/tasks/"+f.done+"/abandon", nil, nil)
	f.send(http.StatusCreated, "POST", "/api/v1/tasks/"+f.open+"/decisions",
		model.DecisionInput{Key: "well", Question: "Which well first?", ResponseType: "freetext"}, nil)

	f.send(http.StatusCreated, "POST", "/api/v1/docs", model.CreateDocInput{Project: "proj", Kind: "spec", Number: 1, Slug: "001-water", Body: reviewSpecBody}, &f.spec)
	f.send(http.StatusCreated, "POST", "/api/v1/docs", model.CreateDocInput{Project: "proj", Kind: "spec", Number: 2, Slug: "002-wells", Body: reviewSpecBody}, &f.second)
	f.send(http.StatusCreated, "POST", "/api/v1/docs", model.CreateDocInput{Project: "proj", Kind: "plan", Slug: "water-plan", Body: "---\nstatus: draft\n---\n# The plan\n\n## 1. Do it {#sec-1}\n\nWork.\n"}, &f.plan)
	rule := func(heading string) string {
		var r struct {
			Ref string `json:"ref"`
		}
		f.send(http.StatusCreated, "POST", "/api/v1/rules", model.AddRuleInput{Project: "proj", Heading: model.Markdown(heading), Body: "Say so."}, &r)
		return r.Ref
	}
	f.rule, f.secondRule = rule("Name every source"), rule("Date every figure")
	f.send(http.StatusOK, "POST", docPath(f.spec.ID, "/reviewers"), model.SetDocReviewersInput{Reviewers: []string{"dag"}}, nil)
	var rev model.Review
	f.send(http.StatusCreated, "POST", "/api/v1/reviews", model.OpenReviewInput{Doc: f.spec.ID}, &rev)
	var th model.ReviewThread
	f.send(http.StatusCreated, "POST", fmt.Sprintf("/api/v1/reviews/%d/threads", rev.ID), f.note(), &th)
	f.review, f.thread = rev.ID, th.ID
	f.send(http.StatusCreated, "POST", docPath(f.spec.ID, "/threads"), f.note(), &th)
	f.remark = th.ID

	var m model.Milestone
	f.send(http.StatusCreated, "POST", "/api/v1/projects/proj/milestones", model.CreateMilestoneInput{Title: "Fieldwork"}, &m)
	f.milestone = m.ID
	f.deliverable = createDeliverableNamed(t, h, alice, "proj", "Map of the wells")
	f.article = f.pieces[pieceReport]
	var pd model.ProjectDocument
	f.send(http.StatusCreated, "POST", "/api/v1/projects/proj/documents",
		model.CreateProjectDocumentInput{Name: "Permit", Category: "sources", Type: "pdf", Status: "draft", Source: "manual", URL: "https://example.org/permit"}, &pd)
	f.document = fmt.Sprint(pd.ID)
	var inv struct {
		ID any `json:"id"`
	}
	f.send(http.StatusCreated, "POST", "/api/v1/projects/proj/invitations", model.InviteCrewInput{DisplayName: "Eva"}, &inv)
	f.invitation = fmt.Sprint(inv.ID)
	f.send(http.StatusCreated, "POST", "/api/v1/projects/proj/repos", model.AddRepoInput{Repo: "acme/water"}, nil)

	f.hash = uploadedHash(t, h, alice, []byte("a letter"))
	f.send(http.StatusOK, "POST", "/api/v1/tasks/"+f.open+"/blobs", model.AttachBlobInput{Hash: f.hash, Filename: "letter.txt"}, nil)

	f.want(http.StatusOK, "POST", "/stage", f.tokens["lena"], model.EnterStageInput{Stage: "research", Notes: "They go on."})
	for i, name := range []string{pieceDataset, pieceAnalysis} {
		rr := doReq(t, h, "POST", "/api/v1/deliverables/"+f.pieces[name]+"/versions", f.tokens["mia"], model.SubmitVersionInput{Ref: commit(i + 1)})
		if rr.Code != http.StatusCreated {
			t.Fatalf("submit %s = %d: %s", name, rr.Code, rr.Body.String())
		}
	}
	var asked model.ApprovalListResponse
	f.send(http.StatusOK, "GET", "/api/v1/approvals?state=awaiting&entity_kind=deliverable&entity_id="+f.pieces[pieceAnalysis], nil, &asked)
	f.approval = asked.Approvals[0].ID
	f.exec("a-question", func(tx *sql.Tx, _ int64) error {
		return tx.QueryRow(`INSERT INTO approvals (entity_kind, entity_id, subject_revision, review_kind, state, created_at)
			VALUES ('deliverable', $1, $2, 'impact', 'awaiting', now()) RETURNING id`,
			f.pieces[pieceAnalysis], store.ImpactRevision("v1", f.pieces[pieceDataset], "v2")).Scan(&f.question)
	})
	f.tokens["peer"] = humanToken(t, st, "peer", "peer", []string{"user", "peer"})
	f.send(http.StatusCreated, "POST", "/api/v1/tasks/"+f.open+"/edges", model.EdgeInput{To: &f.other, Type: "blocks"}, nil)
	if rr := f.click("POST", "/api/v1/projects/proj/progress/rally/add", model.ProgressRallyAddInput{Doc: f.spec.ID}); rr.Code != http.StatusOK {
		t.Fatalf("add to the rally = %d: %s", rr.Code, rr.Body.String())
	}
	return f
}

// note is a comment on the spec's first rule.
func (f *furnished) note() model.OpenThreadInput {
	i := strings.Index(string(f.spec.Body), "First rule")
	return model.OpenThreadInput{Intent: "question", Body: "why?",
		Anchor: model.ReviewAnchor{Doc: f.spec.ID, Version: f.spec.Version, ByteStart: i, ByteEnd: i + 10, Quote: "First rule"}}
}

// probe is one attempt to change the project.
type probe struct {
	path string
	body any
}

// probes is an attempt on every route that can change the project, by route.
func (f *furnished) probes() map[string][]probe {
	str := func(s string) *string { return &s }
	yes := true
	text := model.Markdown("New words.")
	task, spec, rule := "/api/v1/tasks/"+f.open, docPath(f.spec.ID, ""), "/api/v1/rules/"+f.rule
	review := fmt.Sprintf("/api/v1/reviews/%d", f.review)
	thread, remark := fmt.Sprintf("%s/threads/%d", review, f.thread), fmt.Sprintf("/api/v1/threads/%d", f.remark)
	edge := model.EdgeInput{To: str(f.other), Type: "blocks"}
	docEdge := model.DocEdgeInput{Type: "references", To: "WL-PLAN-1"}
	document := "/api/v1/documents/" + f.document
	return map[string][]probe{
		"POST /api/v1/tasks":                     {{"/api/v1/tasks", map[string]any{"project": "proj", "title": "One more", "priority": "medium", "kind": "feature"}}},
		"PATCH /api/v1/tasks/{id}":               {{task, model.EditTaskInput{Title: &text}}, {task, model.EditTaskInput{Priority: str("high")}}, {task, model.EditTaskInput{Due: str("2027-02-01")}}, {task, model.EditTaskInput{HumanOnly: &yes}}, {"/api/v1/tasks/" + f.draft, model.EditTaskInput{State: str("ready")}}},
		"PUT /api/v1/tasks/{id}/skills":          {{task + "/skills", model.SetSkillsInput{Skills: []string{"writing"}}}},
		"POST /api/v1/tasks/{id}/reviewers":      {{task + "/reviewers", model.SetTaskReviewersInput{Reviewers: []string{"dag"}}}},
		"POST /api/v1/tasks/{id}/checklist":      {{task + "/checklist", map[string]any{"ordinal": 1, "checked": true}}},
		"POST /api/v1/tasks/{id}/edges":          {{task + "/edges", edge}, {"/api/v1/tasks/IN-2/edges", edge}},
		"DELETE /api/v1/tasks/{id}/edges":        {{task + "/edges", edge}},
		"POST /api/v1/tasks/{id}/governed-by":    {{task + "/governed-by", model.GovernInput{Rule: f.rule}}},
		"DELETE /api/v1/tasks/{id}/governed-by":  {{task + "/governed-by", model.GovernInput{Rule: f.rule}}},
		"POST /api/v1/tasks/{id}/decompose":      {{task + "/decompose", model.DecomposeInput{Into: []string{"Find the number", "Ring them"}}}},
		"POST /api/v1/tasks/{id}/state":          {{"/api/v1/tasks/" + f.done + "/state", model.SetTaskStateInput{State: "merged"}}},
		"POST /api/v1/tasks/{id}/escalate":       {{task + "/escalate", model.EscalateTaskInput{To: "spec", Doc: "WL-SPEC-1", Reason: "too big"}}},
		"POST /api/v1/tasks/{id}/gap":            {{task + "/gap", model.GapTaskInput{Doc: "WL-SPEC-1", Anchor: "sec-1", Reason: "silent"}}},
		"POST /api/v1/tasks/{id}/fix":            {{task + "/fix", model.FixTaskInput{Phase: "started", Tier: "spec", Doc: "WL-SPEC-1"}}},
		"POST /api/v1/tasks/{id}/reopen":         {{"/api/v1/tasks/" + f.done + "/reopen", nil}},
		"DELETE /api/v1/tasks/{id}":              {{task, model.DeleteInput{Justification: "gone"}}, {"/api/v1/tasks/" + f.done, model.DeleteInput{Justification: "gone"}}},
		"POST /api/v1/tasks/{id}/undelete":       {{task + "/undelete", nil}},
		"POST /api/v1/work/replan":               {{"/api/v1/work/replan", model.ReplanInput{Project: "proj", Plan: "WL-PLAN-1", Worktree: "host:/wt"}}},
		"POST /api/v1/tasks/{id}/claim":          {{task + "/claim", model.ClaimInput{Worktree: "host:/wt"}}},
		"POST /api/v1/tasks/{id}/start":          {{task + "/start", nil}},
		"POST /api/v1/tasks/{id}/stop":           {{task + "/stop", nil}},
		"POST /api/v1/tasks/{id}/assign":         {{task + "/assign", model.AssignInput{Assignee: "dag"}}},
		"POST /api/v1/tasks/{id}/unassign":       {{task + "/unassign", nil}},
		"POST /api/v1/tasks/{id}/instructions":   {{task + "/instructions", model.InstructionInput{Body: "hurry"}}},
		"POST /api/v1/tasks/{id}/blobs":          {{task + "/blobs", model.AttachBlobInput{Hash: f.hash, Filename: "again.txt"}}},
		"DELETE /api/v1/tasks/{id}/blobs/{hash}": {{task + "/blobs/" + f.hash, nil}},
		"POST /api/v1/tasks/{id}/decisions":      {{task + "/decisions", model.DecisionInput{Key: "pump", Question: "Which pump?", ResponseType: "freetext"}}},
		"PATCH /api/v1/tasks/{id}/decisions/{key}": {{task + "/decisions/well", model.DecisionInput{Question: "Which well last?"}},
			// Out of an idea still in another project, into the closed one.
			{"/api/v1/tasks/IN-2/decisions/budget", model.DecisionInput{Task: f.open}}},
		"POST /api/v1/tasks/{id}/decisions/{key}/decide": {{task + "/decisions/well/decide", model.DecisionAnswer{Freetext: "the north one"}}},

		"POST /api/v1/docs":                       {{"/api/v1/docs", model.CreateDocInput{Project: "proj", Kind: "spec", Number: 9, Slug: "009-late", Body: reviewSpecBody}}},
		"PUT /api/v1/docs/{id}/body":              {{spec + "/body", model.UpdateDocBodyInput{Body: reviewSpecBody + "\nMore.\n"}}},
		"POST /api/v1/docs/{id}/patch":            {{spec + "/patch", model.PatchDocInput{Body: reviewSpecBody + "\nMore.\n"}}},
		"PUT /api/v1/docs/{id}/edges":             {{spec + "/edges", model.ReplaceDocEdgesInput{Edges: []model.DocEdgeInput{docEdge}}}},
		"POST /api/v1/docs/{id}/edges":            {{spec + "/edges", docEdge}},
		"DELETE /api/v1/docs/{id}/edges":          {{spec + "/edges", docEdge}},
		"POST /api/v1/docs/{id}/rules":            {{spec + "/rules", model.ArrangeRuleInput{Rule: f.rule}}},
		"POST /api/v1/docs/{id}/rules/accept":     {{spec + "/rules/accept", model.AcceptDocRulesInput{Rules: []model.AcceptDocRule{{Rule: f.rule, Version: 1}}}}},
		"DELETE /api/v1/docs/{id}/rules/{rule}":   {{spec + "/rules/" + f.rule, nil}},
		"PATCH /api/v1/docs/{id}":                 {{spec, model.DocColumnsInput{Title: &text}}},
		"POST /api/v1/docs/{id}/submit":           {{spec + "/submit", nil}},
		"POST /api/v1/docs/{id}/accept":           {{spec + "/accept", nil}},
		"POST /api/v1/docs/{id}/revise":           {{spec + "/revise", nil}},
		"POST /api/v1/docs/{id}/withdraw":         {{spec + "/withdraw", model.WithdrawDocInput{Justification: "old"}}},
		"POST /api/v1/docs/{id}/owner":            {{spec + "/owner", model.TransferDocOwnerInput{Owner: "lena"}}},
		"POST /api/v1/docs/{id}/notes":            {{spec + "/notes", model.AddDocNoteInput{Anchor: "sec-1", Body: "Note."}}},
		"POST /api/v1/docs/{id}/reviewers":        {{spec + "/reviewers", model.SetDocReviewersInput{Reviewers: []string{"dag"}}}},
		"POST /api/v1/docs/{id}/request-approval": {{spec + "/request-approval", nil}},
		"PUT /api/v1/docs/{id}/revision":          {{spec + "/revision", model.UpdateDocBodyInput{Body: reviewSpecBody + "\nMore.\n"}}},
		"DELETE /api/v1/docs/{id}/revision":       {{spec + "/revision", nil}},
		"POST /api/v1/docs/{id}/revision/accept":  {{spec + "/revision/accept", nil}},
		"DELETE /api/v1/docs/{id}":                {{spec, model.DeleteInput{Justification: "gone"}}},
		"POST /api/v1/docs/{id}/undelete":         {{spec + "/undelete", nil}},

		"POST /api/v1/rules":              {{"/api/v1/rules", model.AddRuleInput{Project: "proj", Heading: "Late", Body: "Late."}}},
		"POST /api/v1/rules/{id}/accept":  {{rule + "/accept", model.AcceptRuleInput{}}},
		"PUT /api/v1/rules/{id}":          {{rule, model.EditRuleInput{Heading: "Name them", Body: "All."}}, {"/api/v1/rules/IN-REQ-1", model.EditRuleInput{Heading: "Ask them", Body: "All."}}},
		"PATCH /api/v1/rules/{id}":        {{rule, model.RuleMetaInput{Kind: str("invariant")}}, {"/api/v1/rules/IN-REQ-1", model.RuleMetaInput{Kind: str("invariant")}}},
		"POST /api/v1/rules/{id}/edges":   {{rule + "/edges", model.RuleEdgeInput{Type: "references", To: f.secondRule}}, {"/api/v1/rules/IN-REQ-1/edges", model.RuleEdgeInput{Type: "references", To: f.secondRule}}},
		"DELETE /api/v1/rules/{id}/edges": {{rule + "/edges", model.RuleEdgeInput{Type: "references", To: f.secondRule}}},
		"POST /api/v1/projects/{id}/rules/supersede": {{"/api/v1/projects/proj/rules/supersede", model.SupersedeInput{Entries: []model.SupersedeEntry{{Old: f.rule, New: []string{f.secondRule}}}}},
			{"/api/v1/projects/intake/rules/supersede", model.SupersedeInput{Entries: []model.SupersedeEntry{{Old: "IN-REQ-2", New: []string{"WL-SPEC-1#sec-1"}}}}},
			{"/api/v1/projects/intake/rules/supersede", model.SupersedeInput{Entries: []model.SupersedeEntry{{Old: "IN-REQ-1", New: []string{"IN-REQ-2"}}}}}},
		"POST /api/v1/projects/{id}/refs/derive": {{"/api/v1/projects/proj/refs/derive", model.RefDeriveParams{Kind: "task", All: true}}},
		"POST /api/v1/refs/rename": {{"/api/v1/refs/rename", model.RefRenameInput{From: f.open, To: "WL-900"}},
			{"/api/v1/refs/rename", model.RefRenameInput{From: "WL-SPEC-1", To: "WL-SPEC-90"}},
			{"/api/v1/refs/rename", model.RefRenameInput{From: f.milestone, To: "WL-MILE-90"}},
			{"/api/v1/refs/rename", model.RefRenameInput{From: f.deliverable, To: "WL-DEL-90"}},
			// Out of the project, and into it.
			{"/api/v1/refs/rename", model.RefRenameInput{From: f.open, Project: "IN"}},
			{"/api/v1/refs/rename", model.RefRenameInput{From: "IN-2", Project: "WL"}},
			{"/api/v1/refs/rename", model.RefRenameInput{From: "IN-3", Project: "IN"}}},

		"POST /api/v1/reviews":                             {{"/api/v1/reviews", model.OpenReviewInput{Doc: f.plan.ID}}, {"/api/v1/reviews", model.OpenReviewInput{Task: f.open, BaseRef: "main", AllowReady: true}}},
		"POST /api/v1/reviews/{id}/threads":                {{review + "/threads", f.note()}},
		"POST /api/v1/reviews/{id}/threads/{tid}/messages": {{thread + "/messages", model.ThreadReplyInput{Body: "because"}}},
		"POST /api/v1/reviews/{id}/threads/{tid}/resolve":  {{thread + "/resolve", nil}},
		"POST /api/v1/docs/{id}/threads":                   {{spec + "/threads", f.note()}},
		"POST /api/v1/threads/{tid}/messages":              {{remark + "/messages", model.ThreadReplyInput{Body: "because"}}},
		"POST /api/v1/threads/{tid}/resolve":               {{remark + "/resolve", nil}},
		"POST /api/v1/reviews/{id}/rounds":                 {{review + "/rounds", model.ReviewRoundInput{Verdict: "comment", OverallNote: "Good."}}},
		"PUT /api/v1/reviews/{id}/guide":                   {{review + "/guide", model.GuideProposal{Overview: "Read it."}}},

		"POST /api/v1/approvals":                   {{"/api/v1/approvals", model.RequireApprovalInput{EntityKind: "deliverable", EntityID: f.deliverable, Actor: "dag", Revision: "v1"}}, {"/api/v1/approvals", model.RequireApprovalInput{EntityKind: "doc", EntityID: fmt.Sprintf("doc:%d", f.spec.ID), Actor: "dag"}}},
		"POST /api/v1/approvals/{id}/decide":       {{decidePath(f.approval), model.DecideApprovalInput{Verdict: "approve", Revision: "v1"}}, {decidePath(f.question), model.DecideApprovalInput{Verdict: "approve"}}},
		"POST /api/v1/approvals/{id}/note":         {{fmt.Sprintf("/api/v1/approvals/%d/note", f.approval), model.ApprovalNoteInput{Note: "Still fine."}}, {fmt.Sprintf("/api/v1/approvals/%d/note", f.question), model.ApprovalNoteInput{Note: "Still fine."}}},
		"POST /api/v1/approvals/{id}/withdraw":     {{withdrawPath(f.approval), model.WithdrawApprovalInput{Reason: "gone"}}},
		"POST /api/v1/projects/{id}/deliverables":  {{"/api/v1/projects/proj/deliverables", model.CreateDeliverableInput{Name: "Late piece"}}},
		"PATCH /api/v1/deliverables/{id}":          {{"/api/v1/deliverables/" + f.deliverable, map[string]any{"milestone": f.milestone}}},
		"POST /api/v1/deliverables/{id}/report":    {{"/api/v1/deliverables/" + f.deliverable + "/report", model.ReportDeliverableInput{State: "published"}}},
		"POST /api/v1/deliverables/{id}/versions":  {{"/api/v1/deliverables/" + f.pieces[pieceAnalysis] + "/versions", model.SubmitVersionInput{Ref: commit(9)}}},
		"POST /api/v1/projects/{id}/milestones":    {{"/api/v1/projects/proj/milestones", model.CreateMilestoneInput{Title: "Late"}}},
		"DELETE /api/v1/milestones/{id}":           {{"/api/v1/milestones/" + f.milestone, nil}},
		"POST /api/v1/references":                  {{"/api/v1/references", map[string]any{"from_kind": "milestone", "from": f.milestone, "to_kind": "deliverable", "to": f.deliverable, "rel": "depends_on"}}},
		"POST /api/v1/projects/{id}/documents":     {{"/api/v1/projects/proj/documents", model.CreateProjectDocumentInput{Name: "Late letter", Category: "sources", Type: "pdf", Status: "draft", Source: "manual", URL: "https://example.org/late"}}},
		"PATCH /api/v1/documents/{id}":             {{document, model.PatchProjectDocumentInput{Name: str("The permit")}}},
		"DELETE /api/v1/documents/{id}":            {{document, nil}},
		"POST /api/v1/projects/{id}/stage":         {{"/api/v1/projects/proj/stage", model.EnterStageInput{Stage: "report", Notes: "on"}}},
		"POST /api/v1/projects/{id}/close":         {{"/api/v1/projects/proj/close", model.CloseProjectInput{Notes: "again"}}},
		"POST /api/v1/projects/{id}/approval-flow": {{"/api/v1/projects/proj/approval-flow", model.ApplyApprovalFlowInput{Name: "story"}}},
		"PATCH /api/v1/projects/{id}": {{"/api/v1/projects/proj", map[string]any{"focus": []string{"security"}}},
			{"/api/v1/projects/proj", map[string]any{"decision_title": "Print it?"}}},
		"PATCH /api/v1/projects/{id}/settings": {{"/api/v1/projects/proj/settings", map[string]any{"plan_tokens_soft": 600}}},
		"POST /api/v1/projects/{id}/repos":     {{"/api/v1/projects/proj/repos", model.AddRepoInput{Repo: "acme/late"}}},
		"PATCH /api/v1/repos/{owner}/{name}":   {{"/api/v1/repos/acme/water", model.SetRepoDoneStateInput{DoneState: "released"}}},
		"DELETE /api/v1/repos/{owner}/{name}":  {{"/api/v1/repos/acme/water", nil}},

		"POST /api/v1/projects/{id}/participants":           {{"/api/v1/projects/proj/participants", model.AddCrewMemberInput{Actor: "alice"}}},
		"DELETE /api/v1/projects/{id}/participants/{actor}": {{"/api/v1/projects/proj/participants/dag", nil}},
		"POST /api/v1/projects/{id}/invitations":            {{"/api/v1/projects/proj/invitations", model.InviteCrewInput{DisplayName: "Late guest"}}},
		"POST /api/v1/projects/{id}/invitations/{inv}/link": {{"/api/v1/projects/proj/invitations/" + f.invitation + "/link", model.LinkInvitationInput{Actor: "alice"}}},
		"DELETE /api/v1/projects/{id}/invitations/{inv}":    {{"/api/v1/projects/proj/invitations/" + f.invitation, nil}},
		"POST /api/v1/projects/{id}/lead-handoff":           {{"/api/v1/projects/proj/lead-handoff", model.RequestLeadHandoffInput{To: "dag"}}},
		"POST /api/v1/projects/{id}/lead-handoff/accept":    {{"/api/v1/projects/proj/lead-handoff/accept", model.LeadHandoffStepInput{Handoff: 1}}},
		"POST /api/v1/projects/{id}/lead-handoff/authorize": {{"/api/v1/projects/proj/lead-handoff/authorize", model.LeadHandoffStepInput{Handoff: 1}}},
		"DELETE /api/v1/projects/{id}/lead-handoff":         {{"/api/v1/projects/proj/lead-handoff", nil}},

		"POST /api/v1/projects/{id}/tasks/publish":          {{"/api/v1/projects/proj/tasks/publish", map[string]any{"task": f.draft}}},
		"POST /api/v1/projects/{id}/progress/accept":        {{"/api/v1/projects/proj/progress/accept", model.ProgressAcceptInput{Doc: f.second.ID}}},
		"POST /api/v1/projects/{id}/progress/plan":          {{"/api/v1/projects/proj/progress/plan", model.ProgressPlanInput{Doc: f.second.ID}}},
		"POST /api/v1/projects/{id}/progress/rally/add":     {{"/api/v1/projects/proj/progress/rally/add", model.ProgressRallyAddInput{Doc: f.spec.ID}}},
		"POST /api/v1/projects/{id}/progress/rally/confirm": {{"/api/v1/projects/proj/progress/rally/confirm", map[string]any{}}},
	}
}

// try sends one probe the way its route is used: the API as alice, who is an
// administrator, and the cockpit from mia's browser.
func (f *furnished) try(route string, p probe) *httptest.ResponseRecorder {
	f.t.Helper()
	method, _, _ := strings.Cut(route, " ")
	if fromBrowser[route] {
		return f.click(method, p.path, p.body)
	}
	who := f.alice
	if strings.HasSuffix(route, "/decide") && strings.Contains(route, "approvals") {
		who = f.tokens["peer"] // whose sign-off it is
	}
	return doReq(f.t, f.h, method, p.path, who, p.body)
}

func (f *furnished) json(body any) string {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(raw)
}

// click sends an API request from mia's browser.
func (f *furnished) click(method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	return webReq(f.t, f.h, f.session, method, path, body)
}

// webReq sends an API request the way the web app does: signed by a browser
// session, with the headers a write needs (WL-REQ-1770).
func webReq(t *testing.T, h http.Handler, session, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	for k, v := range map[string]string{"Content-Type": "application/json", "X-Requested-With": "lode-web",
		"Sec-Fetch-Site": "same-origin", "Cookie": "wl_session=" + session} {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestClosedProjectRefusesEveryWrite(t *testing.T) {
	t.Parallel()
	f := furnish(t)
	createTaskViaAPI(t, f.h, f.alice, map[string]any{"project": "intake", "title": "Another", "priority": "medium", "kind": "feature"})
	f.send(http.StatusCreated, "POST", "/api/v1/tasks/IN-2/decisions", model.DecisionInput{Key: "budget", Question: "How much?", ResponseType: "freetext"}, nil)
	f.exec("stale-plan", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE docs SET status = 'stale' WHERE id = $1`, f.plan.ID)
		return err
	})
	// A task and a rule that joined the project keep their old refs.
	f.send(http.StatusCreated, "POST", "/api/v1/rules", model.AddRuleInput{Project: "intake", Heading: "Ask twice", Body: "Ask."}, nil)
	f.send(http.StatusOK, "POST", "/api/v1/refs/rename", model.RefRenameInput{From: "IN-REQ-1", Project: "WL"}, nil)
	f.send(http.StatusCreated, "POST", "/api/v1/rules", model.AddRuleInput{Project: "intake", Heading: "Ask once", Body: "Ask."}, nil)
	createTaskViaAPI(t, f.h, f.alice, map[string]any{"project": "intake", "title": "Moved in", "priority": "medium", "kind": "feature"})
	f.send(http.StatusOK, "POST", "/api/v1/refs/rename", model.RefRenameInput{From: "IN-3", Project: "WL"}, nil)
	f.shut()
	before := f.one(`SELECT count(*) || ' events, ' || (SELECT count(*) FROM tasks) || ' tasks' FROM events`)

	probes := f.probes()
	for _, route := range api.WriteRoutesForTest() {
		tries, why := probes[route], staysOpen[route]
		if (len(tries) == 0) == (why == "") {
			t.Errorf("%s: say in this test whether a closed project refuses it, once", route)
			continue
		}
		for _, p := range tries {
			rr := f.try(route, p)
			if route == "POST /api/v1/projects/{id}/refs/derive" {
				// It answers per text, and must refuse every one of them.
				if n := strings.Count(rr.Body.String(), `"ref":`); n == 0 || strings.Count(rr.Body.String(), closedSays) != n {
					t.Errorf("%s = %d: %s", route, rr.Code, rr.Body.String())
				}
				continue
			}
			if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), closedSays) {
				t.Errorf("%s %+v = %d: %.300s", route, p, rr.Code, rr.Body.String())
			}
		}
	}
	if after := f.one(`SELECT count(*) || ' events, ' || (SELECT count(*) FROM tasks) || ' tasks' FROM events`); after != before {
		t.Errorf("the refusals left something behind: %s, then %s", before, after)
	}
}

// TestOpenTasksEndAfterTheClose: what was open at the close can still be
// finished or dropped, once, and in no other way changed. Ending it is what
// takes it off somebody's desk.
func TestOpenTasksEndAfterTheClose(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	try := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return doReq(t, v.h, method, "/api/v1/tasks/"+path, v.alice, body)
	}
	finish, drop, merge, held := v.task("Call the waterworks"), v.task("Draw the map"), v.task("Fix the chart"), v.task("Read the permit")
	started, landed := v.task("Write to the mayor"), v.task("Fix the map")
	if rr := v.do("POST", "/repos", v.alice, model.AddRepoInput{Repo: "acme/water"}); rr.Code != http.StatusCreated {
		t.Fatalf("add a repo = %d: %s", rr.Code, rr.Body)
	}
	for _, id := range []string{finish, merge, held, landed} {
		if rr := try("POST", id+"/claim", model.ClaimInput{Worktree: "host:/" + id}); rr.Code != http.StatusOK {
			t.Fatalf("claim %s = %d: %s", id, rr.Code, rr.Body)
		}
	}
	if rr := doReq(t, v.h, "POST", "/api/v1/tasks/"+started+"/start", v.tokens["lena"], nil); rr.Code != http.StatusOK {
		t.Fatalf("start = %d: %s", rr.Code, rr.Body)
	}
	v.shut()

	for _, act := range []struct {
		name, path string
		body       any
	}{
		{"keep a claim", held + "/renew", model.RenewInput{TTLSeconds: 600}},
		{"let go of a claim", held + "/release", nil},
		{"drop a released task", held + "/abandon", nil},
		{"finish a claimed task", finish + "/complete", model.CompleteTaskInput{Message: "They confirmed it."}},
		{"drop a task nobody started", drop + "/abandon", nil},
		{"record a merge", merge + "/state", model.SetTaskStateInput{State: "merged"}},
		{"finish a started task", started + "/complete", nil},
	} {
		if rr := try("POST", act.path, act.body); rr.Code/100 != 2 {
			t.Errorf("%s = %d: %s", act.name, rr.Code, rr.Body)
		}
	}
	if rr := doReq(t, v.h, "POST", "/api/v1/merges", v.alice,
		model.MergeReportRequest{Repo: "acme/water", SHA: commit(1), Tasks: []string{landed}}); rr.Code != http.StatusOK {
		t.Errorf("report a merge = %d: %s", rr.Code, rr.Body)
	}
	for _, id := range []string{finish, drop, merge, held, started, landed} {
		for _, path := range []string{"/abandon", "/complete", "/reopen", "/claim"} {
			rr := try("POST", id+path, map[string]any{"worktree": "host:/again"})
			if path == "/complete" || path == "/abandon" {
				rr = try("POST", id+path, nil)
			}
			if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), closedSays) {
				t.Errorf("%s%s of an ended task = %d: %s", id, path, rr.Code, rr.Body)
			}
		}
	}
	if left := v.one(`SELECT count(*)::text FROM tasks WHERE project_id = 'proj' AND state NOT IN ('completed', 'abandoned', 'merged')`); left != "0" {
		t.Errorf("%s tasks are still open", left)
	}
}

// TestClosedProjectIsPassedOver: the next task to work on never comes from a
// closed project, whose tasks nobody can start.
func TestClosedProjectIsPassedOver(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	next := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return doReq(t, v.h, "POST", "/api/v1/tasks/claim-next", v.alice, body)
	}
	v.task("Call the waterworks")
	v.shut()
	if rr := next(map[string]any{"project": "proj", "worktree": "host:/a"}); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "no-ready-task") {
		t.Errorf("next in a closed project = %d: %s", rr.Code, rr.Body)
	}
	createProject(t, v.st, "other")
	want := createTaskViaAPI(t, v.h, v.alice, map[string]any{"project": "other", "title": "Fix the build", "priority": "low", "kind": "chore"})["id"].(string)
	if rr := next(map[string]any{"worktree": "host:/a"}); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), want) {
		t.Errorf("next anywhere = %d, want %s: %s", rr.Code, want, rr.Body)
	}
}

// TestWritesWaitForTheClose: an act that starts while the project is being
// closed waits for the close and is refused, whichever way it is written.
func TestWritesWaitForTheClose(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	id := v.task("Call the waterworks")
	closing, err := v.st.DBForTests().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closing.Rollback() //nolint:errcheck // committed below
	if _, err := closing.Exec(`UPDATE projects SET closed_at = now(), closed_by = 'lena' WHERE id = 'proj'`); err != nil {
		t.Fatal(err)
	}

	answers := make(chan *httptest.ResponseRecorder)
	acts := []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/tasks", map[string]any{"project": "proj", "title": "Late", "priority": "low", "kind": "chore"}},
		{"PATCH", "/api/v1/tasks/" + id, map[string]any{"title": "Call them again"}},
		{"PATCH", "/api/v1/projects/proj/settings", map[string]any{"plan_tokens_soft": 100}},
		{"POST", "/api/v1/projects/proj/milestones", model.CreateMilestoneInput{Title: "Late"}},
	}
	for _, act := range acts {
		go func() { answers <- doReq(t, v.h, act.method, act.path, v.alice, act.body) }()
	}
	select {
	case rr := <-answers:
		t.Errorf("an act did not wait for the close: %d %s", rr.Code, rr.Body)
	case <-time.After(300 * time.Millisecond):
	}
	if err := closing.Commit(); err != nil {
		t.Fatal(err)
	}
	for range acts {
		if rr := <-answers; rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), closedSays) {
			t.Errorf("an act that waited for the close = %d: %s", rr.Code, rr.Body)
		}
	}
	if got := v.one(`SELECT count(*) || ' ' || max(title) FROM tasks WHERE project_id = 'proj'`); got != "1 Call the waterworks" {
		t.Errorf("tasks after the close: %s", got)
	}
}
