package api_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests cover POST /api/v1/approvals/{id}/withdraw: taking back a
// sign-off that somebody asked for by hand (WL-REQ-1607).

func withdrawPath(id int64) string { return fmt.Sprintf("/api/v1/approvals/%d/withdraw", id) }

// ask requires a sign-off by hand and returns its row.
func (e *signoffEnv) ask(name, lane, role, token string) model.Approval {
	e.t.Helper()
	var a model.Approval
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", token,
		model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[name], Lane: lane, Role: role}, &a)
	return a
}

// lanes are the lanes of a deliverable's review rows, any version and state.
func (e *signoffEnv) lanes(name string) []string {
	e.t.Helper()
	var out []string
	for _, a := range e.rows(name) {
		if a.ReviewKind == "review" {
			out = append(out, a.Lane+"@"+a.SubjectRevision+":"+a.State)
		}
	}
	slices.Sort(out)
	return out
}

// TestWithdrawSignOff: a sign-off somebody asked for by hand is withdrawn on
// every version, stops holding up publishing, and stays away from the next
// version. One already given stays as the record it is. Asking again works.
func TestWithdrawSignOff(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.submit(dataset, "d1")

	// Given on the first version, asked again on the second.
	e.ask(dataset, "legal", "editors", e.crew)
	e.approve(dataset, "legal", "v1")
	e.submit(dataset, "d2")
	second := e.row(dataset, "legal", "v2")
	if g := e.gate(dataset, ""); g.Allowed {
		t.Fatalf("gate before the withdrawal = %+v", g)
	}

	var got model.WithdrawnSignOff
	e.want(http.StatusOK, "POST", withdrawPath(second.ID), e.crew, model.WithdrawApprovalInput{Reason: " The lawyers signed the contract. "}, &got)
	if got.Approval != second.ID || got.Lane != "legal" || got.Revision != "v2" || *got.RequiredRole != "editors" ||
		*got.RequestedBy != "cora" || got.State != "awaiting" || got.DecidedBy != nil ||
		got.WithdrawnBy != "cora" || got.Reason != "The lawyers signed the contract." || got.WithdrawnAt.IsZero() {
		t.Errorf("withdrawn = %+v", got)
	}
	if lanes := e.lanes(dataset); !slices.Equal(lanes, []string{"legal@v1:approved"}) {
		t.Errorf("rows after the withdrawal = %v", lanes)
	}
	for from, g := range map[string]model.PublishGate{"publish gate": e.gate(dataset, ""), "stage": e.gateInStage(dataset)} {
		if !g.Allowed || len(g.SignOffs) != 0 || len(g.Withdrawn) != 1 || g.Withdrawn[0].Reason != got.Reason {
			t.Errorf("%s after the withdrawal = %+v", from, g)
		}
	}
	e.refused(http.StatusNotFound, "POST", withdrawPath(second.ID), e.crew, model.WithdrawApprovalInput{Reason: "again"})

	e.submit(dataset, "d3")
	if lanes := e.lanes(dataset); !slices.Equal(lanes, []string{"legal@v1:approved"}) {
		t.Errorf("rows on the next version = %v", lanes)
	}

	// Asked for again, it is carried on like any other, and can be withdrawn
	// again by the deputy, who did not ask for it.
	e.ask(dataset, "legal", "editors", e.admin)
	e.submit(dataset, "d4")
	if lanes := e.lanes(dataset); !slices.Equal(lanes, []string{"legal@v1:approved", "legal@v4:awaiting"}) {
		t.Errorf("rows once it is asked for again = %v", lanes)
	}
	deputy := humanToken(t, e.st, "dee", "deeh", []string{"user"})
	e.want(http.StatusCreated, "POST", "/api/v1/projects/heat/participants", e.crew,
		map[string]any{"actor": "dee", "role": "member", "deputy": true}, nil)
	e.want(http.StatusOK, "POST", withdrawPath(e.row(dataset, "legal", "v4").ID), deputy, model.WithdrawApprovalInput{Reason: "not now"}, nil)
	g := e.gate(dataset, "")
	if !g.Allowed || len(g.Withdrawn) != 2 || g.Withdrawn[0].Reason != "not now" {
		t.Errorf("gate after both = %+v", g)
	}
	e.publish(dataset, "")
	if g := e.gate(dataset, "v1"); len(g.SignOffs) != 1 || g.SignOffs[0].State != "approved" {
		t.Errorf("gate of the version that was signed = %+v", g)
	}
}

