package api_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// These tests cover the two editorial sign-offs on an idea (WL-REQ-1609,
// WL-REQ-1610). intake_test.go holds the people and the way there.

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
		if rr.Code != http.StatusConflict || !strings.Contains(errorText(rr), "changed after you read it") {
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
	it.decided(before, "sig", "science-lead", "approve", "")
}

// TestAnybodyAddsFactsUnderSignOff: no rule says who may record what was found
// (WL-REQ-1609, WL-REQ-1799, WL-REQ-1800). While the sign-offs are open a source
// or a finding moves the dossier to a new revision and both are asked for again,
// whoever recorded it.
func TestAnybodyAddsFactsUnderSignOff(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	it.tokens["otto"] = humanToken(t, it.st, "otto", "Otto", nil)
	c := it.editorial("RIVERS")
	id, idea := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID
	source := map[string]any{"name": "Dam list", "type": "link", "status": "draft"}
	add := func() string {
		t.Helper()
		var d model.ProjectDocument
		decodeBody(t, it.do("sam", "POST", idea+"/sources", source), http.StatusCreated, &d)
		return "/api/v1/documents/" + d.ID
	}
	for n, who := range []string{"otto", "edda", "bot", "ada", "sam"} {
		changed, removed := add(), add()
		c = it.get(id)
		for _, w := range []struct {
			method, path string
			body         any
		}{
			{"POST", idea + "/sources", source},
			{"PATCH", changed, map[string]any{"status": "final"}},
			{"DELETE", removed, nil},
			{"POST", idea + "/litmus-tests", map[string]any{"date": "2026-10-06"}},
			{"PUT", idea + "/pre-research", map[string]any{"date": fmt.Sprintf("2026-10-1%d", n)}},
		} {
			if rr := it.do(who, w.method, w.path, w.body); rr.Code/100 != 2 {
				t.Fatalf("%s: %s %s = %d: %s", who, w.method, w.path, rr.Code, rr.Body)
			}
			after := it.get(id)
			it.at(after, model.IntakeEditorial, model.StepSignOff)
			open := 0
			for _, a := range after.Approvals {
				if a.State == "awaiting" && a.SubjectRevision == after.Revision {
					open++
				}
			}
			if after.Revision == c.Revision || open != 2 {
				t.Errorf("%s: %s %s left %s -> %s with %d sign-offs open, want a new revision and both", who, w.method, w.path, c.Revision, after.Revision, open)
			}
			c = after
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
	it.refused(id, "edda", "POST", path, model.DecideApprovalInput{Verdict: "approve", Revision: "ev1"}, 409, "changed after you read it")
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
	it.decided(c, "sig", "science-lead", "approve", "")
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
	it.decided(c, "sig", "science-lead", "approve", "")
}
