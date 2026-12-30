package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests cover the two editorial sign-offs on an idea and the project
// they create together (WL-REQ-1609, WL-REQ-1610). intake_test.go holds the
// people and the way there.

// TestNewFactAsksForSignOffAgain records each kind of fact under one given
// and one open sign-off. The open one moves to the new dossier, the given one
// stays behind as history, and its lane is asked again.
func TestNewFactAsksForSignOffAgain(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	id, idea := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID
	var source model.ProjectDocument
	decodeBody(t, it.do("rob", "POST", idea+"/sources",
		map[string]any{"name": "Dam list", "type": "link", "status": "draft"}), http.StatusCreated, &source)

	var kept model.ProjectDocument
	decodeBody(t, it.do("rob", "POST", idea+"/sources",
		map[string]any{"name": "Dams", "url": "https://example.org/dams", "type": "link", "status": "draft"}), http.StatusCreated, &kept)

	renamed := proposal("RIVERS")
	renamed.Name = "Rivers and dams"
	for _, fact := range []struct {
		typ, who, method, path string
		body                   any
	}{
		{"idea.updated", "ada", "PATCH", idea, map[string]any{"body": "Who dams them now?"}},
		{"idea.finding_recorded", "rob", "POST", idea + "/litmus-tests", map[string]any{"date": "2026-10-05"}},
		{"idea.finding_recorded", "sam", "PUT", idea + "/pre-research", map[string]any{"date": "2026-10-05"}},
		{"document.registered", "rob", "POST", idea + "/sources", map[string]any{"name": "n", "type": "link", "status": "draft"}},
		{"document.updated", "rob", "PATCH", "/api/v1/documents/" + source.ID, map[string]any{"status": "final"}},
		{"document.removed", "rob", "DELETE", "/api/v1/documents/" + source.ID, nil},
		{"intake.proposal_changed", "sam", "PUT", "/api/v1/intake/" + id + "/proposal", renamed},
		{"task.assigned", "sam", "POST", "/api/v1/tasks/" + id + "/assign", map[string]any{"assignee": "rob"}},
	} {
		before := it.get(id)
		it.decided(before, "edda", "editor", "approve", "")
		c = it.ok(id, fact.who, fact.method, fact.path, fact.body)
		last := c.Facts[len(c.Facts)-1]
		if c.Revision == before.Revision || last.Type != fact.typ || last.Actor != fact.who || last.Revision != c.Revision {
			t.Errorf("%s: revision %s -> %s, last fact %+v", fact.typ, before.Revision, c.Revision, last)
		}
		it.at(c, model.IntakeEditorial, model.StepSignOff)
		for _, lane := range []string{"editor", "science-lead"} {
			if a := it.signOff(c, lane); a.State != "awaiting" {
				t.Errorf("%s: %s sign-off = %s at %s, want it asked again", fact.typ, lane, a.State, c.Revision)
			}
		}
		if a := it.signOff(asOf(c, before.Revision), "editor"); a.State != "approved" {
			t.Errorf("%s: the earlier approval = %+v, want it kept", fact.typ, a)
		}
		// What sig read a moment ago is not what is there now.
		rr := it.do("sig", "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, "science-lead").ID),
			model.DecideApprovalInput{Verdict: "approve", Revision: before.Revision})
		if rr.Code != http.StatusConflict || !strings.Contains(errorText(rr), "read the current version") {
			t.Errorf("%s: deciding on the old dossier = %d %s, want 409", fact.typ, rr.Code, rr.Body)
		}
	}

	// Saving what is already there is no fact: nobody is asked twice.
	it.decided(c, "edda", "editor", "approve", "")
	before := it.get(id)
	for _, same := range []struct {
		who, method, path string
		body              any
	}{
		{"ada", "PATCH", idea, map[string]any{"body": "Who dams them now?"}},
		{"rob", "PUT", "/api/v1/intake/" + id + "/proposal", renamed},
		{"rob", "POST", "/api/v1/tasks/" + id + "/assign", nil},
		{"rob", "PUT", idea + "/pre-research", map[string]any{"date": "2026-10-05"}},
		{"rob", "PATCH", "/api/v1/documents/" + kept.ID, map[string]any{"name": " Dams ", "url": "https://example.org/dams "}},
		{"rob", "PATCH", "/api/v1/documents/" + kept.ID, map[string]any{}},
	} {
		if after := it.ok(id, same.who, same.method, same.path, same.body); after.Revision != before.Revision {
			t.Errorf("%s %s moved the dossier %s -> %s", same.method, same.path, before.Revision, after.Revision)
		}
	}
	if out := it.decided(before, "sig", "science-lead", "approve", ""); out.PromotedTo != "rivers" {
		t.Fatalf("promoted to %q, want rivers", out.PromotedTo)
	}
}