// TestWithdrawBeforeAVersion: one asked for before anything was submitted can
// be withdrawn too.
func TestWithdrawBeforeAVersion(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	early := e.ask(dataset, "", "", e.crew)
	e.want(http.StatusOK, "POST", withdrawPath(early.ID), e.admin, model.WithdrawApprovalInput{Reason: "a mistake"}, nil)
	e.submit(dataset, "d1")
	if g := e.gate(dataset, ""); !g.Allowed {
		t.Errorf("gate = %+v", g)
	}
}

// TestWithdrawAfterARefusal: once somebody asked for changes or turned a
// version down, that stays for the version and holds it up, whoever would
// withdraw it. The next version asks again, and there it can be withdrawn; the
// refusal stays in the history, and asks nobody any more.
func TestWithdrawAfterARefusal(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	why := model.WithdrawApprovalInput{Reason: "Eddie cannot judge this"}
	for i, c := range []struct{ verdict, state, says string }{
		{"request_changes", "changes_requested", "changes were asked for, and that stays with this version. Submit a new version: it asks for this sign-off again"},
		{"reject", "rejected", "this sign-off was turned down, and that stays with this version. Submit a new version: it asks for this sign-off again"},
	} {
		lane := fmt.Sprint("legal-", i)
		at := e.submit(dataset, "a"+lane).Revision
		no := e.ask(dataset, lane, "editors", e.crew)
		e.want(http.StatusOK, "POST", decidePath(no.ID), e.person["editors"], model.DecideApprovalInput{Verdict: c.verdict, Revision: at, Note: "No."}, nil)
		for _, token := range []string{e.crew, e.admin} {
			e.refused(http.StatusConflict, "POST", withdrawPath(no.ID), token, why, c.says)
			var page model.ApprovalDetail
			e.want(http.StatusOK, "GET", fmt.Sprintf("/api/v1/approvals/%d", no.ID), token, nil, &page)
			if page.State != c.state || page.Withdraw == nil || page.Withdraw.Allowed || !strings.HasPrefix(page.Withdraw.Reason, c.says) {
				t.Errorf("%s: the page offers %+v", c.verdict, page.Withdraw)
			}
		}
		if g := e.gate(dataset, ""); g.Allowed || len(g.Withdrawn) != i {
			t.Errorf("%s: gate = %+v", c.verdict, g)
		}
		e.refused(http.StatusConflict, "POST", e.reportPath(dataset), e.crew, model.ReportDeliverableInput{State: "published"}, "("+lane+")")

		next := e.submit(dataset, "b"+lane).Revision
		again := e.row(dataset, lane, next)
		if again.State != "awaiting" || again.Withdraw == nil || !again.Withdraw.Allowed {
			t.Errorf("%s: on the next version = %+v", c.verdict, again)
		}
		if again.ID != no.ID {
			e.refused(http.StatusConflict, "POST", withdrawPath(no.ID), e.crew, why, "that stays with this version. A newer version has asked for this sign-off again")
		}
		e.want(http.StatusOK, "POST", withdrawPath(again.ID), e.crew, why, nil)
		if g := e.gate(dataset, ""); !g.Allowed {
			t.Errorf("%s: gate after the withdrawal = %+v", c.verdict, g)
		}
	}
	e.submit(dataset, "last")
	if lanes := e.lanes(dataset); !slices.Equal(lanes, []string{"legal-1@v3:rejected"}) {
		t.Errorf("rows at the end = %v, want the refusal of v3 only", lanes)
	}
}

