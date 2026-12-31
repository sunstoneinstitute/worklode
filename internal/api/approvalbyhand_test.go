package api_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests cover asking for a sign-off by hand (POST /api/v1/approvals)
// more than once: a request that names no lane is told from another by whom it
// asks (WL-REQ-1607).

// TestAskSomebodyElseByHand: on every kind, the same role or person again is
// the sign-off that is there, and anybody else gets one of their own. A lane
// somebody named is asked of one of them only.
func TestAskSomebodyElseByHand(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "plain")
	humanToken(t, st, "eve", "evehub", []string{"user"})
	var plain model.Deliverable
	decodeInto(t, doReq(t, h, "POST", "/api/v1/projects/plain/deliverables", token, model.CreateDeliverableInput{Name: "Handbook"}), &plain)
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "plain", "title": "Fix the pump", "priority": "low", "kind": "chore"})["id"].(string)
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "plain", Kind: "spec", Number: 1, Slug: "001-pump", Body: reviewSpecBody})
	own := seedAwaitingPRApproval(t, st, "acme/site#7", "Ship it")
	e := newSignoffEnvOn(t, st, h, token)
	e.enter("research")
	e.submit(dataset, "d1")

	for _, on := range []model.RequireApprovalInput{
		{EntityKind: "deliverable", EntityID: e.id[dataset]},
		{EntityKind: "deliverable", EntityID: plain.ID},
		{EntityKind: "doc", EntityID: model.DocEntityID(doc.ID)},
		{EntityKind: "task", EntityID: task},
		{EntityKind: "pr", EntityID: "acme/site#7"},
	} {
		ask := func(lane, role, actor string) (int, model.Approval, string) {
			t.Helper()
			in := on
			in.Lane, in.Role, in.Actor = lane, role, actor
			rr := doReq(t, h, "POST", "/api/v1/approvals", token, in)
			var a model.Approval
			if rr.Code < 300 {
				decodeInto(t, rr, &a)
			}
			return rr.Code, a, rr.Body.String()
		}
		of := []struct{ role, actor string }{{"editors", ""}, {"lawyers", ""}, {"", "eve"}, {"eve", ""}, {"", ""}, {"", "alice"}}
		rows, lanes := map[int64]bool{own.ID: true}, map[string]bool{}
		var ids []int64
		for _, w := range of {
			code, a, body := ask("", w.role, w.actor)
			if code != http.StatusCreated || rows[a.ID] || lanes[a.Lane] || a.State != "awaiting" ||
				deref(a.RequiredRole) != w.role || deref(a.RequiredActor) != w.actor {
				t.Fatalf("%s: ask %+v = %d %s, want a row and a lane of its own", on.EntityKind, w, code, body)
			}
			rows[a.ID], lanes[a.Lane] = true, true
			ids = append(ids, a.ID)
		}
		for i, w := range of {
			if code, a, body := ask("", w.role, w.actor); code != http.StatusOK || a.ID != ids[i] {
				t.Errorf("%s: ask %+v again = %d %s, want approval %d", on.EntityKind, w, code, body, ids[i])
			}
		}

		code, legal, body := ask("legal", "lawyers", "")
		if code != http.StatusCreated || legal.Lane != "legal" {
			t.Fatalf("%s: named = %d %s", on.EntityKind, code, body)
		}
		// Again of the same, or of nobody in particular, is what is there.
		for _, role := range []string{"lawyers", ""} {
			if code, a, body := ask("legal", role, ""); code != http.StatusOK || a.ID != legal.ID {
				t.Errorf("%s: named again for %q = %d %s", on.EntityKind, role, code, body)
			}
		}
		for _, w := range of[2:4] {
			if code, _, body := ask("legal", w.role, w.actor); code != http.StatusConflict ||
				!strings.Contains(body, "already has a sign-off called “legal”, asked of the lawyers: choose another name") {
				t.Errorf("%s: the same name for %+v = %d %s, want 409", on.EntityKind, w, code, body)
			}
		}
	}
	if got := queryString(t, st, `SELECT state || ' ' || lane FROM approvals WHERE id = `+fmt.Sprint(own.ID)); got != "awaiting " {
		t.Errorf("the pull request's own review = %q", got)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// TestSignOffsByHandHoldUpPublishing: several sign-offs without a name each
// hold up publishing, go along to the next version, and are given and
// withdrawn one by one, also beside a row from before they had lanes.
func TestSignOffsByHandHoldUpPublishing(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.submit(dataset, "d1")
	// Stored the way such a row was once, and still is for whoever comes first.
	seedEvent(t, e.st, "before-the-lanes", func(tx *sql.Tx, _ int64) error {
		by, role := "cora", "editors"
		_, err := store.InsertAwaitingApproval(tx, e.st.Now(), "deliverable", e.id[dataset], "v1", "", &role, nil, &by)
		return err
	})
	in := model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[dataset], Role: "editors"}
	e.want(http.StatusOK, "POST", "/api/v1/approvals", e.crew, in, nil)
	in.Role = "journalists"
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew, in, nil)
	in.Role, in.Actor = "", "sol"
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew, in, nil)
	reasons := func(want ...string) {
		t.Helper()
		if g := e.gate(dataset, ""); !slices.Equal(g.Reasons, want) || g.Allowed != (len(want) == 0) {
			t.Fatalf("gate = %+v, want the reasons %q", g, want)
		}
	}
	all := []string{
		"Waiting for the editors to sign off (added by hand).",
		"Waiting for the journalists to sign off (added by hand).",
		"Waiting for sol to sign off (added by hand).",
	}
	reasons(all...)

	open := func(version, who string) model.AwaitingApproval {
		t.Helper()
		for _, a := range e.rows(dataset) {
			if a.SubjectRevision == version && a.State == "awaiting" && (deref(a.RequiredRole) == who || deref(a.RequiredActor) == who) {
				return a
			}
		}
		t.Fatalf("%s waits for nobody as %s: %+v", version, who, e.rows(dataset))
		return model.AwaitingApproval{}
	}
	approve := func(version, who, token string) {
		t.Helper()
		e.want(http.StatusOK, "POST", decidePath(open(version, who).ID), token, model.DecideApprovalInput{Verdict: "approve", Revision: version}, nil)
	}
	approve("v1", "journalists", e.person["journalists"])
	reasons(all[0], all[2])

	e.submit(dataset, "d2")
	if g := e.gate(dataset, ""); g.Allowed || len(g.Reasons) != 3 {
		t.Fatalf("gate of the next version = %+v", g)
	}
	in.Role, in.Actor = "journalists", ""
	e.want(http.StatusOK, "POST", "/api/v1/approvals", e.crew, in, nil)
	e.want(http.StatusOK, "POST", withdrawPath(open("v2", "journalists").ID), e.crew, model.WithdrawApprovalInput{Reason: "done"}, nil)
	approve("v2", "editors", e.person["editors"])
	reasons(all[2])
	e.submit(dataset, "d3")
	if g := e.gate(dataset, ""); g.Allowed || len(g.Reasons) != 2 {
		t.Fatalf("gate after the withdrawal = %+v, want the editors and Sol", g)
	}
	approve("v3", "sol", e.person["science-leads"])
	reasons(all[0])
	approve("v3", "editors", e.person["editors"])
	e.publish(dataset, "")
}

