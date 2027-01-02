package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/eventbus"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests cover the decision that settles the last approval of a submitted
// draft and so accepts it (WL-REQ-1659).

// lastApproval is a server with alice, who owns the documents, and the
// reviewers ada and bob.
type lastApproval struct {
	t        *testing.T
	st       *store.Store
	h, admin http.Handler
	alice    string // tokens
	ada, bob string
	projID   string
}

func newLastApproval(t *testing.T) *lastApproval {
	t.Helper()
	reg := prometheus.NewRegistry()
	st := store.OpenTestStore(t, store.WithMetrics(reg))
	token := seedActor(t, st, "alice", "human", "Alice", true)
	h, admin, err := api.NewServer(st, api.Config{WebOpen: true, Metrics: reg})
	if err != nil {
		t.Fatal(err)
	}
	return &lastApproval{t: t, st: st, h: h, admin: admin, alice: token, projID: seedProjectWithKey(t, st, "WL"),
		ada: humanToken(t, st, "ada", "adal", []string{"user"}), bob: humanToken(t, st, "bob", "bobl", []string{"user"})}
}

func (f *lastApproval) must(token, method, path string, body any) {
	f.t.Helper()
	if rr := doReq(f.t, f.h, method, path, token, body); rr.Code/100 != 2 {
		f.t.Fatalf("%s %s = %d, body %s", method, path, rr.Code, rr.Body)
	}
}

// doc creates a draft of alice's with reviewers, each with an open approval. It
// is not submitted.
func (f *lastApproval) doc(kind, slug, body string, reviewers ...string) model.Doc {
	f.t.Helper()
	d := createDocViaAPI(f.t, f.h, f.alice, model.CreateDocInput{Project: f.projID, Kind: kind, Slug: slug, Body: model.Markdown(body)})
	if len(reviewers) > 0 {
		setReviewers(f.t, f.h, f.alice, d.ID, reviewers)
		f.must(f.alice, http.MethodPost, docPath(d.ID, "/request-approval"), nil)
	}
	return d
}

func (f *lastApproval) submit(token string, d model.Doc) {
	f.t.Helper()
	f.must(token, http.MethodPost, docPath(d.ID, "/submit"), nil)
}

// openReviewTask mints the review task the doc-lifecycle subscriber mints.
func (f *lastApproval) openReviewTask(d model.Doc) string {
	f.t.Helper()
	var id string
	seedEvent(f.t, f.st, fmt.Sprintf("review-%d", d.ID), func(tx *sql.Tx, eventID int64) error {
		task, err := store.CreateTask(tx, f.st.Now(), store.TaskInput{ProjectID: f.projID, Title: "Review", Kind: "review",
			Priority: "medium", AboutDoc: d.ID, CreatedBy: "alice"}, eventID)
		if err == nil {
			id = task.ID
		}
		return err
	})
	return id
}

// lane is the newest approval of d that reviewer owes, or that names nobody.
func (f *lastApproval) lane(d model.Doc, reviewer string) model.Approval {
	f.t.Helper()
	var a *model.Approval
	err := f.st.Tx(f.t.Context(), func(tx *sql.Tx) (err error) {
		cur, err := f.st.GetDoc(f.t.Context(), d.ID)
		if err != nil {
			return err
		}
		a, err = store.ApprovalByKey(tx, "doc", store.DocEntityID(d.ID), strconv.Itoa(cur.Version), reviewer)
		return err
	})
	if err != nil {
		f.t.Fatalf("approval of %q on doc %d: %v", reviewer, d.ID, err)
	}
	return *a
}

func (f *lastApproval) decide(token string, id int64, in model.DecideApprovalInput) model.DecideApprovalResponse {
	f.t.Helper()
	if in.Note == "" {
		in.Note = "read it"
	}
	rr := doReq(f.t, f.h, http.MethodPost, fmt.Sprintf("/api/v1/approvals/%d/decide", id), token, in)
	if rr.Code != http.StatusOK {
		f.t.Fatalf("decide %d %s = %d, body %s", id, in.Verdict, rr.Code, rr.Body)
	}
	var got model.DecideApprovalResponse
	decodeInto(f.t, rr, &got)
	return got
}

