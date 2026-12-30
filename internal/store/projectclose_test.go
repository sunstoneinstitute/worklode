package store

import (
	"context"
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestClosedProjectRefusesBySource: people, their tools and the rules that act
// for them are refused and counted. The reporters and the server's own upkeep
// state facts, and those are still recorded.
func TestClosedProjectRefusesBySource(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	ctx := context.Background()
	if err := s.CreateProject(ctx, "heat", "Heat", "HEAT"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateActor(ctx, "lena", "human", "Lena", false); err != nil {
		t.Fatal(err)
	}
	s.metrics = newStoreMetrics(prometheus.NewRegistry())
	act := func(source, payload string) error {
		id, err := randomExternalID()
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = s.RecordEvent(ctx, source, id, "task.edited", []byte(payload), nil)
		return err
	}
	if _, err := s.db.Exec(`UPDATE projects SET closed_at = now(), closed_by = 'lena',
		approval_flow = '{"flow": {"name": "story", "milestones": [{"title": "Report", "deliverables": [{"name": "Report", "stage": "report"}]}]}}'
		WHERE id = 'heat'`); err != nil {
		t.Fatal(err)
	}

	// However the event names its subject, and in whatever case.
	for _, about := range []string{`{"project": "heat"}`, `{"project": "HEAT"}`, `{"task": "HEAT-1"}`, `{"task": "heat-1"}`,
		`{"deliverable": "HEAT-DEL-1"}`, `{"request": {"project": "heat"}}`, `{"entity_kind": "deliverable", "entity_id": "HEAT-DEL-1"}`} {
		for source := range closedSources {
			if err := act(source, about); !errors.Is(err, ErrProjectClosed) {
				t.Errorf("%s about %s = %v, want ErrProjectClosed", source, about, err)
			}
		}
		for _, source := range []string{"github", "flux", "catalog", "ci", "pipeline", "cms", "prober", "system"} {
			if err := act(source, about); err != nil {
				t.Errorf("%s about %s = %v, want it recorded", source, about, err)
			}
		}
	}
	// What names nothing there is, or nothing at all, is left to its writer.
	for _, about := range []string{`{}`, `[]`, `{"project": "nope"}`, `{"task": "NOPE-1"}`, `{"doc": 99}`, `{"doc": "HEAT-SPEC-1"}`, `{"approval_id": 99}`,
		`{"entity_kind": "doc", "entity_id": "doc:x"}`, `{"entity_kind": "pr", "entity_id": "a/b#1"}`, `{"review": 99, "thread": 99}`} {
		if err := act("cli", about); err != nil {
			t.Errorf("cli about %s = %v", about, err)
		}
	}
	for source := range closedSources {
		if got := testutil.ToFloat64(s.metrics.closedRefusals.WithLabelValues(source)); got != 7 {
			t.Errorf("refusals counted for %s = %v, want 7", source, got)
		}
	}
	s.metrics = nil
	if err := act("cli", `{"project": "heat"}`); !errors.Is(err, ErrProjectClosed) {
		t.Errorf("without metrics = %v", err)
	}
}
