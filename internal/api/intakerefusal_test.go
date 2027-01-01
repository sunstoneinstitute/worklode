package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// What follows when an Editor or the Science Lead refuses an idea: the role that
// refused owns the next move (WL-REQ-1609).

const (
	editorsTurn = "The Editor sent this back. An Editor says what happens next: revise, park or close."
	leadsTurn   = "The Science Lead sent this back. The Science Lead says what happens next: revise, park or close."
)

// move is one of the three moves on an idea that was sent back.
func (it *intakeTest) move(who, task, act, reason string) *httptest.ResponseRecorder {
	it.Helper()
	var body any
	if act != "selection" {
		body = map[string]any{"reason": reason}
	}
	return it.do(who, "POST", "/api/v1/intake/"+task+"/"+act, body)
}

// TestRefusedIdeaWaitsForTheRole: a refusal ends the round's sign-offs and
// leaves the idea in Editorial Evaluation, where only the role that refused moves
// it. A fact is no move, and none recorded before the new round counts in it.
func TestRefusedIdeaWaitsForTheRole(t *testing.T) {
	t.Parallel()
	for _, v := range []struct{ who, lane, role, verdict, other, turn, takeBack, takeBackLater string }{
		{"edda", "editor", "editors", "reject", "science-lead", editorsTurn, "already been decided", "already been decided"},
		{"sig", "science-lead", "science-leads", "request_changes", "editor", leadsTurn, leadsTurn, "back in Selection"},
	} {
		it := newIntakeTest(t)
		c := it.editorial("RIVERS")
		id, idea, intake := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID, "/api/v1/intake/"+c.Task.ID
		first, other := it.signOff(c, v.lane), it.signOff(c, v.other)
		it.decided(c, v.who, v.lane, v.verdict, "Too wide.")

		back := it.get(id)
		it.at(back, model.IntakeEditorial, model.StepRefused)
		r := back.Refusal
		if r == nil || r.Lane != "editorial/"+v.lane || r.Role != v.role || r.By != v.who || r.Reason != "Too wide." || r.At.IsZero() || r.Parked != nil {
			t.Fatalf("refusal = %+v", r)
		}
		if back.Round != 1 || len(back.Gates) != len(c.Gates) || len(back.Approvals) != 1 || back.Approvals[0].ID != first.ID ||
			back.Ended != nil || back.Revision != c.Revision {
			t.Fatalf("after %s: %+v", v.verdict, back)
		}
		withdrawn := storeEventsOfType(t, it.st, "approval.withdrawn", 1)
		if len(withdrawn) != 1 || !strings.Contains(string(withdrawn[0].Payload), "editorial/"+v.other) {
			t.Errorf("withdrawn = %+v, want the %s's row", withdrawn, v.other)
		}
		// The first refusal decides who owns the move.
		if rr := it.do("both", "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", other.ID),
			model.DecideApprovalInput{Verdict: "reject", Revision: c.Revision, Note: "Me too."}); rr.Code != http.StatusConflict ||
			!strings.Contains(rr.Body.String(), "so this sign-off is no longer asked for: “Too wide.”") {
			t.Errorf("deciding the withdrawn row = %d %s, want 409 and why", rr.Code, rr.Body)
		}
		it.refused(id, v.who, "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", first.ID),
			model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision}, 409, v.takeBack)

		// Nobody else moves it, and nobody answers a gate: everybody reads whose turn it is.
		strangers := []string{"sam", "ada", "rob", "admin", "bot", map[string]string{"edda": "sig", "sig": "edda"}[v.who]}
		for _, who := range strangers {
			it.refused(id, who, "POST", intake+"/selection", nil, 403, v.turn)
			it.refused(id, who, "POST", intake+"/park", map[string]any{"reason": "x"}, 403, v.turn)
			it.refused(id, who, "POST", intake+"/close", map[string]any{"reason": "x"}, 403, v.turn)
		}
		for _, who := range append(strangers, v.who) {
			it.refused(id, who, "POST", intake+"/gate1", map[string]any{"value": "yes"}, 403, v.turn)
			it.refused(id, who, "POST", intake+"/gate2", model.Gate2Input{Picked: "stop"}, 403, v.turn)
		}
		it.refused(id, "sam", "DELETE", idea, nil, 409, "can close it")

		// Facts stay open to everybody, and none of them asks for a sign-off again.
		for who, fact := range map[string]func(who string) *httptest.ResponseRecorder{
			"rob": func(who string) *httptest.ResponseRecorder {
				return it.do(who, "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-20"})
			},
			"ada": func(who string) *httptest.ResponseRecorder {
				return it.do(who, "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-20"})
			},
			"sam": func(who string) *httptest.ResponseRecorder {
				return it.do(who, "PUT", intake+"/proposal", proposal("RIVERS2"))
			},
			"bot": func(who string) *httptest.ResponseRecorder {
				return it.do(who, "POST", idea+"/sources", map[string]any{"name": "Dam list", "type": "link", "status": "draft", "url": "https://example.org/dams"})
			},
		} {
			before := it.get(id)
			if rr := fact(who); rr.Code/100 != 2 {
				t.Fatalf("%s records a fact = %d %s", who, rr.Code, rr.Body)
			}
			after := it.get(id)
			it.at(after, model.IntakeEditorial, model.StepRefused)
			if after.Revision == before.Revision || len(after.Approvals) != 1 || after.Refusal == nil || *after.Refusal != *r {
				t.Errorf("after a fact by %s: %+v", who, after)
			}
		}

		// Whoever holds the role now has it revised, also when somebody else refused.
		back = it.ok(id, "both", "POST", intake+"/selection", nil)
		it.at(back, model.IntakeSelection, model.StepLitmus)
		if back.Round != 2 || back.Refusal != nil || back.Gate1.Key != "gate1-2" || back.Task.Assignee != "sam" ||
			back.Idea.Intake.PreResearchAuthorized || back.Idea.Intake.Decision != "" {
			t.Fatalf("the new round = %+v", back)
		}
		started := storeEventsOfType(t, it.st, "intake.selection_started", 2)
		if last := string(started[len(started)-1].Payload); !strings.Contains(last, `"round": 2`) && !strings.Contains(last, `"round":2`) {
			t.Errorf("the new round is recorded as %s", last)
		}

		// The move is made: the role owns nothing any more, and only Gate 2 ends the idea.
		for _, who := range []string{v.who, "both", "sam"} {
			it.refused(id, who, "POST", intake+"/selection", nil, 409, "already started")
			it.refused(id, who, "POST", intake+"/park", map[string]any{"reason": "x"}, 409, "answers park")
			it.refused(id, who, "POST", intake+"/close", map[string]any{"reason": "x"}, 409, "answers stop")
		}
		it.refused(id, v.who, "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", first.ID),
			model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision}, 409, v.takeBackLater)

		// What was found before the new round does not count, for either gate.
		it.refused(id, "sam", "POST", intake+"/gate1", map[string]any{"value": "yes"}, 409, "Record a litmus test for this round")
		it.refused(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-21"}, 409, "Pre-research starts")
		it.ok(id, "sam", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-21"})
		it.ok(id, "sam", "POST", intake+"/gate1", map[string]any{"value": "yes"})
		it.refused(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")}, 409, "Record the pre-research findings")
		it.ok(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-22"})
		c = it.ok(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")})
		it.at(c, model.IntakeEditorial, model.StepSignOff)
		for _, act := range []string{"park", "close"} {
			it.refused(id, v.who, "POST", intake+"/"+act, map[string]any{"reason": "x"}, 409, "are deciding on this idea")
		}
		it.decided(c, "edda", "editor", "approve", "")
		if out := it.decided(c, "sig", "science-lead", "approve", ""); out.PromotedTo != "rivers" {
			t.Fatalf("round 2 promoted to %q", out.PromotedTo)
		}
	}
}

// TestRefusedAgain: the second refusal is the one that counts, and an approval
// given beside it does not carry over.
func TestRefusedAgain(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	id := c.Task.ID
	it.decided(c, "edda", "editor", "reject", "Too wide.")
	it.move("edda", id, "park", "Until March.")
	it.move("edda", id, "selection", "")
	it.atGate2(it.get(id))
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")})
	it.decided(c, "edda", "editor", "approve", "")
	it.decided(c, "sig", "science-lead", "reject", "The data has a gap.")
	c = it.get(id)
	it.at(c, model.IntakeEditorial, model.StepRefused)
	if r := c.Refusal; r.Role != "science-leads" || r.By != "sig" || r.Reason != "The data has a gap." || r.Parked != nil || c.Round != 2 {
		t.Errorf("refusal = %+v in round %d", r, c.Round)
	}
	// Whoever approved this time can sign off the next round too.
	if got := signers(c); !slices.Contains(got["editor"], "edda") || !slices.Contains(got["science-lead"], "sig") {
		t.Errorf("who can sign the next round off = %v", got)
	}
	it.refused(id, "edda", "POST", "/api/v1/intake/"+id+"/selection", nil, 403, leadsTurn)
	if c = it.ok(id, "sig", "POST", "/api/v1/intake/"+id+"/selection", nil); c.Round != 3 {
		t.Errorf("round = %d, want 3", c.Round)
	}
}

// TestParkAndClose: a parked idea waits at the same step, and its role can park
// it for another reason, revise it or close it.
func TestParkAndClose(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	id, intake := c.Task.ID, "/api/v1/intake/"+c.Task.ID
	it.decided(c, "edda", "editor", "reject", "Too wide.")

	it.refused(id, "edda", "POST", intake+"/park", nil, 400, "")
	it.refused(id, "edda", "POST", intake+"/park", map[string]any{"reason": " "}, 422, "Say why you are parking")
	it.refused(id, "edda", "POST", intake+"/close", nil, 400, "")
	it.refused(id, "edda", "POST", intake+"/close", map[string]any{"reason": " "}, 422, "Say why you are closing")

	c = it.ok(id, "edda", "POST", intake+"/park", map[string]any{"reason": " The register opens in March. "})
	it.at(c, model.IntakeEditorial, model.StepRefused)
	if p := c.Refusal.Parked; p == nil || p.By != "edda" || p.Reason != "The register opens in March." || p.At.IsZero() || c.Refusal.Reason != "Too wide." || c.Round != 1 {
		t.Fatalf("parked = %+v", c.Refusal)
	}
	if f := c.Facts[len(c.Facts)-1]; f.Type != "intake.parked" || f.Reason != "The register opens in March." {
		t.Errorf("newest fact = %+v", f)
	}
	again := it.ok(id, "both", "POST", intake+"/park", map[string]any{"reason": "The register opens in March."})
	if again.Revision != c.Revision {
		t.Errorf("parking it again for the same reason recorded %+v", again.Facts[len(again.Facts)-1])
	}
	c = it.ok(id, "both", "POST", intake+"/park", map[string]any{"reason": "It opens in May."})
	if p := c.Refusal.Parked; p.By != "both" || p.Reason != "It opens in May." {
		t.Errorf("parked again = %+v", p)
	}
	it.refused(id, "sam", "POST", intake+"/selection", nil, 403, editorsTurn)

	c = it.ok(id, "both", "POST", intake+"/close", map[string]any{"reason": "No data."})
	it.at(c, model.IntakeKilled, model.StepDone)
	if c.Ended == nil || c.Ended.By != "both" || c.Ended.Reason != "No data." || c.Refusal != nil {
		t.Errorf("closed: ended %+v, refusal %+v", c.Ended, c.Refusal)
	}
	for _, act := range []string{"selection", "park", "close"} {
		it.refused(id, "edda", "POST", intake+"/"+act, map[string]any{"reason": "x"}, 409, "This idea was stopped")
	}

	metrics := doReq(t, it.metrics, "GET", "/metrics", "", nil).Body.String()
	for action, n := range map[string]int{"sent_back": 1, "parked": 3, "revised": 0, "killed": 1, "selection_started": 1} {
		if want := fmt.Sprintf("worklode_intake_flow_total{action=%q} %d\n", action, n); !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// TestMoverHoldsTheRoleNow: the move belongs to the role, so the adopter and the
// author make it when they hold it, whoever lost it does not, and a role read
// from a login long ago does not count (WL-REQ-1608).
func TestMoverHoldsTheRoleNow(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	refused := func(key string) string {
		t.Helper()
		c := it.editorial(key)
		it.decided(c, "edda", "editor", "reject", "Too wide.")
		return c.Task.ID
	}
	for i, who := range []string{"sam", "ada"} {
		id := refused(fmt.Sprintf("OWN%d", i))
		it.refused(id, who, "POST", "/api/v1/intake/"+id+"/selection", nil, 403, editorsTurn)
		it.tokens[who] = humanToken(t, it.st, who, "", []string{"editors"})
		if c := it.ok(id, who, "POST", "/api/v1/intake/"+id+"/selection", nil); c.Round != 2 {
			t.Errorf("%s has it revised: %+v", who, c)
		}
		it.tokens[who] = humanToken(t, it.st, who, "", nil)
	}

	id := refused("STALE")
	setGroupsSyncedAgo(t, it.st, "edda", "25 hours")
	for _, act := range []string{"selection", "park", "close"} {
		it.refused(id, "edda", "POST", "/api/v1/intake/"+id+"/"+act, map[string]any{"reason": "x"}, 403, "more than 24 hours ago. Log in again")
	}
	setGroupsSyncedAgo(t, it.st, "edda", "23 hours")
	if rr := it.move("edda", id, "park", "Later."); rr.Code != http.StatusOK {
		t.Errorf("park with a role read 23 hours ago = %d %s", rr.Code, rr.Body)
	}
	it.tokens["edda"] = humanToken(t, it.st, "edda", "", []string{"science-leads"})
	it.refused(id, "edda", "POST", "/api/v1/intake/"+id+"/close", map[string]any{"reason": "x"}, 403, editorsTurn)

	// The rule is about the role: the first round needs none.
	c := it.adopted()
	setGroupsSyncedAgo(t, it.st, "sam", "25 hours")
	it.ok(c.Task.ID, "sam", "POST", "/api/v1/intake/"+c.Task.ID+"/selection", nil)
}

// TestRefusalsRace: of two refusals at one moment one decides who owns the move,
// and of three moves at one moment one happens.
func TestRefusalsRace(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	at := func(acts ...func() *httptest.ResponseRecorder) []int {
		codes := make([]int, len(acts))
		var wg sync.WaitGroup
		for i, act := range acts {
			wg.Go(func() { codes[i] = act().Code })
		}
		wg.Wait()
		return codes
	}
	for i := range 6 {
		c := it.editorial(fmt.Sprintf("RACE%d", i))
		id := c.Task.ID
		codes := at(
			func() *httptest.ResponseRecorder { return it.decide(c, "edda", "editor", "reject", "Too wide.") },
			func() *httptest.ResponseRecorder { return it.decide(c, "sig", "science-lead", "reject", "No data.") })
		now := it.get(id)
		won := slices.Index(codes, http.StatusOK)
		if won < 0 || codes[1-won] != http.StatusNotFound && codes[1-won] != http.StatusConflict {
			t.Fatalf("two refusals = %v, want one of them", codes)
		}
		role := []string{"editors", "science-leads"}[won]
		if now.Step != model.StepRefused || now.Refusal.Role != role || len(now.Approvals) != 1 || now.Round != 1 {
			t.Fatalf("after two refusals, the first by %s: %+v", role, now)
		}

		who := []string{"edda", "sig"}[won]
		codes = at(
			func() *httptest.ResponseRecorder { return it.move(who, id, "selection", "") },
			func() *httptest.ResponseRecorder { return it.move("both", id, "close", "No data.") },
			func() *httptest.ResponseRecorder { return it.move("both", id, "selection", "") })
		now = it.get(id)
		wins := 0
		for _, code := range codes {
			switch code {
			case http.StatusOK:
				wins++
			case http.StatusConflict:
			default:
				t.Errorf("three moves = %v", codes)
			}
		}
		if closed := codes[1] == http.StatusOK; wins != 1 || closed != (now.Phase == model.IntakeKilled) || !closed && now.Round != 2 {
			t.Errorf("three moves = %v, and the idea is %s in round %d", codes, now.Phase, now.Round)
		}
	}
}

// TestInboxShowsWhoseMove: an idea that was sent back waits in the inbox of
// everybody with the role, in place of the adopter's.
func TestInboxShowsWhoseMove(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	id := c.Task.ID
	assigned := func(who string) []model.InboxItem {
		t.Helper()
		var inbox model.InboxResponse
		decodeBody(t, it.do(who, "GET", "/api/v1/inbox", nil), http.StatusOK, &inbox)
		var dot model.InboxIndicator
		decodeBody(t, it.do(who, "GET", "/api/v1/inbox/indicator", nil), http.StatusOK, &dot)
		if dot.HasItems != (len(inbox.Buckets) > 0) {
			t.Errorf("%s: the bell says %v beside %+v", who, dot.HasItems, inbox.Buckets)
		}
		for _, b := range inbox.Buckets {
			if b.Label == "Work assigned to you" {
				return b.Items
			}
		}
		return nil
	}
	want := func(when string, whose ...string) {
		t.Helper()
		for _, who := range []string{"sam", "ada", "rob", "edda", "sig", "both", "bot"} {
			if items := assigned(who); (len(items) == 1) != slices.Contains(whose, who) {
				t.Errorf("%s: %s has %+v", when, who, items)
			}
		}
	}
	// Nobody but the Crew has anything else to see, so the bell is about this idea alone.
	want("before the refusal", "sam")
	it.decided(c, "edda", "editor", "reject", "Too wide.")
	want("sent back", "edda", "both")
	if items := assigned("edda"); items[0].Href != "/ideas/"+c.Idea.ID+"/intake" || items[0].Project != "intake" || !strings.Contains(items[0].Text, "Rivers") {
		t.Errorf("edda's item = %+v", items[0])
	}
	it.move("edda", id, "park", "Later.")
	want("parked", "edda", "both")
	it.move("edda", id, "selection", "")
	want("revised", "sam")
	it.atGate2(it.get(id))
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate2", model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")})
	want("asked again", "sam")
	it.decided(c, "sig", "science-lead", "reject", "No data.")
	want("sent back by the Science Lead", "sig", "both")
	it.move("sig", id, "close", "No data.")
	want("closed")
}
