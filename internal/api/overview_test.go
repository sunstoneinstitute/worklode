package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/graphserver"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// overviewReadPaths are the WL-SPEC-82 reads, which share one permission
// and one authentication guard.
var overviewReadPaths = []string{
	"/api/v1/drift", "/api/v1/drift/board", "/api/v1/gaps", "/api/v1/critical-path",
}

func TestOverviewEndpointsRequireAuth(t *testing.T) {
	t.Parallel()
	// A closed instance: see TestAPIUnauthenticatedIs401 in authz_test.go.
	_, h, _ := newTestServerWithConfig(t, api.Config{})
	for _, path := range overviewReadPaths {
		if rec := doReq(t, h, http.MethodGet, path, "", nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without token: %d; want 401", path, rec.Code)
		}
	}
	// A credential-less POST is a non-bearer one, so the session-write
	// checks (WL-REQ-1770) refuse it — here on the missing page header —
	// before Decide ever gets to say "unauthenticated".
	if rec := doReq(t, h, http.MethodPost, "/api/v1/derive", "", nil); rec.Code != http.StatusForbidden {
		t.Errorf("POST /api/v1/derive without token: %d; want 403", rec.Code)
	}
}

// TestGraphBackedReadsWithoutGraphAre503: drift and gaps are answered from the
// knowledge graph, so an instance with no Config.Graph says so rather than
// pretending the org has neither violations nor gaps.
func TestGraphBackedReadsWithoutGraphAre503(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t) // the test config carries no graph client
	for _, path := range []string{"/api/v1/drift", "/api/v1/gaps"} {
		if rec := doReq(t, h, http.MethodGet, path, token, nil); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s without graph: %d; want 503", path, rec.Code)
		}
	}
}

// TestBackboneReadsAnswerWithoutGraph is the other half: the critical path and
// the overview are computed from the backbone, so they must answer on an
// instance with no graph configured. That is why NewServer always builds the
// overview service instead of leaving it nil.
func TestBackboneReadsAnswerWithoutGraph(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	for _, path := range []string{"/api/v1/critical-path"} {
		rec := doReq(t, h, http.MethodGet, path, token, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("%s without graph: %d %s; want 200", path, rec.Code, rec.Body.String())
		}
	}
}

// TestDeriveEndpointRequiresAdmin: running the derivers replaces org-wide
// named graphs and spends GitHub App calls across every repo, so it is
// permDeriveRun (admin), not the read permission the five GETs share.
func TestDeriveEndpointRequiresAdmin(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	worker := seedActor(t, st, "worker", "agent", "Worker", false)

	if rec := doReq(t, h, http.MethodPost, "/api/v1/derive", worker, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("derive as non-admin: %d %s; want 403", rec.Code, rec.Body.String())
	}
	// The same non-admin token reads the overview surface fine.
	for _, path := range overviewReadPaths {
		rec := doReq(t, h, http.MethodGet, path, worker, nil)
		if rec.Code == http.StatusForbidden {
			t.Errorf("%s as non-admin: 403; want the read to be permitted", path)
		}
	}
}

// TestDeriveWithoutGraphIs503: an admin on an instance with no graph endpoint
// is refused for the deployment's reason, not their own.
func TestDeriveWithoutGraphIs503(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t) // admin "alice", no graph client
	rec := doReq(t, h, http.MethodPost, "/api/v1/derive", token, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("derive as admin without graph: %d %s; want 503", rec.Code, rec.Body.String())
	}
}

// WL-354 regression: a chain whose work is entirely finished is not the
// critical path. Depth stays historical; criticality follows the open
// subgraph (the critical path's closed-task rule).
func TestCriticalPathExcludesFinishedChains(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	// WL-1 blocks WL-2 blocks WL-3 blocks WL-4.
	for i := 1; i <= 4; i++ {
		createTaskViaAPI(t, h, token, map[string]any{
			"project": "proj", "title": "chain", "priority": "medium", "kind": "chore",
		})
	}
	for _, e := range [][2]string{{"WL-1", "WL-2"}, {"WL-2", "WL-3"}, {"WL-3", "WL-4"}} {
		rr := doReq(t, h, http.MethodPost, "/api/v1/tasks/"+e[0]+"/edges", token,
			map[string]any{"type": "dependsOn", "from": e[1]})
		if rr.Code != http.StatusCreated && rr.Code != http.StatusOK {
			t.Fatalf("edge %v: %d %s", e, rr.Code, rr.Body.String())
		}
	}

	// Abandon is the one public one-step close, and taskClosed treats it
	// exactly like the live case's deployed_prod: closed is closed.
	closeTask := func(id string) {
		t.Helper()
		rr := doReq(t, h, http.MethodPost, "/api/v1/tasks/"+id+"/abandon", token, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("abandon %s: %d %s", id, rr.Code, rr.Body.String())
		}
	}

	fetch := func() model.CriticalPath {
		t.Helper()
		rr := doReq(t, h, http.MethodGet, "/api/v1/critical-path", token, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("critical-path: %d %s", rr.Code, rr.Body.String())
		}
		var cp model.CriticalPath
		if err := json.Unmarshal(rr.Body.Bytes(), &cp); err != nil {
			t.Fatal(err)
		}
		return cp
	}

	// Fully open: the whole chain is critical.
	if cp := fetch(); len(cp.Tasks) != 4 || cp.MaxDepth != 3 {
		t.Fatalf("open chain: %d tasks max depth %d, want 4/3", len(cp.Tasks), cp.MaxDepth)
	}

	// Close the first two. The path is the open remainder, with historical
	// depths: WL-3 at depth 2, WL-4 at depth 3.
	closeTask("WL-1")
	closeTask("WL-2")
	cp := fetch()
	if len(cp.Tasks) != 2 {
		t.Fatalf("half-closed chain: tasks = %+v, want WL-3 and WL-4", cp.Tasks)
	}
	depths := map[string]int{}
	for _, task := range cp.Tasks {
		depths[task.ID] = task.Depth
	}
	if depths["WL-3"] != 2 || depths["WL-4"] != 3 {
		t.Fatalf("historical depths = %v, want WL-3:2 WL-4:3", depths)
	}

	// Close the rest: the exact live case — every node deployed-or-merged.
	// The card reports no chain at all rather than finished work.
	closeTask("WL-3")
	closeTask("WL-4")
	if cp := fetch(); len(cp.Tasks) != 0 {
		t.Fatalf("fully closed chain still reported: %+v", cp.Tasks)
	}
}