// TestSourcesUnderSignOff: a source or a finding asks for both sign-offs again,
// so while they are open only those who carry the idea can write one.
func TestSourcesUnderSignOff(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	it.tokens["otto"] = humanToken(t, it.st, "otto", "Otto", nil)
	c := it.adopted()
	id, idea := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID
	source := map[string]any{"name": "Dam list", "type": "link", "status": "draft"}

	// Until then anybody can help.
	var d model.ProjectDocument
	decodeBody(t, it.do("otto", "POST", idea+"/sources", source), http.StatusCreated, &d)
	c = it.atGate2(it.get(id))
	it.ok(id, "otto", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-03"})
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")})
	it.decided(c, "edda", "editor", "approve", "")

	const says = "Only sam, who adopted it, its author ada and people on the Crew of its project"
	document := "/api/v1/documents/" + d.ID
	writes := []struct {
		method, path string
		body         any
	}{
		{"POST", idea + "/sources", source},
		{"PATCH", document, map[string]any{"status": "final"}},
		{"PATCH", document, map[string]any{}},
		{"POST", idea + "/litmus-tests", map[string]any{"date": "2026-10-06"}},
		{"PUT", idea + "/pre-research", map[string]any{"date": "2026-10-06"}},
		{"DELETE", document, nil},
	}
	for _, who := range []string{"otto", "edda", "bot"} {
		for _, w := range writes {
			it.refused(id, who, w.method, w.path, w.body, 403, says)
		}
	}
	if rr := openReq(it.h, "POST", idea+"/sources", `{"name":"x","type":"link","status":"draft"}`); rr.Code != 403 || !strings.Contains(errorText(rr), says) {
		t.Errorf("somebody without a login adds a source = %d: %s", rr.Code, rr.Body)
	}
	for i, who := range []string{"ada", "sam", "rob", "ada", "sam", "rob"} {
		if w := writes[i]; it.do(who, w.method, w.path, w.body).Code/100 != 2 {
			t.Errorf("%s: %s %s is refused", who, w.method, w.path)
		}
	}
}

// TestSourceNeedsATitleOrAnAddress: an empty row is no source.
func TestSourceNeedsATitleOrAnAddress(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	id, sources := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID+"/sources"
	row := func(name, url string) map[string]any {
		return map[string]any{"name": name, "url": url, "type": "link", "status": "draft"}
	}
	const says, address = "Give this source a title or an address", "https://example.org/dams"
	it.refused(id, "sam", "POST", sources, row("", ""), 400, says)
	it.refused(id, "sam", "POST", sources, row(" ", "\t"), 400, says)
	var d model.ProjectDocument
	decodeBody(t, it.do("sam", "POST", sources, row("", " "+address)), http.StatusCreated, &d)
	if d.Name != address || d.URL != address {
		t.Errorf("a source with only an address = %q at %q, want the address as its title", d.Name, d.URL)
	}
	document := "/api/v1/documents/" + d.ID
	it.refused(id, "sam", "PATCH", document, map[string]any{"name": "", "url": " "}, 400, says)
	decodeBody(t, it.do("sam", "PATCH", document, map[string]any{"name": "Dam list", "url": ""}), http.StatusOK, &d)
	it.refused(id, "sam", "PATCH", document, map[string]any{"name": " "}, 400, says)
	if d.Name != "Dam list" || d.URL != "" {
		t.Errorf("a source with only a title = %q at %q", d.Name, d.URL)
	}
}

// TestDossierKeepsItsText: deriving references rewrites no idea behind the
// backs of those who sign it off.
func TestDossierKeepsItsText(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	cited := createTaskViaAPI(t, it.h, it.tokens["admin"], map[string]any{"project": "intake", "title": "Count dams", "priority": "medium", "kind": "feature"})["id"].(string)
	link := "Needs https://lode.example/" + cited + " first."
	c := it.adopted()
	id := c.Task.ID
	it.ok(id, "ada", "PATCH", "/api/v1/ideas/"+c.Idea.ID, map[string]any{"body": link + " See " + cited + "."})
	c = it.atGate2(it.get(id))
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")})
	it.decided(c, "edda", "editor", "approve", "")
	before := it.get(id)

	var report model.RefDeriveReport
	decodeBody(t, it.do("rob", "POST", "/api/v1/projects/intake/refs/derive", model.RefDeriveParams{Kind: "task", Refs: []string{id}}), http.StatusOK, &report)
	if after := it.get(id); after.Task.Body != before.Task.Body || after.Idea.Body != before.Idea.Body || after.Revision != before.Revision {
		t.Errorf("derive turned the text of %s into\n%s\n%s\nfrom\n%s\n%s: %+v", before.Revision, after.Task.Body, after.Idea.Body, before.Task.Body, before.Idea.Body, report)
	}
	if len(report.Nodes) != 1 || report.Nodes[0].Error != "" || report.Nodes[0].Rewrites != 0 {
		t.Errorf("derive reports %+v, want the idea read and not rewritten", report.Nodes)
	}
}

// asOf is c as if revision were the current one, to look up its sign-offs.
func asOf(c model.IntakeCandidate, revision string) model.IntakeCandidate {
	c.Revision = revision
	return c
}

// TestWhoSignsOffAnIdea tries everybody who may not.
func TestWhoSignsOffAnIdea(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	// Each has both roles, so only what they did with the idea refuses them.
	roles := []string{"editors", "science-leads"}
	for _, id := range []string{"ada", "sam", "rob"} {
		it.tokens[id] = humanToken(t, it.st, id, "", roles)
	}
	c := it.editorial("RIVERS")
	id := c.Task.ID
	path := fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, "editor").ID)
	approve := model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision}

	it.refused(id, "edda", "POST", path, model.DecideApprovalInput{Verdict: "approve"}, 422, "")
	it.refused(id, "edda", "POST", path, model.DecideApprovalInput{Verdict: "approve", Revision: "ev1"}, 409, "read the current version")
	for _, verdict := range []string{"reject", "request_changes"} {
		it.refused(id, "edda", "POST", path, model.DecideApprovalInput{Verdict: verdict, Revision: c.Revision, Note: " "}, 422, "say why")
	}
	it.refused(id, "sig", "POST", path, approve, 403, "needs a role you do not hold")
	it.refused(id, "admin", "POST", path, approve, 403, "")
	it.refused(id, "ada", "POST", path, approve, 403, "your own idea")
	it.refused(id, "sam", "POST", path, approve, 403, "You took this idea through Selection")
	it.refused(id, "bot", "POST", path, approve, 403, "")

	// Handing the idea on does not make its former adopter a judge of it, and
	// the new one is no judge either.
	c = it.ok(id, "sam", "POST", "/api/v1/tasks/"+id+"/assign", map[string]any{"assignee": "rob"})
	approve.Revision = c.Revision
	it.refused(id, "sam", "POST", path, approve, 403, "You recorded a gate on this idea")
	it.refused(id, "rob", "POST", path, approve, 403, "You took this idea through Selection")

	// One person, one lane.
	it.decided(c, "both", "editor", "approve", "")
	path = fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, "science-lead").ID)
	it.refused(id, "both", "POST", path, approve, 403, "The two have to come from two people")
	if out := it.decided(c, "sig", "science-lead", "approve", ""); out.PromotedTo != "rivers" {
		t.Fatalf("promoted to %q", out.PromotedTo)
	}
}

