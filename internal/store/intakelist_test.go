package store

import (
	"strings"
	"testing"
)

// TestIntakeListReadsFactsByIndex: the events table is the whole history of
// Worklode, so neither list may read through it. The plan is the one Postgres
// picks when many other tasks have facts too.
func TestIntakeListReadsFactsByIndex(t *testing.T) {
	t.Parallel()
	s, i := adoptedIdea(t)
	db := s.DBForTests()
	if _, err := db.Exec(`INSERT INTO events (source, external_id, type, payload, received_at)
		SELECT 'cli', 'copy' || n, 'task.edited', jsonb_build_object('task', 'OLD-' || n % 2000, 'actor', 'b'), now()
		  FROM generate_series(1, 20000) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ANALYZE`); err != nil {
		t.Fatal(err)
	}
	for _, ended := range []bool{false, true} {
		rows, err := db.Query(`EXPLAIN ` + intakeListQuery(ended))
		if err != nil {
			t.Fatal(err)
		}
		lines, err := collectRows(rows, "explain", func(r rowScanner) (string, error) {
			var l string
			err := r.Scan(&l)
			return l, err
		})
		if err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(lines, "\n")
		if !strings.Contains(plan, "events_task_idx") || strings.Contains(plan, "Seq Scan on events") || strings.Contains(plan, "events_pkey") {
			t.Errorf("the list with ended=%v reads events by\n%s", ended, plan)
		}
	}
	if rows, err := s.ListIntake(t.Context(), "b", nil, false); err != nil || len(rows) != 1 || rows[0].Idea.ID != i.ID || !rows[0].YourTurn {
		t.Errorf("list = %+v, %v", rows, err)
	}
}
