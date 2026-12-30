package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// pairedTrials is n bug tasks passed on the default baseline at 4 each and on
// a placeholder setup at 1 each, in the shape the replay writes.
func pairedTrials(n int) map[string]any {
	var runs []map[string]any
	for i := range n {
		for _, s := range []struct{ model, effort, cost string }{
			{model.DefaultBaselineSetup.Model, "high", "4.00"}, {"model-cheap", "low", "1.00"},
		} {
			runs = append(runs, map[string]any{"task": "DEMO-" + string(rune('A'+i)), "kind": "bug",
				"model": s.model, "effort": s.effort, "outcome": "pass", "cost_usd": s.cost})
		}
	}
	return map[string]any{"batch": "b1", "runs": runs}
}

func TestSetupTrialsAndRecommendation(t *testing.T) {
	_, h, token := newTestServer(t)
	doReq(t, h, http.MethodPost, "/api/v1/projects", token, map[string]string{"id": "demo", "name": "Demo", "key": "DEMO"})

	const trials = "/api/v1/projects/demo/setup-trials"
	for _, want := range []model.SetupTrialsResult{{Batch: "b1", Added: 60}, {Batch: "b1", Unchanged: 60}} {
		rec := doReq(t, h, http.MethodPost, trials, token, pairedTrials(30))
		var got model.SetupTrialsResult
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got != want {
			t.Fatalf("POST trials = %d %s, want %+v", rec.Code, rec.Body, want)
		}
	}

	rec := doReq(t, h, http.MethodGet, "/api/v1/projects/demo/setups", token, nil)
	var recs model.SetupRecommendations
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &recs) != nil {
		t.Fatalf("GET setups = %d %s", rec.Code, rec.Body)
	}
	for _, r := range recs.Kinds {
		if r.RiskPoints != 10 || !r.RiskDefault {
			t.Errorf("%s: limit %v, default %v; want the 10 point default", r.Kind, r.RiskPoints, r.RiskDefault)
		}
		if r.Kind == "bug" && (r.Status != model.SetupCheaper || r.Setup.Model != "model-cheap") {
			t.Errorf("bug = %+v, want the cheap setup", r)
		}
		if r.Kind != "bug" && r.Status != model.SetupNone {
			t.Errorf("%s = %s, want none", r.Kind, r.Status)
		}
	}

	// The brief gives the one kind's answer, and a claim records it.
	cheap := model.Setup{Agent: "claude-code", Model: "model-cheap", Effort: "low"}
	id := createTaskViaAPI(t, h, token, map[string]any{"project": "demo", "title": "Broken", "priority": "high", "kind": "bug"})["id"].(string)
	brief := func(query string) model.Brief {
		t.Helper()
		var b model.Brief
		rec := doReq(t, h, http.MethodGet, "/api/v1/tasks/"+id+"/brief"+query, token, nil)
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &b) != nil {
			t.Fatalf("GET brief = %d %s", rec.Code, rec.Body)
		}
		return b
	}
	if got := brief("").Setup; got == nil || got.Setup == nil || *got.Setup != cheap || got.Chosen() == nil {
		t.Errorf("brief setup = %+v, want %s with its evidence", got, cheap)
	}
	if got := brief("?skills=false").Setup; got != nil {
		t.Errorf("brief setup with skills=false = %+v, want none", got)
	}
	claim := "/api/v1/tasks/" + id + "/claim"
	if rec := doReq(t, h, http.MethodPost, claim, token, model.ClaimInput{Worktree: "host:/w", Setup: &model.Setup{Agent: "nobody", Model: "m"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unknown agent") {
		t.Errorf("claim with an unknown agent = %d %s, want 422", rec.Code, rec.Body)
	}
	if rec := doReq(t, h, http.MethodPost, claim, token, model.ClaimInput{Worktree: "host:/w"}); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body)
	}
	if l := brief("").Lease; l == nil || l.Setup == nil || *l.Setup != cheap || l.SetupChosen {
		t.Errorf("lease = %+v, want the recommended %s", l, cheap)
	}
	createTaskViaAPI(t, h, token, map[string]any{"project": "demo", "title": "Broken too", "priority": "high", "kind": "bug"})
	other := model.Setup{Agent: "claude-code", Model: "model-other", Effort: "max"}
	next := doReq(t, h, http.MethodPost, "/api/v1/tasks/claim-next", token, model.ClaimNextInput{Project: "demo", Worktree: "host:/x", Setup: &other})
	var pick model.ClaimNextResponse
	if next.Code != http.StatusOK || json.Unmarshal(next.Body.Bytes(), &pick) != nil || pick.Task == nil || pick.Task.Lease == nil ||
		pick.Task.Lease.Setup == nil || *pick.Task.Lease.Setup != other || !pick.Task.Lease.SetupChosen {
		t.Errorf("claim-next = %d %s, want the lease to carry %s, chosen", next.Code, next.Body, other)
	}

	bad := pairedTrials(1)
	bad["runs"].([]map[string]any)[1]["outcome"] = "fine"
	for name, c := range map[string]struct {
		path string
		body any
		code int
		say  string
	}{
		"bad outcome":     {trials, bad, http.StatusUnprocessableEntity, "runs[1]"},
		"unknown field":   {trials, map[string]any{"batch": "b", "rows": 1}, http.StatusBadRequest, "rows"},
		"unknown project": {"/api/v1/projects/nope/setup-trials", pairedTrials(1), http.StatusNotFound, "not found"},
	} {
		if rec := doReq(t, h, http.MethodPost, c.path, token, c.body); rec.Code != c.code || !strings.Contains(rec.Body.String(), c.say) {
			t.Errorf("%s: %d %s, want %d saying %q", name, rec.Code, rec.Body, c.code, c.say)
		}
	}
	if rec := doReq(t, h, http.MethodGet, "/api/v1/projects/nope/setups", token, nil); rec.Code != http.StatusNotFound {
		t.Errorf("setups of an unknown project = %d, want 404", rec.Code)
	}
}