// TestFormerAdopterIsNoJudge: whoever once adopted an idea cannot sign it off,
// also when they handed it on before they did anything with it.
func TestFormerAdopterIsNoJudge(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.pitch()
	id := c.Task.ID
	it.ok(id, "both", "POST", "/api/v1/tasks/"+id+"/assign", nil)
	it.ok(id, "both", "POST", "/api/v1/tasks/"+id+"/unassign", nil)
	c = it.ok(id, "both", "POST", "/api/v1/tasks/"+id+"/assign", map[string]any{"assignee": "sam"})
	for lane, who := range map[string]string{"editor": "edda", "science-lead": "sig"} {
		if got := signers(c)[lane]; !slices.Equal(got, []string{who}) {
			t.Errorf("who can sign as %s = %v, want %s alone", lane, got, who)
		}
	}
	c = it.atGate2(c)
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")})
	for _, lane := range []string{"editor", "science-lead"} {
		it.refused(id, "both", "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, lane).ID),
			model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision}, 403, "You adopted this idea before")
	}
	it.decided(c, "edda", "editor", "approve", "")
	if out := it.decided(c, "sig", "science-lead", "approve", ""); out.PromotedTo != "rivers" {
		t.Fatalf("promoted to %q", out.PromotedTo)
	}
}

