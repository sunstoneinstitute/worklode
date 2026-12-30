package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// setupProjectRead stands up a stub backbone with the given routes, and a
// repo whose config scopes commands to project "proj".
func setupProjectRead(t *testing.T, routes map[string]http.HandlerFunc) {
	t.Helper()
	setupDocProgress(t, model.ProjectProgress{})
	mux := http.NewServeMux()
	for pattern, h := range routes {
		mux.HandleFunc(pattern, h)
	}
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	t.Setenv("LODE_SERVER", ts.URL)
}

func TestProjectSetups(t *testing.T) {
	setupProjectRead(t, map[string]http.HandlerFunc{
		"GET /api/v1/projects/proj/setups": func(w http.ResponseWriter, r *http.Request) {
			writeTestJSON(t, w, model.SetupRecommendations{Project: "proj", Kinds: []model.SetupRecommendation{
				{Kind: "bug", Status: model.SetupNone, Baseline: model.DefaultBaselineSetup, Reason: "no trials of bug tasks yet"},
			}})
		},
	})
	out, err := runLode(t, "project", "setups")
	if err != nil || !strings.Contains(out, "no trials of bug tasks yet") {
		t.Errorf("project setups = %q, %v", out, err)
	}
	out, err = runLode(t, "project", "setups", "--json")
	if err != nil || !strings.Contains(out, `"status": "none"`) && !strings.Contains(out, `"status":"none"`) {
		t.Errorf("project setups --json = %q, %v", out, err)
	}
}

func TestProjectSetTrialsReadsEachShape(t *testing.T) {
	const run1 = `{"task":"WL-1","kind":"bug","model":"m","effort":"low","outcome":"pass","cost_usd":"1.23","extra":7}`
	const run2 = `{"task":"WL-2","kind":"bug","model":"m","effort":"low","outcome":"wrong","cost_usd":"0.5"}`
	var sent model.SetupTrialsInput
	setupProjectRead(t, map[string]http.HandlerFunc{
		"POST /api/v1/projects/proj/setup-trials": func(w http.ResponseWriter, r *http.Request) {
			sent = model.SetupTrialsInput{}
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Error(err)
			}
			writeTestJSON(t, w, model.SetupTrialsResult{Batch: sent.Batch, Added: len(sent.Runs)})
		},
	})
	file := filepath.Join(t.TempDir(), "runs.json")
	set := func(text string, flags ...string) (string, error) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return runLode(t, append([]string{"project", "set", "trials", "proj", "--file", file}, flags...)...)
	}
	for name, c := range map[string]struct {
		text  string
		flags []string
	}{
		"batch object":            {`{"batch":"b1","runs":[` + run1 + "," + run2 + `]}`, nil},
		"batch named by the flag": {`{"runs":[` + run1 + "," + run2 + `]}`, []string{"--batch", "b1"}},
		"array":                   {"[" + run1 + "," + run2 + "]", []string{"--batch", "b1"}},
		"JSON lines":              {run1 + "\n" + run2 + "\n", []string{"--batch", "b1"}},
	} {
		out, err := set(c.text, c.flags...)
		if err != nil || !strings.Contains(out, "batch b1: 2 added, 0 updated, 0 unchanged") {
			t.Errorf("%s: %q, %v", name, out, err)
			continue
		}
		if len(sent.Runs) != 2 || sent.Runs[0].Task != "WL-1" || sent.Runs[0].CostUSD != "1.23" || sent.Runs[1].Outcome != "wrong" {
			t.Errorf("%s: sent %+v", name, sent)
		}
	}
	for text, say := range map[string]string{
		run1:                      "--batch",
		"":                        "holds no runs",
		`{"batch":"b","runs":[]}`: "holds no runs",
		run1 + "\nnot json":       "not JSON or JSON lines",
		`[{"task":1}]`:            "after run 0",
		`{"batch":"a","runs":[` + run1 + `]}{"batch":"b","runs":[` + run1 + `]}`: "one at a time",
	} {
		if out, err := set(text); err == nil || !strings.Contains(err.Error(), say) {
			t.Errorf("%q: %q, %v; want an error saying %q", text, out, err, say)
		}
	}
}

// TestClaimStatesASetup: --setup reaches the lease on both ways to claim, and
// a value that names no setup is refused before anything is claimed.
func TestClaimStatesASetup(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	one, two := createTestTask(t, c, "One"), createTestTask(t, c, "Two")
	for _, args := range [][]string{
		{"task", "claim", one.ID, "--worktree", "host:/a", "--setup", "claude-code/model-x/low"},
		{"task", "claim", "--next", "--project", "proj", "--worktree", "host:/b", "--setup", "claude-code/model-x/low"},
	} {
		out, err := runLode(t, args...)
		if err != nil || !strings.Contains(out, "setup: claude-code/model-x/low, as you stated") {
			t.Errorf("lode %s = %q, %v", strings.Join(args, " "), out, err)
		}
	}
	for _, id := range []string{one.ID, two.ID} {
		d, _, err := c.GetTask(t.Context(), id)
		if err != nil || d.Lease == nil || d.Lease.Setup == nil || d.Lease.Setup.Model != "model-x" || !d.Lease.SetupChosen {
			t.Errorf("%s: lease = %+v, %v; want the stated setup", id, d.Lease, err)
		}
	}
	if out, err := runLode(t, "task", "claim", one.ID, "--setup", "model-x"); err == nil || !strings.Contains(err.Error(), "agent/model/effort") {
		t.Errorf("claim --setup model-x = %q, %v; want a refusal", out, err)
	}
}