// TestWithdrawRefusals: what the flow asks for, a question about an earlier
// approval and an approval that was given stay; and only whoever asked, the
// lead, their deputy and an administrator may withdraw one, saying why.
func TestWithdrawRefusals(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	why := model.WithdrawApprovalInput{Reason: "no longer needed"}
	refuse := func(code int, a model.Approval, token string, words ...string) {
		t.Helper()
		e.refused(code, "POST", withdrawPath(a.ID), token, why, words...)
	}

	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	flow := e.row(analysis, "analysis/peer", "v1")
	refuse(http.StatusConflict, flow.Approval, e.admin, "the review flow asks for this sign-off")
	if flow.Withdraw != nil {
		t.Errorf("a sign-off of the flow offers to be withdrawn: %+v", flow.Withdraw)
	}
	e.submit(methodology, "m1")
	e.signOff(methodology, "v1")
	e.submit(analysis, commit(2))
	question := e.impact(methodology, "awaiting")[0]
	refuse(http.StatusConflict, question.Approval, e.admin, "whether an earlier approval still holds")
	if question.Withdraw != nil {
		t.Errorf("an impact question offers to be withdrawn: %+v", question.Withdraw)
	}

	// Mel asked for it, on the Crew at the time.
	mel := humanToken(t, e.st, "mel", "melh", []string{"user"})
	e.want(http.StatusCreated, "POST", "/api/v1/projects/heat/participants", e.crew, map[string]any{"actor": "mel", "role": "member"}, nil)
	a := e.ask(dataset, "legal", "editors", mel)
	ned := humanToken(t, e.st, "ned", "nedh", []string{"user"})
	e.want(http.StatusCreated, "POST", "/api/v1/projects/heat/participants", e.crew, map[string]any{"actor": "ned", "role": "member"}, nil)
	for _, other := range []string{ned, e.person["editors"]} {
		refuse(http.StatusForbidden, a, other, "only mel, who asked for this sign-off, the project's lead or deputy, or an administrator")
	}
	// The list and the approval's own page say what the route would answer.
	for _, c := range []struct{ who, token, reason string }{
		{"mel", mel, ""}, {"the lead", e.crew, ""}, {"an administrator", e.admin, ""},
		{"somebody else", ned, "only mel, who asked"}, {"nobody in particular", "", "sign in"},
	} {
		var list model.ApprovalListResponse
		e.want(http.StatusOK, "GET", "/api/v1/approvals?entity_id="+e.id[dataset], c.token, nil, &list)
		var page model.ApprovalDetail
		e.want(http.StatusOK, "GET", fmt.Sprintf("/api/v1/approvals/%d", a.ID), c.token, nil, &page)
		for from, act := range map[string]*model.ApprovalAct{"list": list.Approvals[0].Withdraw, "page": page.Withdraw} {
			if act == nil || act.Allowed != (c.reason == "") || !strings.HasPrefix(act.Reason, c.reason) {
				t.Errorf("the %s tells %s %+v", from, c.who, act)
			}
		}
	}

	for _, reason := range []string{"", "  \n"} {
		if msg := e.field("POST", withdrawPath(a.ID), mel, model.WithdrawApprovalInput{Reason: reason}, "reason"); !strings.HasPrefix(msg, "Say why") {
			t.Errorf("without a reason: %q", msg)
		}
	}
	e.refused(http.StatusBadRequest, "POST", withdrawPath(a.ID), mel, []string{"not an object"})
	refuse(http.StatusNotFound, model.Approval{ID: 99999}, e.admin)
	e.refused(http.StatusNotFound, "POST", "/api/v1/approvals/x/withdraw", e.admin, why)
	// Nobody is signed in here, so nobody could be named as who withdrew it.
	if rr := webReq(t, e.h, "", "POST", withdrawPath(a.ID), why); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "sign in") {
		t.Errorf("without signing in = %d %s", rr.Code, rr.Body)
	}

	e.approve(dataset, "legal", "v1")
	refuse(http.StatusConflict, a, mel, "this sign-off has been given")
	if given := e.row(dataset, "legal", "v1"); given.Withdraw != nil {
		t.Errorf("a sign-off that was given offers to be withdrawn: %+v", given.Withdraw)
	}

	late := e.ask(dataset, "style", "", mel)
	e.close()
	refuse(http.StatusConflict, late, e.admin, "closed")
	if row := e.row(dataset, "style", "v1"); row.Withdraw != nil {
		t.Errorf("a closed project offers to withdraw = %+v", row.Withdraw)
	}
	if g := e.gateAs(dataset, e.admin); g.AddSignOff == nil || g.AddSignOff.Allowed || !strings.Contains(g.AddSignOff.Reason, "closed") {
		t.Errorf("a closed project offers to add = %+v", g.AddSignOff)
	}
	if n := len(e.gate(dataset, "").Withdrawn); n != 0 {
		t.Errorf("%d sign-offs count as withdrawn after refusals only", n)
	}
}

// gateAs is the publish gate as one person reads it.
func (e *signoffEnv) gateAs(name, token string) model.PublishGate {
	e.t.Helper()
	var g model.PublishGate
	e.want(http.StatusOK, "GET", "/api/v1/deliverables/"+e.id[name]+"/publish-gate", token, nil, &g)
	return g
}