// TestEditorialRejectionStartsARound sends an idea back, takes it through a
// second round and then has the adopter close it.
func TestEditorialRejectionStartsARound(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"reject", "request_changes"} {
		it := newIntakeTest(t)
		c := it.editorial("RIVERS")
		id, idea, intake := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID, "/api/v1/intake/"+c.Task.ID
		first := it.signOff(c, "editor")
		it.decided(c, "edda", "editor", verdict, "too wide")

		back := it.get(id)
		it.at(back, model.IntakeSelection, model.StepLitmus)
		if back.Round != 2 || len(back.Approvals) != 1 || back.Approvals[0].ID != first.ID ||
			back.Approvals[0].State == "approved" || back.Approvals[0].State == "awaiting" || back.Gate1.Key != "gate1-2" ||
			back.Idea.Intake.PreResearchAuthorized || back.Idea.Intake.Decision != "" {
			t.Fatalf("after %s: %+v", verdict, back)
		}
		withdrawn := storeEventsOfType(t, it.st, "approval.withdrawn", 1)
		if len(withdrawn) != 1 || !strings.Contains(string(withdrawn[0].Payload), "editorial/science-lead") {
			t.Errorf("withdrawn = %+v, want the science lead's row", withdrawn)
		}
		if rr := it.do("sig", "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, "science-lead").ID),
			model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision}); rr.Code != http.StatusNotFound {
			t.Errorf("deciding the withdrawn row = %d %s, want 404", rr.Code, rr.Body)
		}
		if rr := it.do("edda", "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", first.ID),
			model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision}); rr.Code != http.StatusConflict {
			t.Errorf("taking the refusal back = %d %s, want 409", rr.Code, rr.Body)
		}

		// Round 1's findings do not count, for either gate.
		it.refused(id, "sam", "POST", intake+"/gate1", map[string]any{"value": "yes"}, 409, "Record a litmus test for this round")
		it.refused(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-09"}, 409, "Pre-research starts")
		it.ok(id, "sam", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-09"})
		it.ok(id, "sam", "POST", intake+"/gate1", map[string]any{"value": "yes"})
		it.refused(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")}, 409, "Record the pre-research findings")
		it.refused(id, "sam", "POST", intake+"/close", nil, 400, "")
		it.refused(id, "sam", "POST", intake+"/close", map[string]any{"reason": " "}, 422, "Say why")
		it.refused(id, "rob", "POST", intake+"/close", map[string]any{"reason": "x"}, 403, "only sam")

		if verdict == "reject" {
			c = it.ok(id, "sam", "POST", intake+"/close", map[string]any{"reason": "no longer news"})
			it.at(c, model.IntakeKilled, model.StepDone)
			continue
		}
		it.ok(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-10"})
		c = it.ok(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")})
		it.refused(id, "sam", "POST", intake+"/close", map[string]any{"reason": "x"}, 409, "are deciding on this idea")
		it.decided(c, "edda", "editor", "approve", "")
		if out := it.decided(c, "sig", "science-lead", "approve", ""); out.PromotedTo != "rivers" {
			t.Fatalf("round 2 promoted to %q", out.PromotedTo)
		}
	}
}

// TestRefusedPromotionLeavesNothing takes the proposed key away before the
// second sign-off. Neither the project nor the sign-off is recorded, and the
// adopter gets out of it by changing the key.
func TestRefusedPromotionLeavesNothing(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	id := c.Task.ID
	it.decided(c, "edda", "editor", "approve", "")
	if err := it.st.CreateProject(t.Context(), "elsewhere", "Elsewhere", "RIVERS"); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, "science-lead").ID)
	it.refused(id, "sig", "POST", path, model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision}, 409,
		"Another project already uses the key RIVERS. The adopter has to choose another key")
	if a := it.signOff(it.get(id), "science-lead"); a.State != "awaiting" {
		t.Fatalf("sign-off after a refused promotion = %s, want awaiting", a.State)
	}
	var left int
	it.scan(&left, `SELECT (SELECT count(*) FROM projects WHERE id = 'rivers') + (SELECT count(*) FROM entity_edges WHERE rel = 'seeded_by')
		+ (SELECT count(*) FROM events WHERE type = 'intake.promoted') + (SELECT count(*) FROM milestones)`)
	if left != 0 {
		t.Fatalf("a refused promotion left %d rows", left)
	}

	c = it.ok(id, "sam", "PUT", "/api/v1/intake/"+id+"/proposal", proposal("DAMS"))
	it.decided(c, "edda", "editor", "approve", "")
	if out := it.decided(c, "sig", "science-lead", "approve", ""); out.PromotedTo != "dams" {
		t.Fatalf("promoted to %q, want dams", out.PromotedTo)
	}
}

