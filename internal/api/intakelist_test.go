package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// list reads the intake list as who, by intake task.
func (it *intakeTest) list(who, query string) ([]string, map[string]model.IntakeRow) {
	it.Helper()
	rr := it.do(who, "GET", "/api/v1/intake"+query, nil)
	var out model.IntakeListResponse
	raw := rr.Body.String()
	decodeBody(it.T, rr, http.StatusOK, &out)
	if strings.Contains(raw, "Who dams them?") || strings.Contains(raw, "facts") {
		it.Errorf("the list carries more than its rows show: %s", raw)
	}
	order, rows := []string{}, map[string]model.IntakeRow{}
	for _, c := range out.Candidates {
		order, rows[c.Task.ID] = append(order, c.Task.ID), c
	}
	return order, rows
}

// TestIntakeListSaysWhatTheDossierSays takes ideas to every step and compares
// each row with the dossier it stands for, and with whom the next step is open
// to.
func TestIntakeListSaysWhatTheDossierSays(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	act := func(c model.IntakeCandidate, who, path string, body any) model.IntakeCandidate {
		t.Helper()
		return it.ok(c.Task.ID, who, "POST", "/api/v1/intake/"+c.Task.ID+path, body)
	}
	litmus := func(c model.IntakeCandidate) model.IntakeCandidate {
		t.Helper()
		return it.ok(c.Task.ID, "sam", "POST", "/api/v1/ideas/"+c.Idea.ID+"/litmus-tests", map[string]any{"date": "2026-10-01"})
	}
	gate1 := func(c model.IntakeCandidate) model.IntakeCandidate {
		return act(c, "sam", "/gate1", map[string]any{"value": "yes"})
	}
	half := it.editorial("HALF")
	it.decided(half, "both", "editor", "approve", "")
	refused, parked := it.editorial("REFUSED"), it.editorial("PARKED")
	it.decided(refused, "edda", "editor", "reject", "Too wide.")
	it.decided(parked, "sig", "science-lead", "request_changes", "Which years?")
	act(parked, "sig", "/park", map[string]any{"reason": "The register opens in March."})
	it.ok(parked.Task.ID, "rob", "POST", "/api/v1/ideas/"+parked.Idea.ID+"/litmus-tests", map[string]any{"date": "2026-10-03"})
	promoted := it.editorial("DAMS")
	it.decided(promoted, "edda", "editor", "approve", "")
	it.decided(promoted, "sig", "science-lead", "approve", "")
	sam := []string{"sam"}
	running := []struct {
		at    model.IntakeCandidate
		step  string
		waits []string
		turn  []string // whose turn it is
	}{
		{it.pitch(), model.StepAdopt, nil, nil},
		{it.adopted(), model.StepStartSelection, nil, sam},
		{act(it.adopted(), "sam", "/selection", nil), model.StepLitmus, nil, sam},
		{litmus(act(it.adopted(), "sam", "/selection", nil)), model.StepGate1, nil, sam},
		{gate1(litmus(act(it.adopted(), "sam", "/selection", nil))), model.StepPreResearch, nil, sam},
		{it.atGate2(it.adopted()), model.StepGate2, nil, sam},
		{it.editorial("RIVERS"), model.StepSignOff, []string{"editors", "science-leads"}, []string{"both", "edda", "sig"}},
		{half, model.StepSignOff, []string{"science-leads"}, []string{"sig"}},
		{refused, model.StepRefused, []string{"editors"}, []string{"both", "edda"}},
		{parked, model.StepRefused, []string{"science-leads"}, []string{"both", "sig"}},
	}
	ended := map[string]string{
		act(it.atGate2(it.adopted()), "sam", "/gate2", model.Gate2Input{Picked: "stop", Notes: "No data."}).Task.ID: model.IntakeKilled,
		promoted.Task.ID: model.IntakePromoted,
	}
	gone := it.pitch()
	if rr := it.do("ada", "DELETE", "/api/v1/ideas/"+gone.Idea.ID, nil); rr.Code/100 != 2 {
		t.Fatalf("delete = %d %s", rr.Code, rr.Body)
	}

	same := func(row model.IntakeRow) {
		t.Helper()
		c := it.get(row.Task.ID)
		text := func(v any) string { b, _ := json.Marshal(v); return string(b) }
		if row.Task.Assignee != c.Task.Assignee || row.Idea != (model.IntakeRowIdea{ID: c.Idea.ID, Title: c.Idea.Title, Author: c.Idea.Author, Shared: c.Idea.Shared}) ||
			row.Phase != c.Phase || row.Step != c.Step || row.Round != c.Round || row.PromotedTo != c.PromotedTo ||
			!row.ChangedAt.Equal(c.Facts[len(c.Facts)-1].At) || text(row.Ended) != text(c.Ended) || text(row.Refusal) != text(c.Refusal) {
			t.Errorf("row %+v\nsays something else than\n%+v", row, c)
		}
	}
	for _, who := range []string{"ada", "sam", "rob", "edda", "sig", "both", "admin", "bot"} {
		_, rows := it.list(who, "")
		if len(rows) != len(running) {
			t.Fatalf("%s sees %d running ideas, want %d", who, len(rows), len(running))
		}
		for _, want := range running {
			row := rows[want.at.Task.ID]
			same(row)
			if row.Step != want.step || !slices.Equal(row.WaitsFor, want.waits) || row.WaitsFor == nil || row.YourTurn != slices.Contains(want.turn, who) {
				t.Errorf("%s reads step %s, waits for %v, your turn %v; want %s, %v, %v",
					who, row.Step, row.WaitsFor, row.YourTurn, want.step, want.waits, slices.Contains(want.turn, who))
			}
		}
	}

	order, rows := it.list("rob", "?ended=true")
	if len(rows) != len(ended) {
		t.Errorf("ended ideas = %v, want %v", order, ended)
	}
	for id, phase := range ended {
		same(rows[id])
		if rows[id].Phase != phase || rows[id].Step != model.StepDone || rows[id].YourTurn {
			t.Errorf("ended idea = %+v, want it %s", rows[id], phase)
		}
	}
	if order, _ = it.list("rob", "?ended=false"); len(order) != len(running) {
		t.Errorf("ended=false lists %v", order)
	}
	if rr := it.do("rob", "GET", "/api/v1/intake?ended=perhaps", nil); rr.Code != http.StatusBadRequest {
		t.Errorf("ended=perhaps = %d %s, want 400", rr.Code, rr.Body)
	}
}