// TestAskByHandRaces: of two people asking the same role at once, one asks and
// the other is told of it; two who ask different roles both get their own.
func TestAskByHandRaces(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.submit(dataset, "d1")
	createProject(t, e.st, "plain")
	doc := createDocViaAPI(t, e.h, e.admin, model.CreateDocInput{Project: "plain", Kind: "spec", Number: 1, Slug: "001-pump", Body: reviewSpecBody})
	seedAwaitingPRApproval(t, e.st, "acme/site#7", "Ship it")
	for i := range signoffRaces {
		task := createTaskViaAPI(t, e.h, e.admin, map[string]any{"project": "plain", "title": fmt.Sprint("Task ", i), "priority": "low", "kind": "chore"})["id"].(string)
		for _, on := range []struct{ kind, id string }{
			{"deliverable", e.id[dataset]}, {"doc", model.DocEntityID(doc.ID)}, {"task", task}, {"pr", "acme/site#7"},
		} {
			ask := func(role string) func() int {
				return e.post("/api/v1/approvals", e.admin, model.RequireApprovalInput{EntityKind: on.kind, EntityID: on.id, Role: fmt.Sprint(role, i)})
			}
			if codes := raceCodes(ask("one"), ask("two"), ask("one"), ask("two")); !slices.Equal(codes, []int{200, 200, 201, 201}) {
				t.Fatalf("round %d on a %s: %v", i, on.kind, codes)
			}
		}
	}
	if got := queryString(t, e.st, `SELECT count(*) || ' ' || count(DISTINCT (entity_id, required_role)) || ' ' || count(DISTINCT (entity_id, lane)) FROM approvals WHERE created_by = 'alice'`); got != "160 160 160" {
		t.Errorf("rows, asked and lanes = %s, want 160 of each", got)
	}
}