// TestSignOffFromTheReviewsPage decides through the cockpit's form, which
// binds the decision to the version the page showed and promotes too.
func TestSignOffFromTheReviewsPage(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	createProject(t, st, "intake")
	it := &intakeTest{T: t, st: st, h: h, tokens: map[string]string{}}
	for _, id := range []string{"ada", "sam", "rob"} {
		it.tokens[id] = humanToken(t, st, id, "", nil)
	}
	store.SeedCrewForTests(t, st, "intake", "ada", "sam")
	i, err := st.CreateIdea(t.Context(), "ada", model.CreateIdeaInput{Title: "Rivers", Type: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if i, err = st.ShareIdea(t.Context(), "ada", i.ID, "intake"); err != nil {
		t.Fatal(err)
	}
	it.atGate2(it.ok(i.Task, "sam", "POST", "/api/v1/tasks/"+i.Task+"/assign", nil))
	c := it.ok(i.Task, "sam", "POST", "/api/v1/intake/"+i.Task+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")})

	form := func(who, group, lane string, fields url.Values) *httptest.ResponseRecorder {
		session := sessionFor(t, h, iss, map[string]any{"preferred_username": who, "name": who, "groups": []string{"user", group}})
		req := httptest.NewRequest("POST", fmt.Sprintf("/approvals/%d/decide", it.signOff(c, lane).ID), strings.NewReader(fields.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "wl_session", Value: session})
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}
	for want, fields := range map[int]url.Values{
		http.StatusConflict:            {"decision": {"approve"}, "revision": {"ev1"}},
		http.StatusUnprocessableEntity: {"decision": {"reject"}, "revision": {c.Revision}},
	} {
		if rr := form("edda", "editors", "editor", fields); rr.Code != want {
			t.Errorf("form %v = %d %s, want %d", fields, rr.Code, rr.Body, want)
		}
	}
	approve := url.Values{"decision": {"approve"}, "revision": {c.Revision}}
	if rr := form("edda", "editors", "editor", approve); rr.Code != http.StatusSeeOther {
		t.Fatalf("editor = %d %s", rr.Code, rr.Body)
	}
	if rr := form("sig", "science-leads", "science-lead", approve); rr.Code != http.StatusSeeOther {
		t.Fatalf("science lead = %d %s", rr.Code, rr.Body)
	}
	if c = it.get(i.Task); c.PromotedTo != "rivers" {
		t.Fatalf("after both forms: %+v", c)
	}
}

// race runs every act at once and returns their responses in order.
func race(acts ...func() *httptest.ResponseRecorder) []*httptest.ResponseRecorder {
	out := make([]*httptest.ResponseRecorder, len(acts))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, act := range acts {
		wg.Go(func() {
			<-start
			out[i] = act()
		})
	}
	close(start)
	wg.Wait()
	return out
}

// TestBothSignOffsAtOnce: two approvers press approve in the same moment, each
// twice. Exactly one project exists afterwards, and one answer names it.
func TestBothSignOffsAtOnce(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	approve := func(who, lane string) func() *httptest.ResponseRecorder {
		path := fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, lane).ID)
		return func() *httptest.ResponseRecorder {
			return it.do(who, "POST", path, model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision})
		}
	}
	rrs := race(approve("edda", "editor"), approve("sig", "science-lead"), approve("edda", "editor"), approve("sig", "science-lead"))
	ok, promoted := 0, 0
	for _, rr := range rrs {
		switch rr.Code {
		case http.StatusOK:
			ok++
			if strings.Contains(rr.Body.String(), `"promoted_to":"rivers"`) {
				promoted++
			}
		case http.StatusConflict:
		default:
			t.Errorf("an approval = %d %s, want 200 or 409", rr.Code, rr.Body)
		}
	}
	if ok != 2 || promoted != 1 {
		t.Errorf("%d approvals counted and %d promoted, want 2 and 1", ok, promoted)
	}
	c = it.get(c.Task.ID)
	it.at(c, model.IntakePromoted, model.StepDone)
	it.checkProject(c.Task.ID)
}

