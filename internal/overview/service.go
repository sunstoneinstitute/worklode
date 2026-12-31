package overview

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/sunstoneinstitute/worklode/internal/graphserver"
	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// ErrNoGraph is returned by graph-backed reads when no graph-server is
// configured; the API maps it to 503.
var ErrNoGraph = errors.New("knowledge graph not configured (LODE_GRAPHSERVER_URL)")

// Service is the read-only overview surface. Store is always present;
// Graph is nil when LODE_GRAPHSERVER_URL is unset, which disables the
// graph-backed reads but not the frontier (backbone-authoritative).
type Service struct {
	Store *store.Store
	Graph *graphserver.Client
}

// taskDAG joins backbone dependency edges with the KG's into
// (before, after) pairs. Both reverse: the dependency comes first. With no graph configured the KG half is empty, not an error — the
// backbone half alone is still meaningful.
func (s *Service) taskDAG(ctx context.Context) ([][2]string, error) {
	edges, err := s.Store.AllDependsOnEdges(ctx)
	if err != nil {
		return nil, err
	}
	pairs := make([][2]string, 0, len(edges))
	for _, e := range edges {
		pairs = append(pairs, [2]string{e.ToTask, e.FromTask}) // dependency precedes dependent
	}
	if s.Graph != nil {
		rows, err := s.Graph.Select(ctx, taskRequiresQuery)
		if err != nil {
			return nil, fmt.Errorf("kg requires edges: %w", err)
		}
		for _, r := range rows {
			from, to := taskIDFromIRI(r["from"]), taskIDFromIRI(r["to"])
			if from != "" && to != "" {
				pairs = append(pairs, [2]string{to, from}) // dependency precedes dependent
			}
		}
	}
	return pairs, nil
}