// TestWithdrawTakenOverByTheFlow: a sign-off asked for by hand on a lane the
// flow asks for since is the flow's, on every version.
func TestWithdrawTakenOverByTheFlow(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "plain")
	var d model.Deliverable
	rr := doReq(t, h, "POST", "/api/v1/projects/plain/deliverables", token, model.CreateDeliverableInput{Name: analysis})
	decodeInto(t, rr, &d)
	in := model.RequireApprovalInput{EntityKind: "deliverable", EntityID: d.ID, Lane: "analysis/peer", Role: "editors"}
	var a model.Approval
	decodeInto(t, doReq(t, h, "POST", "/api/v1/approvals", token, in), &a)

	// No flow yet: nothing waits for a sign-off here, so the page offers none.
	var g model.PublishGate
	gate := "/api/v1/deliverables/" + d.ID + "/publish-gate"
	decodeInto(t, doReq(t, h, "GET", gate, token, nil), &g)
	if g.AddSignOff != nil || len(g.FlowRoles) != 0 {
		t.Errorf("gate without a flow = %+v", g)
	}

	if rr := doReq(t, h, "POST", "/api/v1/projects/plain/approval-flow", token, model.ApplyApprovalFlowInput{Name: "story"}); rr.Code != http.StatusOK {
		t.Fatalf("apply flow = %d %s", rr.Code, rr.Body)
	}
	rr = doReq(t, h, "POST", withdrawPath(a.ID), token, model.WithdrawApprovalInput{Reason: "mine"})
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "the review flow asks for this sign-off") {
		t.Errorf("withdraw a lane of the flow = %d %s", rr.Code, rr.Body)
	}
}

// TestWhoMayAddASignOff: the gate names the roles the flow uses, and says who
// may ask for one more sign-off by the rule the route applies.
func TestWhoMayAddASignOff(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	want := []string{"editors", "science-leads", "domain-experts", "analysis-reviewers", "journalists", "report-buddies"}
	for from, g := range map[string]model.PublishGate{"publish gate": e.gate(dataset, ""), "stage": e.gateInStage(dataset)} {
		for _, role := range want {
			if !slices.Contains(g.FlowRoles, role) {
				t.Errorf("%s: roles %v lack %s", from, g.FlowRoles, role)
			}
		}
		if len(slices.Compact(slices.Sorted(slices.Values(g.FlowRoles)))) != len(g.FlowRoles) {
			t.Errorf("%s: roles %v", from, g.FlowRoles)
		}
	}
	for _, token := range []string{e.crew, e.admin} {
		if g := e.gateAs(dataset, token); g.AddSignOff == nil || !g.AddSignOff.Allowed {
			t.Errorf("may add = %+v", g.AddSignOff)
		}
	}
	g := e.gateAs(dataset, e.person["editors"])
	if g.AddSignOff == nil || g.AddSignOff.Allowed || !strings.HasPrefix(g.AddSignOff.Reason, "only somebody on this project's Crew") {
		t.Errorf("somebody outside the Crew may add = %+v", g.AddSignOff)
	}
}

// TestWithdrawOnOtherKinds: a task and a document take a sign-off by hand too,
// and give it back. A reviewer of the document's own list stays.
func TestWithdrawOnOtherKinds(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "plain")
	eve := humanToken(t, st, "eve", "eveh", []string{"user"})
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "plain", "title": "Fix the pump", "priority": "low", "kind": "chore"})["id"].(string)
	why := model.WithdrawApprovalInput{Reason: "Eve is away"}
	var a model.Approval
	decodeInto(t, doReq(t, h, "POST", "/api/v1/approvals", token, model.RequireApprovalInput{EntityKind: "task", EntityID: task, Actor: "eve"}), &a)
	if rr := doReq(t, h, "POST", withdrawPath(a.ID), eve, why); rr.Code != http.StatusForbidden {
		t.Errorf("withdrawn by the reviewer = %d %s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, "POST", withdrawPath(a.ID), token, why); rr.Code != http.StatusOK {
		t.Errorf("withdraw on a task = %d %s", rr.Code, rr.Body)
	}

	doc := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "plain", Kind: "spec", Number: 1, Slug: "001-pump", Body: reviewSpecBody})
	if rr := doReq(t, h, "POST", fmt.Sprintf("/api/v1/docs/%d/reviewers", doc.ID), token, model.SetDocReviewersInput{Reviewers: []string{"eve"}}); rr.Code != http.StatusOK {
		t.Fatalf("reviewers = %d %s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, "POST", fmt.Sprintf("/api/v1/docs/%d/request-approval", doc.ID), token, nil); rr.Code != http.StatusOK {
		t.Fatalf("request approval = %d %s", rr.Code, rr.Body)
	}
	var list model.ApprovalListResponse
	decodeInto(t, doReq(t, h, "GET", "/api/v1/approvals?entity_kind=doc", token, nil), &list)
	if len(list.Approvals) != 1 || list.Approvals[0].Withdraw != nil {
		t.Fatalf("the document's own reviewer = %+v", list.Approvals)
	}
	rr := doReq(t, h, "POST", withdrawPath(list.Approvals[0].ID), token, why)
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "nobody asked for this review by hand") {
		t.Errorf("withdraw the document's own reviewer = %d %s", rr.Code, rr.Body)
	}
}