// TestNewFactRacesTheLastSignOff: whichever lands first, no project is ever
// created from a dossier that holds a fact its approvers did not see.
func TestNewFactRacesTheLastSignOff(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	id := c.Task.ID
	it.decided(c, "edda", "editor", "approve", "")
	path := fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, "science-lead").ID)
	rrs := race(
		func() *httptest.ResponseRecorder {
			return it.do("sig", "POST", path, model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision})
		},
		func() *httptest.ResponseRecorder {
			return it.do("ada", "PATCH", "/api/v1/ideas/"+c.Idea.ID, map[string]any{"title": "Lakes"})
		},
		func() *httptest.ResponseRecorder {
			return it.do("rob", "POST", "/api/v1/ideas/"+c.Idea.ID+"/litmus-tests", map[string]any{"date": "2026-10-20"})
		})
	signed, facts := rrs[0].Code == http.StatusOK, 0
	for _, rr := range rrs[1:] {
		if rr.Code/100 == 2 {
			facts++
		} else if rr.Code != http.StatusConflict {
			t.Errorf("a fact = %d %s, want it recorded or 409", rr.Code, rr.Body)
		}
	}
	if !signed && rrs[0].Code != http.StatusConflict {
		t.Fatalf("the sign-off = %d %s, want 200 or 409", rrs[0].Code, rrs[0].Body)
	}
	after := it.get(id)
	if len(after.Facts) != len(c.Facts)+facts {
		t.Errorf("%d facts answered 2xx, but the dossier grew from %d to %d", facts, len(c.Facts), len(after.Facts))
	}
	for i := 1; i < len(after.Facts); i++ {
		if after.Facts[i-1].Revision == after.Facts[i].Revision {
			t.Errorf("two facts share %s", after.Facts[i].Revision)
		}
	}
	if signed {
		if after.PromotedTo != "rivers" || after.Revision != c.Revision || facts != 0 {
			t.Fatalf("signed at %s with %d facts, stands at %s: %+v", c.Revision, facts, after.Revision, after.PromotedTo)
		}
		return
	}
	if facts == 0 || after.PromotedTo != "" || after.Revision == c.Revision {
		t.Fatalf("not signed, %d facts, stands at %s promoted to %q", facts, after.Revision, after.PromotedTo)
	}
	for _, lane := range []string{"editor", "science-lead"} {
		if a := it.signOff(after, lane); a.State != "awaiting" {
			t.Errorf("%s at %s = %s, want it asked again", lane, after.Revision, a.State)
		}
	}
}

// TestTwoPromotionsWantOneKey: two ideas propose the same key and get their
// last sign-off at once. One becomes the project, the other keeps waiting.
func TestTwoPromotionsWantOneKey(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	cs := []model.IntakeCandidate{it.editorial("RIVERS"), it.editorial("RIVERS")}
	acts := make([]func() *httptest.ResponseRecorder, len(cs))
	for i, c := range cs {
		it.decided(c, "edda", "editor", "approve", "")
		path := fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, "science-lead").ID)
		acts[i] = func() *httptest.ResponseRecorder {
			return it.do("sig", "POST", path, model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision})
		}
	}
	won := 0
	for i, rr := range race(acts...) {
		after := it.get(cs[i].Task.ID)
		switch rr.Code {
		case http.StatusOK:
			won++
			it.at(after, model.IntakePromoted, model.StepDone)
			it.checkProject(after.Task.ID)
		case http.StatusConflict:
			if !strings.Contains(errorText(rr), "already uses the key RIVERS") {
				t.Errorf("the other = %s", rr.Body)
			}
			it.at(after, model.IntakeEditorial, model.StepSignOff)
			if a := it.signOff(after, "science-lead"); a.State != "awaiting" {
				t.Errorf("the other's sign-off = %s, want awaiting", a.State)
			}
		default:
			t.Errorf("a promotion = %d %s, want 200 or 409", rr.Code, rr.Body)
		}
	}
	if won != 1 {
		t.Fatalf("%d of two promotions got the key, want 1", won)
	}
}