func (f *lastApproval) approve(token string, id int64) model.DecideApprovalResponse {
	f.t.Helper()
	return f.decide(token, id, model.DecideApprovalInput{Verdict: "approve"})
}

func (f *lastApproval) wantStatus(d model.Doc, want string) {
	f.t.Helper()
	got, err := f.st.GetDoc(f.t.Context(), d.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	if got.Status != want {
		f.t.Errorf("%s is %s, want %s", got.FormatRef(), got.Status, want)
	}
}

// wantNotAccepted fails unless got says that the document could not be accepted,
// for a reason containing why, and the approval stands.
func (f *lastApproval) wantNotAccepted(d model.Doc, got model.DecideApprovalResponse, why string) {
	f.t.Helper()
	if got.Acceptance == nil || got.Acceptance.Accepted || !strings.Contains(got.Acceptance.Reason, why) {
		f.t.Errorf("acceptance = %+v, want it refused with %q", got.Acceptance, why)
	}
	if s := approvalState(f.t, f.st, got.ID); s != "approved" {
		f.t.Errorf("the approval is %s, want approved", s)
	}
	f.wantStatus(d, "draft")
	if n := len(f.accepts(d)); n != 0 {
		f.t.Errorf("%d acceptance events of a draft", n)
	}
}

// events are the payloads of one type by event id. It reads the table, because
// ListEvents hides what is newer than any transaction open in the cluster.
func (f *lastApproval) events(typ string) map[int64]map[string]any {
	f.t.Helper()
	out := map[int64]map[string]any{}
	err := f.st.Tx(f.t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id, payload FROM events WHERE type = $1`, typ)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var raw []byte
			var p map[string]any
			if err := rows.Scan(&id, &raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return err
			}
			out[id] = p
		}
		return rows.Err()
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// accepts are the wl:DocumentAccepted payloads about d.
func (f *lastApproval) accepts(d model.Doc) []map[string]any {
	f.t.Helper()
	var out []map[string]any
	for _, p := range f.events(eventbus.TypeDocumentAccepted) {
		if p["wl:subject"] == store.DocIRI(d) {
			out = append(out, p)
		}
	}
	return out
}

func (f *lastApproval) wantMetric(line string) {
	f.t.Helper()
	if body := doReq(f.t, f.admin, http.MethodGet, "/metrics", "", nil).Body.String(); !strings.Contains(body, line) {
		f.t.Errorf("metrics lack %s", line)
	}
}

// TestLastApprovalAcceptsAPlan: the first of two approvals accepts nothing, the
// second accepts the plan as its owner and mints its tasks.
func TestLastApprovalAcceptsAPlan(t *testing.T) {
	t.Parallel()
	f := newLastApproval(t)
	plan := f.doc("plan", "p", seenPlanBody, "ada", "bob")
	f.submit(f.alice, plan)

	if got := f.approve(f.ada, f.lane(plan, "ada").ID); got.State != "approved" || got.Acceptance != nil {
		t.Errorf("the first approval answers %+v, want nothing about the document", got)
	}
	f.wantStatus(plan, "draft")

	last := f.lane(plan, "bob")
	in := model.DecideApprovalInput{Verdict: "approve", TextSHA256: store.TextSHA256(string(plan.Body)), DecisionSHA256: last.DecisionSHA256}
	if got := f.decide(f.bob, last.ID, in); got.Acceptance == nil || *got.Acceptance != (model.DocAcceptance{Accepted: true}) {
		t.Fatalf("the last approval answers %+v, want the document accepted", got.Acceptance)
	}
	f.wantStatus(plan, "accepted")
	tasks, err := f.st.ListTasks(t.Context(), store.TaskFilter{PlanDoc: plan.ID})
	if err != nil || len(tasks) != 1 || tasks[0].CreatedBy != "alice" || tasks[0].State != "ready" {
		t.Errorf("minted = %+v, %v, want one of alice's that is ready", tasks, err)
	}

	events := f.accepts(plan)
	newest := slices.Max(slices.Collect(maps.Keys(f.events("approval.decided"))))
	if len(events) != 1 || events[0]["prov:wasAssociatedWith"] != "wlid:agent/alice" ||
		events[0]["prov:wasInformedBy"] != fmt.Sprintf("wlid:event/%d", newest) {
		t.Errorf("acceptance events = %v, want one of alice's informed by event %d", events, newest)
	}
	f.wantMetric(`worklode_doc_operations_total{op="accept",outcome="ok"} 1`)
	f.wantMetric(`worklode_doc_plan_tasks_minted_total 1`)

	// The answer got lost, so bob sends it again.
	if got := f.decide(f.bob, last.ID, in); got.Acceptance == nil || !got.Acceptance.Accepted {
		t.Errorf("the repeated decision answers %+v, want the document accepted", got.Acceptance)
	}
	if n := len(f.accepts(plan)); n != 1 {
		t.Errorf("%d acceptance events after the repeat, want 1", n)
	}
}

// TestLastApprovalTakesRuleDraftsOnlyWhenShown: a spec accepted by an approval
// takes the newer drafts of its rules along only when the approver named the
// text with those drafts in place.
func TestLastApprovalTakesRuleDraftsOnlyWhenShown(t *testing.T) {
	t.Parallel()
	for _, shown := range []string{"the drafts", "the spec alone", "nothing"} {
		t.Run(shown, func(t *testing.T) {
			t.Parallel()
			f := newLastApproval(t)
			shared := f.doc("spec", "a", ruleDocV1)
			f.must(f.alice, http.MethodPost, docPath(shared.ID, "/accept"), nil)
			spec := f.doc("spec", "b", "# B\n\nIntro.\n\n## 1. Its own {#sec-1}\n\nY.\n")
			f.must(f.alice, http.MethodPost, docPath(spec.ID, "/rules"), model.ArrangeRuleInput{Rule: "WL-REQ-1"})
			setReviewers(t, f.h, f.alice, spec.ID, []string{"ada"})
			f.must(f.alice, http.MethodPost, docPath(spec.ID, "/request-approval"), nil)
			f.submit(f.alice, spec)
			task := f.openReviewTask(spec)
			before := readDocPage(t, f.h, f.ada, "/projects/wl/spec/2")
			f.must(f.alice, http.MethodPut, "/api/v1/rules/WL-REQ-1", model.EditRuleInput{Heading: "One", Body: "A newer draft."})
			page := readDocPage(t, f.h, f.ada, "/projects/wl/spec/2")
			if page.Accept.SHA256 == before.Accept.SHA256 || page.Body != before.Body {
				t.Fatal("the draft is not one the spec does not show")
			}
			sha := map[string]string{"the drafts": page.Accept.SHA256, "the spec alone": page.Approvals[0].TextSHA256}[shown]

			got := f.decide(f.ada, f.lane(spec, "ada").ID, model.DecideApprovalInput{Verdict: "approve", TextSHA256: sha})
			var rule model.RuleDetail
			decodeInto(t, doReq(t, f.h, http.MethodGet, "/api/v1/rules/WL-REQ-1", f.alice, nil), &rule)
			if shown == "the drafts" {
				if got.Acceptance == nil || !got.Acceptance.Accepted || rule.Status != "accepted" {
					t.Errorf("acceptance = %+v with the rule %s, want both accepted", got.Acceptance, rule.Status)
				}
				f.wantStatus(spec, "accepted")
				return
			}
			f.wantNotAccepted(spec, got, "WL-REQ-1")
			if rule.Status != "draft" {
				t.Errorf("the draft nobody was shown is %s", rule.Status)
			}
			f.wantFailureOn(task, "WL-REQ-1")
		})
	}
}

// TestDecideRefusesDraftsChangedSince: the hash that covers the rule drafts goes
// stale with them, like the one of the document's own text.
func TestDecideRefusesDraftsChangedSince(t *testing.T) {
	t.Parallel()
	f := newLastApproval(t)
	shared := f.doc("spec", "a", ruleDocV1)
	f.must(f.alice, http.MethodPost, docPath(shared.ID, "/accept"), nil)
	spec := f.doc("spec", "b", "# B\n\nIntro.\n\n## 1. Its own {#sec-1}\n\nY.\n")
	f.must(f.alice, http.MethodPost, docPath(spec.ID, "/rules"), model.ArrangeRuleInput{Rule: "WL-REQ-1"})
	setReviewers(t, f.h, f.alice, spec.ID, []string{"ada"})
	f.must(f.alice, http.MethodPost, docPath(spec.ID, "/request-approval"), nil)
	f.submit(f.alice, spec)
	draft := func(text model.Markdown) {
		f.must(f.alice, http.MethodPut, "/api/v1/rules/WL-REQ-1", model.EditRuleInput{Heading: "One", Body: text})
	}
	draft("Shown.")
	page := readDocPage(t, f.h, f.ada, "/projects/wl/spec/2")
	draft("Not shown.")
	id := f.lane(spec, "ada").ID
	wantStale(t, "approve with another draft since", doReq(t, f.h, http.MethodPost, fmt.Sprintf("/api/v1/approvals/%d/decide", id), f.ada,
		model.DecideApprovalInput{Verdict: "approve", TextSHA256: page.Accept.SHA256}), "WL-SPEC-2",
		"nothing was decided, because someone changed WL-SPEC-2 after you read it")
	assertUntouched(t, f.st, id)
	f.wantStatus(spec, "draft")
}

// wantFailureOn fails unless the timeline of task has the message that the
// document was not accepted, for a reason containing why.
func (f *lastApproval) wantFailureOn(task, why string) {
	f.t.Helper()
	body := doReq(f.t, f.h, http.MethodGet, "/api/v1/tasks/"+task+"/timeline", f.alice, nil).Body.String()
	if !strings.Contains(body, "the document was not accepted") || !strings.Contains(body, why) {
		f.t.Errorf("timeline of %s = %s, want the failure naming %q", task, body, why)
	}
}

// TestApprovalStandsWhenAcceptingFails: a document that cannot be accepted stays
// draft with its approval recorded, and the review task says why.
func TestApprovalStandsWhenAcceptingFails(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ kind, body, why string }{
		"depth violation": {"spec", "# T\n\n## 1. Scope {#sec-1}\n\na\n\n### 1.1 Sub {#sec-1.1}\n\nb\n\n#### 1.1.1 Deeper {#sec-1.1.1}\n\nc\n", "sec-1.1.1"},
		"malformed plan":  {"plan", "# A plan\n\nIt declares no tasks.\n", "cannot be accepted"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLastApproval(t)
			d := f.doc(tc.kind, "d", tc.body, "ada")
			f.submit(f.alice, d)
			task := f.openReviewTask(d)
			a := f.lane(d, "ada")
			in := model.DecideApprovalInput{Verdict: "approve", DecisionSHA256: a.DecisionSHA256}
			got := f.decide(f.ada, a.ID, in)
			f.wantNotAccepted(d, got, tc.why)
			f.wantFailureOn(task, tc.why)
			if tasks, err := f.st.ListTasks(t.Context(), store.TaskFilter{PlanDoc: d.ID}); err != nil || len(tasks) != 0 {
				t.Errorf("minted %v, %v, want nothing", tasks, err)
			}
			f.wantMetric(`worklode_doc_operations_total{op="accept",outcome="error"} 1`)
			f.wantMetric(`worklode_approval_decisions_total{decision="approve",outcome="resolved"} 1`)
			f.wantNotAccepted(d, f.decide(f.ada, a.ID, in), tc.why) // sent again
		})
	}
}

// TestDecisionsThatAcceptNothing: every decision but the last approval of the
// current version of a submitted draft leaves the document as it was, and its
// answer says nothing about accepting.
func TestDecisionsThatAcceptNothing(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(f *lastApproval) (model.Doc, model.DecideApprovalResponse){
		"reject": func(f *lastApproval) (model.Doc, model.DecideApprovalResponse) {
			d := f.doc("plan", "p", seenPlanBody, "ada")
			f.submit(f.alice, d)
			return d, f.decide(f.ada, f.lane(d, "ada").ID, model.DecideApprovalInput{Verdict: "reject"})
		},
		"request changes": func(f *lastApproval) (model.Doc, model.DecideApprovalResponse) {
			d := f.doc("plan", "p", seenPlanBody, "ada")
			f.submit(f.alice, d)
			return d, f.decide(f.ada, f.lane(d, "ada").ID, model.DecideApprovalInput{Verdict: "request_changes"})
		},
		"approve after a rejection": func(f *lastApproval) (model.Doc, model.DecideApprovalResponse) {
			d := f.doc("plan", "p", seenPlanBody, "ada")
			extra := requireApproval(f.t, f.h, f.alice, model.RequireApprovalInput{EntityKind: "doc", EntityID: store.DocEntityID(d.ID)})
			f.submit(f.alice, d)
			f.decide(f.bob, extra.ID, model.DecideApprovalInput{Verdict: "reject"})
			return d, f.approve(f.ada, f.lane(d, "ada").ID)
		},
		"approve what was not submitted": func(f *lastApproval) (model.Doc, model.DecideApprovalResponse) {
			d := f.doc("plan", "p", seenPlanBody, "ada")
			return d, f.approve(f.ada, f.lane(d, "ada").ID)
		},
		"approve an older version": func(f *lastApproval) (model.Doc, model.DecideApprovalResponse) {
			d := f.doc("plan", "p", seenPlanBody, "ada")
			f.submit(f.alice, d)
			old := f.lane(d, "ada")
			f.must(f.alice, http.MethodPut, docPath(d.ID, "/body"), model.UpdateDocBodyInput{Body: model.Markdown(strings.Replace(seenPlanBody, "First.", "Second.", 1))})
			f.submit(f.alice, d)
			return d, f.approve(f.ada, old.ID)
		},
		"approve while a reviewer has no approval yet": func(f *lastApproval) (model.Doc, model.DecideApprovalResponse) {
			d := f.doc("plan", "p", seenPlanBody, "ada")
			f.submit(f.alice, d)
			setReviewers(f.t, f.h, f.alice, d.ID, []string{"ada", "bob"})
			return d, f.approve(f.ada, f.lane(d, "ada").ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLastApproval(t)
			d, got := run(f)
			if got.Acceptance != nil {
				t.Errorf("acceptance = %+v, want none", got.Acceptance)
			}
			f.wantStatus(d, "draft")
		})
	}
}

// TestLastApprovalOnAnAcceptedDocument: an approval on a document that is
// accepted already, whose revision is open, accepts neither again.
func TestLastApprovalOnAnAcceptedDocument(t *testing.T) {
	t.Parallel()
	f := newLastApproval(t)
	spec := f.doc("spec", "a", ruleDocV1)
	f.submit(f.alice, spec)
	f.must(f.alice, http.MethodPost, docPath(spec.ID, "/accept"), nil)
	f.must(f.alice, http.MethodPost, docPath(spec.ID, "/revise"), nil)
	a := requireApproval(t, f.h, f.alice, model.RequireApprovalInput{EntityKind: "doc", EntityID: store.DocEntityID(spec.ID)})
	if got := f.approve(f.ada, a.ID); got.Acceptance != nil {
		t.Errorf("acceptance = %+v, want none", got.Acceptance)
	}
	if page := readDocPage(t, f.h, f.alice, "/projects/wl/spec/1"); page.Candidate == nil || page.Version != spec.Version {
		t.Errorf("the spec is at version %d with candidate %+v, want the revision open", page.Version, page.Candidate)
	}
	if n := len(f.accepts(spec)); n != 1 {
		t.Errorf("%d acceptance events, want the owner's one", n)
	}
}

// TestSubmittedBySomebodyElse: anybody may submit a document and approve it, so
// together those do not accept it. The owner's own approval does.
func TestSubmittedBySomebodyElse(t *testing.T) {
	t.Parallel()
	f := newLastApproval(t)
	theirs := f.doc("plan", "p", seenPlanBody, "ada")
	f.submit(f.ada, theirs)
	f.wantNotAccepted(theirs, f.approve(f.ada, f.lane(theirs, "ada").ID), "its owner did not submit this version")
	f.must(f.alice, http.MethodPost, docPath(theirs.ID, "/accept"), nil)

	own := f.doc("plan", "q", seenPlanBody, "alice")
	f.submit(f.ada, own)
	if got := f.approve(f.alice, f.lane(own, "alice").ID); got.Acceptance == nil || !got.Acceptance.Accepted {
		t.Errorf("the owner's approval answers %+v, want the document accepted", got.Acceptance)
	}
}

// TestTwoLastApprovalsAtOnce: reviewers who approve at the same moment accept the
// document exactly once, also while its owner tries to accept it.
func TestTwoLastApprovalsAtOnce(t *testing.T) {
	t.Parallel()
	approveAtOnce(t, newLastApproval(t))
}

// TestTwoLastApprovalsAtOnceInAnInvestigation: recording an act in an
// investigation locks its project too, in the same order for an approval and
// for the owner's accept.
func TestTwoLastApprovalsAtOnceInAnInvestigation(t *testing.T) {
	t.Parallel()
	f := newLastApproval(t)
	if _, err := f.st.DBForTests().Exec(`UPDATE projects SET
		approval_flow = '{"flow": {"name": "story", "milestones": [{"title": "Report", "deliverables": [{"name": "Report", "stage": "report"}]}]}}'
		WHERE id = $1`, f.projID); err != nil {
		t.Fatal(err)
	}
	approveAtOnce(t, f)
}

func approveAtOnce(t *testing.T, f *lastApproval) {
	t.Helper()
	for i := range 8 {
		d := f.doc("plan", fmt.Sprintf("p%d", i), seenPlanBody, "ada", "bob")
		f.submit(f.alice, d)
		lanes := map[string]int64{f.ada: f.lane(d, "ada").ID, f.bob: f.lane(d, "bob").ID}
		var wg sync.WaitGroup
		var mu sync.Mutex
		accepted := 0
		start := make(chan struct{})
		for token, id := range lanes {
			wg.Go(func() {
				<-start
				rr := doReq(t, f.h, http.MethodPost, fmt.Sprintf("/api/v1/approvals/%d/decide", id), token, model.DecideApprovalInput{Verdict: "approve"})
				var got model.DecideApprovalResponse
				if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &got) != nil {
					t.Errorf("approve = %d, body %s", rr.Code, rr.Body)
				}
				if got.Acceptance != nil && got.Acceptance.Accepted {
					mu.Lock()
					accepted++
					mu.Unlock()
				}
			})
		}
		owner := i%2 == 1
		if owner {
			wg.Go(func() {
				<-start
				if rr := doReq(t, f.h, http.MethodPost, docPath(d.ID, "/accept"), f.alice, nil); rr.Code >= 500 {
					t.Errorf("accept = %d, body %s", rr.Code, rr.Body)
				}
			})
		}
		close(start)
		wg.Wait()
		f.wantStatus(d, "accepted")
		if n := len(f.accepts(d)); n != 1 || accepted > 1 || (!owner && accepted != 1) {
			t.Errorf("round %d: %d acceptance events, %d approvals that accepted, want one", i, n, accepted)
		}
		if tasks, err := f.st.ListTasks(t.Context(), store.TaskFilter{PlanDoc: d.ID}); err != nil || len(tasks) != 1 {
			t.Errorf("round %d: %d tasks, %v, want 1", i, len(tasks), err)
		}
	}
}

// ask files a sign-off of d by hand in alice's name, asked of actor.
func (f *lastApproval) ask(d model.Doc, actor string) int64 {
	f.t.Helper()
	return requireApproval(f.t, f.h, f.alice, model.RequireApprovalInput{EntityKind: "doc", EntityID: store.DocEntityID(d.ID), Actor: actor}).ID
}

func (f *lastApproval) withdraw(id int64) *httptest.ResponseRecorder {
	return doReq(f.t, f.h, http.MethodPost, withdrawPath(id), f.alice, model.WithdrawApprovalInput{Reason: "not needed"})
}

// TestLastOfSeveralSignOffsAccepts: of three people asked by hand, whoever
// answers last accepts the document, and nobody before them.
func TestLastOfSeveralSignOffsAccepts(t *testing.T) {
	t.Parallel()
	f := newLastApproval(t)
	people := map[string]string{"ada": f.ada, "bob": f.bob, "cleo": humanToken(t, f.st, "cleo", "cleol", []string{"user"})}
	for i, order := range [][]string{{"ada", "bob", "cleo"}, {"cleo", "bob", "ada"}, {"bob", "cleo", "ada"}, {"ada", "cleo", "bob"}} {
		d := f.doc("plan", fmt.Sprintf("p%d", i), seenPlanBody)
		ids := map[string]int64{"ada": f.ask(d, "ada"), "bob": f.ask(d, "bob"), "cleo": f.ask(d, "cleo")}
		f.submit(f.alice, d)
		for n, who := range order {
			got := f.approve(people[who], ids[who])
			if last := n == len(order)-1; (got.Acceptance != nil) != last || last && !got.Acceptance.Accepted {
				t.Errorf("%v: %s answers %+v, want the document accepted %t", order, who, got.Acceptance, last)
			}
		}
		f.wantStatus(d, "accepted")
		if n := len(f.accepts(d)); n != 1 {
			t.Errorf("%v: %d acceptance events, want 1", order, n)
		}
	}
}

// TestWithdrawnSignOffCountsForNothing: the approval left after a withdrawal is
// the last one and accepts the document. A withdrawal itself decides nothing, so
// it accepts nothing, and the owner still can.
func TestWithdrawnSignOffCountsForNothing(t *testing.T) {
	t.Parallel()
	f := newLastApproval(t)
	before := f.doc("plan", "p", seenPlanBody)
	ada, bob := f.ask(before, "ada"), f.ask(before, "bob")
	f.submit(f.alice, before)
	wantOK(t, "withdraw bob's", f.withdraw(bob))
	if got := f.approve(f.ada, ada); got.Acceptance == nil || !got.Acceptance.Accepted {
		t.Errorf("the only approval left answers %+v, want the document accepted", got.Acceptance)
	}
	f.wantStatus(before, "accepted")

	after := f.doc("plan", "q", seenPlanBody)
	ada, bob = f.ask(after, "ada"), f.ask(after, "bob")
	f.submit(f.alice, after)
	if got := f.approve(f.ada, ada); got.Acceptance != nil {
		t.Errorf("with bob's open the approval answers %+v, want nothing about the document", got.Acceptance)
	}
	wantOK(t, "withdraw the last one open", f.withdraw(bob))
	f.wantStatus(after, "draft")
	if n := len(f.accepts(after)); n != 0 {
		t.Errorf("%d acceptance events after a withdrawal, want none", n)
	}
	f.must(f.alice, http.MethodPost, docPath(after.ID, "/accept"), nil)

	// A refusal cannot be withdrawn from the version it is about.
	refused := f.doc("plan", "r", seenPlanBody)
	ada, bob = f.ask(refused, "ada"), f.ask(refused, "bob")
	f.submit(f.alice, refused)
	f.decide(f.bob, bob, model.DecideApprovalInput{Verdict: "reject"})
	if rr := f.withdraw(bob); rr.Code != http.StatusConflict {
		t.Errorf("withdraw a rejection = %d, want 409; body %s", rr.Code, rr.Body)
	}
	if got := f.approve(f.ada, ada); got.Acceptance != nil {
		t.Errorf("after a rejection the approval answers %+v, want nothing", got.Acceptance)
	}
	f.wantStatus(refused, "draft")
}

// TestWithdrawAndApproveAtOnce: a sign-off withdrawn while two others are given
// leaves the document accepted only if an approval came last, and no order of
// the three locks up, also while the owner accepts.
func TestWithdrawAndApproveAtOnce(t *testing.T) {
	t.Parallel()
	f := newLastApproval(t)
	humanToken(t, f.st, "cleo", "cleol", []string{"user"})
	for i := range 8 {
		d := f.doc("plan", fmt.Sprintf("p%d", i), seenPlanBody)
		ada, bob, cleo := f.ask(d, "ada"), f.ask(d, "bob"), f.ask(d, "cleo")
		f.submit(f.alice, d)
		owner := i%2 == 1
		var wg sync.WaitGroup
		var accepted atomic.Int32
		start := make(chan struct{})
		for id, token := range map[int64]string{ada: f.ada, bob: f.bob} {
			wg.Go(func() {
				<-start
				rr := doReq(t, f.h, http.MethodPost, fmt.Sprintf("/api/v1/approvals/%d/decide", id), token, model.DecideApprovalInput{Verdict: "approve"})
				var got model.DecideApprovalResponse
				if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &got) != nil {
					t.Errorf("approve = %d, body %s", rr.Code, rr.Body)
				}
				if got.Acceptance != nil && got.Acceptance.Accepted {
					accepted.Add(1)
				}
			})
		}
		wg.Go(func() {
			<-start
			if rr := f.withdraw(cleo); rr.Code != http.StatusOK {
				t.Errorf("withdraw = %d, body %s", rr.Code, rr.Body)
			}
		})
		if owner {
			wg.Go(func() {
				<-start
				if rr := doReq(t, f.h, http.MethodPost, docPath(d.ID, "/accept"), f.alice, nil); rr.Code >= 500 {
					t.Errorf("accept = %d, body %s", rr.Code, rr.Body)
				}
			})
		}
		close(start)
		wg.Wait()
		n := len(f.accepts(d))
		if n > 1 || accepted.Load() > 1 || !owner && int(accepted.Load()) != n {
			t.Errorf("round %d: %d acceptance events, %d approvals that accepted", i, n, accepted.Load())
		}
		f.wantStatus(d, map[int]string{0: "draft", 1: "accepted"}[n])
	}
}

// TestReviewRoundAccepts: a verdict given in a review is an approval like any
// other, so the last one accepts the submitted document and closes the review.
// A task-scoped token's does not: it may neither decide an approval nor accept.
func TestReviewRoundAccepts(t *testing.T) {
	t.Parallel()
	t.Run("a person", func(t *testing.T) { testReviewRoundAccepts(t, false) })
	t.Run("a task-scoped token", func(t *testing.T) { testReviewRoundAccepts(t, true) })
}

func testReviewRoundAccepts(t *testing.T, taskToken bool) {
	f := newLastApproval(t)
	token, state, status := f.ada, "closed", "accepted"
	d := f.doc("plan", "p", seenPlanBody)
	reviewer := "ada"
	if taskToken {
		reviewer, state, status = "sandbox", "approved", "draft" // who such a token acts as
		token = mintTaskToken(t, f.h, f.alice, f.openReviewTask(d), nil).Token
	}
	setReviewers(t, f.h, f.alice, d.ID, []string{reviewer})
	rr := doReq(t, f.h, http.MethodPost, "/api/v1/reviews", f.alice, model.OpenReviewInput{Doc: d.ID})
	if rr.Code != http.StatusCreated {
		t.Fatalf("open review = %d, body %s", rr.Code, rr.Body)
	}
	var rev model.Review
	decodeInto(t, rr, &rev)
	f.submit(f.alice, d)
	rr = doReq(t, f.h, http.MethodPost, fmt.Sprintf("/api/v1/reviews/%d/rounds", rev.ID), token, model.ReviewRoundInput{Verdict: "approved"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("round = %d, body %s", rr.Code, rr.Body)
	}
	decodeInto(t, rr, &rev)
	if rev.State != state {
		t.Errorf("the review is %s, want %s", rev.State, state)
	}
	f.wantStatus(d, status)
}