// openSubgraph filters pairs to edges between open tasks, asking the store
// which of the DAG's nodes are closed (the per-repo done_state predicate —
// never a hardcoded state tuple). KG-only node ids that name no task row are
// simply never reported closed, so they stay in the subgraph.
func (s *Service) openSubgraph(ctx context.Context, pairs [][2]string) ([][2]string, error) {
	seen := map[string]bool{}
	var ids []string
	for _, e := range pairs {
		for _, id := range e {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	closed, err := s.Store.ClosedTaskIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	return OpenSubgraph(pairs, closed), nil
}

// taskIDFromIRI inverts iri.Task ("" for a non-task IRI).
func taskIDFromIRI(s string) string {
	const p = iri.IDNS + "task/"
	if len(s) > len(p) && s[:len(p)] == p {
		return s[len(p):]
	}
	return ""
}

// Frontier returns the ranked ready set (backbone order, WL-REQ-1362)
// annotated with depth/fan-out/is_critical from the combined DAG.
func (s *Service) Frontier(ctx context.Context, projectID string) ([]model.FrontierTask, error) {
	tasks, fanOut, err := s.Store.Frontier(ctx, projectID)
	if err != nil {
		return nil, err
	}
	pairs, err := s.taskDAG(ctx)
	if err != nil {
		return nil, err
	}
	// Depth is historical (full DAG); criticality follows the open subgraph,
	// matching CriticalPath (the closed-task rule, WL-354).
	full := Analyze(pairs, nil)
	openPairs, err := s.openSubgraph(ctx, pairs)
	if err != nil {
		return nil, err
	}
	open := Analyze(openPairs, nil)
	out := make([]model.FrontierTask, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, model.FrontierTask{
			ID: t.ID, Title: string(t.Title), Project: t.Project,
			Priority: t.Priority, Concern: t.Concern,
			FanOut: fanOut[t.ID], Depth: full.Depth[t.ID], IsCritical: open.Critical[t.ID],
		})
	}
	return out, nil
}

// CriticalPath computes the enriched cross-store critical path (overview
// only, D12) plus any cycles found.
//
// Per the closed-task rule (WL-354): depth is historical — the
// full live DAG, closed predecessors included — while criticality and
// fan-out are computed over the open subgraph, so a chain whose work is
// entirely finished is never reported as the thing holding the project up.
// Each reported node carries its historical depth, so "depth 5" still says
// how long the chain behind it really was.
func (s *Service) CriticalPath(ctx context.Context) (*model.CriticalPath, error) {
	pairs, err := s.taskDAG(ctx)
	if err != nil {
		return nil, err
	}
	full := Analyze(pairs, nil)
	openPairs, err := s.openSubgraph(ctx, pairs)
	if err != nil {
		return nil, err
	}
	open := AnalyzeWithFanOut(openPairs, nil)
	cp := &model.CriticalPath{Cycles: full.Cycles}
	for id, crit := range open.Critical {
		if !crit {
			continue
		}
		cp.Tasks = append(cp.Tasks, model.FrontierTask{
			ID: id, Depth: full.Depth[id], FanOut: open.FanOut[id], IsCritical: true,
		})
		if full.Depth[id] > cp.MaxDepth {
			cp.MaxDepth = full.Depth[id]
		}
	}
	ids := make([]string, len(cp.Tasks))
	for i, t := range cp.Tasks {
		ids[i] = t.ID
	}
	named, err := s.Store.TaskLinks(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range cp.Tasks {
		cp.Tasks[i].Title = named[cp.Tasks[i].ID].Title
	}
	sort.Slice(cp.Tasks, func(i, j int) bool {
		if cp.Tasks[i].Depth != cp.Tasks[j].Depth {
			return cp.Tasks[i].Depth < cp.Tasks[j].Depth
		}
		return cp.Tasks[i].ID < cp.Tasks[j].ID
	})
	return cp, nil
}

// DriftReport runs 4.1 (both directions), optionally including deviations.
func (s *Service) DriftReport(ctx context.Context, acknowledged bool) (*model.Drift, error) {
	if s.Graph == nil {
		return nil, ErrNoGraph
	}
	v, err := Violations(ctx, s.Graph)
	if err != nil {
		return nil, err
	}
	st, err := StaleIntent(ctx, s.Graph)
	if err != nil {
		return nil, err
	}
	d := &model.Drift{Violations: v, StaleIntent: st}
	if acknowledged {
		if d.Acknowledged, err = Acknowledged(ctx, s.Graph); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// Board composes the Drift page's four reads (WL-REQ-1362). A graph that is
// not configured or does not answer costs the board its graph half only; the
// second result is that failure, for the caller to log and count (ErrNoGraph
// when there is no graph). The last result is a backbone failure, which leaves
// no board at all.
func (s *Service) Board(ctx context.Context) (b *model.DriftBoard, graphErr, err error) {
	b = &model.DriftBoard{
		Graph:      model.DriftGraphOK,
		Violations: []model.DriftEdge{}, StaleIntent: []model.DriftEdge{}, Gaps: []model.Gap{},
	}
	drift, graphErr := s.DriftReport(ctx, false)
	var gaps []model.Gap
	if graphErr == nil {
		gaps, graphErr = s.GapReport(ctx)
	}
	backbone := s
	if graphErr != nil {
		// The dependency graph reads the knowledge graph too (taskDAG), so a
		// failing one is left out of it rather than failing it.
		backbone = &Service{Store: s.Store}
	}
	err = backbone.boardTasks(ctx, b)
	if err != nil && backbone.Graph != nil {
		if e := (&Service{Store: s.Store}).boardTasks(ctx, b); e == nil {
			graphErr, err = err, nil
		}
	}
	if err != nil {
		return nil, graphErr, err
	}
	switch {
	case errors.Is(graphErr, ErrNoGraph):
		b.Graph = model.DriftGraphNotConfigured
	case graphErr != nil:
		b.Graph = model.DriftGraphUnavailable
	default:
		b.Violations = append(b.Violations, drift.Violations...)
		b.StaleIntent = append(b.StaleIntent, drift.StaleIntent...)
		b.Gaps = append(b.Gaps, gaps...)
	}
	return b, graphErr, nil
}

// boardTasks fills the board's backbone half.
func (s *Service) boardTasks(ctx context.Context, b *model.DriftBoard) error {
	frontier, err := s.Frontier(ctx, "")
	if err != nil {
		return err
	}
	cp, err := s.CriticalPath(ctx)
	if err != nil {
		return err
	}
	b.Frontier, b.CriticalPath = frontier, *cp
	if b.CriticalPath.Tasks == nil {
		b.CriticalPath.Tasks = []model.FrontierTask{}
	}
	return nil
}

// GapReport runs 4.2.
func (s *Service) GapReport(ctx context.Context) ([]model.Gap, error) {
	if s.Graph == nil {
		return nil, ErrNoGraph
	}
	return Gaps(ctx, s.Graph)
}