// TestPromotedPiecesStayPut: the milestones and deliverables that came with
// the sign-offs cannot be deleted, renamed or moved, by the lead or by an
// administrator. What the Crew adds beside them can.
func TestPromotedPiecesStayPut(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	it.decided(c, "edda", "editor", "approve", "")
	if out := it.decided(c, "sig", "science-lead", "approve", ""); out.PromotedTo != "rivers" {
		t.Fatalf("promoted to %q", out.PromotedTo)
	}
	var plan model.MilestoneListResponse
	decodeBody(t, it.do("sam", "GET", "/api/v1/projects/rivers/milestones", nil), http.StatusOK, &plan)
	var pieces model.DeliverableListResponse
	decodeBody(t, it.do("sam", "GET", "/api/v1/projects/rivers/deliverables", nil), http.StatusOK, &pieces)
	if len(plan.Milestones) == 0 || len(pieces.Deliverables) != 5 {
		t.Fatalf("promoted plan = %+v %+v", plan, pieces)
	}
	var extra model.Milestone
	decodeBody(t, it.do("sam", "POST", "/api/v1/projects/rivers/milestones", model.CreateMilestoneInput{Title: "Fieldwork"}), http.StatusCreated, &extra)

	kept := func(who, method, path string, body any) {
		t.Helper()
		rr := it.do(who, method, path, body)
		if rr.Code != http.StatusConflict || !strings.Contains(errorText(rr), "nobody can delete, rename or move it") {
			t.Errorf("%s %s %s %+v = %d: %s", who, method, path, body, rr.Code, rr.Body)
		}
	}
	for _, who := range []string{"sam", "admin"} {
		for i, m := range plan.Milestones {
			kept(who, "DELETE", "/api/v1/milestones/"+m.ID, nil)
			kept(who, "DELETE", "/api/v1/milestones/"+m.ID+"?cascade=true", nil)
			kept(who, "POST", "/api/v1/refs/rename", model.RefRenameInput{From: m.ID, To: fmt.Sprint("RIVERS-MILE-9", i)})
			kept(who, "POST", "/api/v1/refs/rename", model.RefRenameInput{From: m.ID, Project: "INTAKE"})
		}
		for i, d := range pieces.Deliverables {
			if d.Label == "" {
				t.Errorf("%s declares no label", d.Name)
			}
			kept(who, "PATCH", "/api/v1/deliverables/"+d.ID, map[string]any{"milestone": ""})
			kept(who, "PATCH", "/api/v1/deliverables/"+d.ID, map[string]any{"milestone": extra.ID})
			kept(who, "POST", "/api/v1/refs/rename", model.RefRenameInput{From: d.ID, To: fmt.Sprint("RIVERS-DEL-9", i)})
			kept(who, "POST", "/api/v1/refs/rename", model.RefRenameInput{From: d.ID, Project: "INTAKE"})
		}
	}

	// Beside them, the Crew arranges its own.
	var own model.Deliverable
	decodeBody(t, it.do("sam", "POST", "/api/v1/projects/rivers/deliverables", model.CreateDeliverableInput{Name: "Map of the dams"}), http.StatusCreated, &own)
	for _, act := range []struct {
		method, path string
		body         any
	}{
		{"PATCH", "/api/v1/deliverables/" + own.ID, map[string]any{"milestone": plan.Milestones[0].ID}},
		{"PATCH", "/api/v1/deliverables/" + own.ID, map[string]any{"milestone": extra.ID}},
		{"POST", "/api/v1/refs/rename", model.RefRenameInput{From: own.ID, To: "RIVERS-DEL-90"}},
		{"DELETE", "/api/v1/milestones/" + extra.ID + "?cascade=true", nil},
	} {
		if rr := it.do("sam", act.method, act.path, act.body); rr.Code != http.StatusOK {
			t.Errorf("sam %s %s = %d: %s", act.method, act.path, rr.Code, rr.Body)
		}
	}
}