// TestWithdrawAfterARefusalOnOtherKinds: a document, a task, a pull request
// and a deliverable without a review flow keep a refusal the same way, and a
// new commit of the pull request asks again.
func TestWithdrawAfterARefusalOnOtherKinds(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "plain")
	eve := humanToken(t, st, "eve", "eveh", []string{"user"})
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "plain", "title": "Fix the pump", "priority": "low", "kind": "chore"})["id"].(string)
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "plain", Kind: "spec", Number: 1, Slug: "001-pump", Body: reviewSpecBody})
	var d model.Deliverable
	decodeInto(t, doReq(t, h, "POST", "/api/v1/projects/plain/deliverables", token, model.CreateDeliverableInput{Name: "Handbook"}), &d)
	seedAwaitingPRApproval(t, st, "acme/site#7", "Ship it")
	why := model.WithdrawApprovalInput{Reason: "Eve is away"}
	for _, c := range []struct{ kind, id, helps string }{
		{"task", task, "Change it, and ask again"},
		{"doc", model.DocEntityID(doc.ID), "Change it, and ask again"},
		{"deliverable", d.ID, "It holds nothing up."},
		{"pr", "acme/site#7", "A new commit asks for this sign-off again"},
	} {
		for _, verdict := range []string{"request_changes", "reject"} {
			// A named revision, as a deliverable without a flow has none.
			a := requireApproval(t, h, token, model.RequireApprovalInput{EntityKind: c.kind, EntityID: c.id, Revision: verdict, Actor: "eve"})
			if rr := decideAPI(t, h, eve, a.ID, verdict); rr.Code != http.StatusOK {
				t.Fatalf("%s: %s = %d %s", c.kind, verdict, rr.Code, rr.Body)
			}
			rr := doReq(t, h, "POST", withdrawPath(a.ID), token, why)
			if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "that stays with this version. "+c.helps) {
				t.Errorf("%s: withdraw after %s = %d %s", c.kind, verdict, rr.Code, rr.Body)
			}
			var page model.ApprovalDetail
			decodeInto(t, doReq(t, h, "GET", fmt.Sprintf("/api/v1/approvals/%d", a.ID), token, nil), &page)
			if page.Withdraw == nil || page.Withdraw.Allowed || !strings.Contains(page.Withdraw.Reason, c.helps) {
				t.Errorf("%s: after %s the page offers %+v", c.kind, verdict, page.Withdraw)
			}
		}
	}

	seedEvent(t, st, "push", func(tx *sql.Tx, _ int64) error {
		_, _, err := store.DesignateRevision(tx, st.Now(), "pr", "acme/site#7", "newsha")
		return err
	})
	open, err := strconv.ParseInt(queryString(t, st, `SELECT id::text FROM approvals WHERE entity_kind = 'pr' AND subject_revision = 'newsha' AND created_by IS NOT NULL`), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if rr := doReq(t, h, "POST", withdrawPath(open), token, why); rr.Code != http.StatusOK {
		t.Errorf("withdraw at the new commit = %d %s", rr.Code, rr.Body)
	}
	if got := queryString(t, st, `SELECT string_agg(state || '@' || subject_revision, ', ' ORDER BY id) FROM approvals WHERE entity_kind = 'pr' AND created_by IS NOT NULL`); got != "rejected@reject" {
		t.Errorf("left on the pull request = %q, want the rejection", got)
	}
}