// driftBoardGraph is a graph-server whose /sparql answers each of the drift
// reads with the one row a query of its shape binds, or with status when that
// is not 200.
func driftBoardGraph(t *testing.T, status int) *graphserver.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			http.Error(w, "not serving", status)
			return
		}
		q, _ := io.ReadAll(r.Body)
		row := ""
		switch {
		case strings.Contains(string(q), "DISTINCT ?c "):
			row = `{"c":{"value":"acme/ungoverned"}}`
		case strings.Contains(string(q), "DISTINCT ?from"):
			row = `{"from":{"value":"acme/a"},"to":{"value":"acme/b"}}`
		}
		w.Header().Set("Content-Type", "application/sparql-results+json")
		fmt.Fprintf(w, `{"results":{"bindings":[%s]}}`, row)
	}))
	t.Cleanup(srv.Close)
	return graphserver.New(srv.URL, nil)
}

// TestDriftBoard: the backbone half answers whatever the graph does, and the
// board says which of the three graph states it is reporting, because empty
// lists alone would read as "no drift" (WL-REQ-1362).
func TestDriftBoard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		graph func(*testing.T) *graphserver.Client
		want  string
		found int
	}{
		{"no graph", func(*testing.T) *graphserver.Client { return nil }, model.DriftGraphNotConfigured, 0},
		{"graph down", func(t *testing.T) *graphserver.Client { return driftBoardGraph(t, http.StatusServiceUnavailable) }, model.DriftGraphUnavailable, 0},
		{"graph broken", func(t *testing.T) *graphserver.Client { return driftBoardGraph(t, http.StatusBadRequest) }, model.DriftGraphUnavailable, 0},
		{"graph answers", func(t *testing.T) *graphserver.Client { return driftBoardGraph(t, http.StatusOK) }, model.DriftGraphOK, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true, Graph: tc.graph(t)})
			createProject(t, st, "proj")
			for _, title := range []string{"first", "second"} {
				createTaskViaAPI(t, h, token, map[string]any{
					"project": "proj", "title": title, "priority": "high", "kind": "chore",
				})
			}
			if rr := doReq(t, h, http.MethodPost, "/api/v1/tasks/WL-1/edges", token,
				map[string]any{"type": "dependsOn", "from": "WL-2"}); rr.Code >= 300 {
				t.Fatalf("edge: %d %s", rr.Code, rr.Body.String())
			}

			rr := doReq(t, h, http.MethodGet, "/api/v1/drift/board", token, nil)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
			}
			var b model.DriftBoard
			decodeInto(t, rr, &b)
			if b.Graph != tc.want {
				t.Errorf("graph = %q, want %q", b.Graph, tc.want)
			}
			if len(b.Frontier) != 1 || b.Frontier[0].ID != "WL-1" || !b.Frontier[0].IsCritical || b.Frontier[0].FanOut != 1 {
				t.Errorf("frontier = %+v, want WL-1, critical, holding one task", b.Frontier)
			}
			if len(b.CriticalPath.Tasks) != 2 || b.CriticalPath.Tasks[0].Title == "" {
				t.Errorf("critical path = %+v, want WL-1 then WL-2, by title", b.CriticalPath)
			}
			if len(b.Violations) != tc.found || len(b.StaleIntent) != tc.found || len(b.Gaps) != tc.found {
				t.Errorf("violations %v, stale %v, gaps %v; want %d of each", b.Violations, b.StaleIntent, b.Gaps, tc.found)
			}
			if strings.Contains(rr.Body.String(), "null") {
				t.Errorf("an empty list crossed the wire as null: %s", rr.Body.String())
			}
		})
	}
}