// TestWithdrawOnTheActivityPage: who withdrew what, and why, is on the
// project's page.
func TestWithdrawOnTheActivityPage(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.submit(dataset, "d1")
	a := e.ask(dataset, "legal", "editors", e.crew)
	e.want(http.StatusOK, "POST", withdrawPath(a.ID), e.crew, model.WithdrawApprovalInput{Reason: "The lawyers signed."}, nil)
	reader := humanToken(t, e.st, "mel", "melh", []string{"user"})
	const want = "Cora withdrew a sign-off of the deliverable “Dataset / data product”"
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		entries := projectActivity(t, e.h, reader, "heat", "").Entries
		if i := slices.IndexFunc(entries, func(x model.ProjectActivityEntry) bool { return sentence(x) == want }); i >= 0 {
			if entries[i].Note != "The lawyers signed." {
				t.Errorf("reason = %q", entries[i].Note)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no entry %q in %+v", want, entries)
		}
	}
}

func TestWithdrawMetrics(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	e := newSignoffEnvOn(t, st, h, token)
	why := model.WithdrawApprovalInput{Reason: "done"}
	a := e.ask(dataset, "legal", "editors", e.crew)
	e.refused(http.StatusForbidden, "POST", withdrawPath(a.ID), e.person["editors"], why)
	e.refused(http.StatusUnprocessableEntity, "POST", withdrawPath(a.ID), e.crew, model.WithdrawApprovalInput{})
	e.want(http.StatusOK, "POST", withdrawPath(a.ID), e.crew, why, nil)
	e.refused(http.StatusNotFound, "POST", withdrawPath(a.ID), e.crew, why)
	metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	for _, want := range []string{
		`worklode_approval_acts_total{act="withdraw",outcome="recorded"} 1`,
		`worklode_approval_acts_total{act="withdraw",outcome="refused"} 1`,
		`worklode_approval_acts_total{act="withdraw",outcome="invalid"} 1`,
		`worklode_approval_acts_total{act="withdraw",outcome="not_found"} 1`,
		`worklode_approval_acts_total{act="withdraw",outcome="error"} 0`,
		`worklode_approval_acts_total{act="note",outcome="recorded"} 0`,
	} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// TestWithdrawRaces: a withdrawal racing the decision on the same sign-off or
// a new version leaves either the answer that was given or nothing, and never
// an open sign-off nobody can account for.
func TestWithdrawRaces(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	why := model.WithdrawApprovalInput{Reason: "done"}
	for i := range signoffRaces {
		at := e.submit(dataset, fmt.Sprintf("a%d", i)).Revision
		lane := fmt.Sprintf("legal-%d", i)
		a := e.ask(dataset, lane, "editors", e.crew)
		codes := raceCodes(e.post(withdrawPath(a.ID), e.crew, why),
			e.post(decidePath(a.ID), e.person["editors"], model.DecideApprovalInput{Verdict: "approve", Revision: at}))
		if !slices.Equal(codes, []int{200, 404}) && !slices.Equal(codes, []int{200, 409}) {
			t.Fatalf("round %d: withdraw and approve = %v", i, codes)
		}
		if g := e.gate(dataset, ""); !g.Allowed {
			t.Fatalf("round %d: gate = %+v", i, g)
		}

		no := e.ask(dataset, lane+"-no", "editors", e.crew)
		codes = raceCodes(e.post(withdrawPath(no.ID), e.crew, why),
			e.post(decidePath(no.ID), e.person["editors"], model.DecideApprovalInput{Verdict: "reject", Revision: at, Note: "No."}))
		if refused := slices.Contains(e.lanes(dataset), lane+"-no@"+at+":rejected"); e.gate(dataset, "").Allowed == refused ||
			!slices.Equal(codes, []int{200, 404}) && !(refused && slices.Equal(codes, []int{200, 409})) {
			t.Fatalf("round %d: withdraw and turn down = %v, refused %v, gate %+v", i, codes, refused, e.gate(dataset, ""))
		}

		b := e.ask(dataset, lane+"-again", "editors", e.crew)
		codes = raceCodes(e.post(withdrawPath(b.ID), e.crew, why), e.post(withdrawPath(b.ID), e.admin, why),
			e.post(e.versionsPath(dataset), e.crew, model.SubmitVersionInput{Ref: fmt.Sprintf("b%d", i)}))
		if !slices.Equal(codes, []int{200, 201, 404}) {
			t.Fatalf("round %d: two withdrawals and a new version = %v", i, codes)
		}
		for _, l := range e.lanes(dataset) {
			if strings.HasPrefix(l, lane+"-again@") {
				t.Fatalf("round %d: %s is left", i, l)
			}
		}
		// Whatever was approved above is asked for on the new version.
		for _, r := range e.gate(dataset, "").SignOffs {
			if r.State == "awaiting" {
				e.want(http.StatusOK, "POST", withdrawPath(r.ID), e.crew, why, nil)
			}
		}
	}
}
