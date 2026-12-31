package sim

import (
	"reflect"
	"strings"
	"testing"
)

// TestMergesAfter goes up from a task to the edges of its parents.
func TestMergesAfter(t *testing.T) {
	s := &Scenario{Tasks: []Task{
		{ID: "P", HumanOnly: true, DeployAfter: []string{"A", "Q", "C"}},
		{ID: "Q", HumanOnly: true, Parent: "P"},
		{ID: "A"}, {ID: "B"},
		{ID: "C", Parent: "Q", DeployAfter: []string{"B"}},
		{ID: "D", Parent: "Q", DeployAfter: []string{"A"}},
	}}
	for id, want := range map[string][]string{"A": nil, "C": {"B", "A"}, "D": {"A", "C"}} {
		for i := range s.Tasks {
			if s.Tasks[i].ID != id {
				continue
			}
			if got := s.mergesAfter(&s.Tasks[i]); !reflect.DeepEqual(got, want) {
				t.Errorf("%s merges after %v, want %v", id, got, want)
			}
		}
	}
	s.Tasks[4].Parent = "D"
	if err := s.checkParents(); err == nil || !strings.Contains(err.Error(), "C") {
		t.Errorf("a parent that comes later: %v", err)
	}
}

// TestMergedByHand leaves two finished changes behind a migration. A person
// merges it in the day, and the next run lands both without an agent, also when
// GitHub tells the server nothing.
func TestMergedByHand(t *testing.T) {
	needsPostgres(t)
	for name, deaf := range map[string]bool{"webhooks": false, "no webhooks": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sc, err := Load("testdata/order-parent-migration.json")
			if err != nil {
				t.Fatal(err)
			}
			p := PlayPair(sc, Options{Trace: true, NoWebhooks: deaf}, DayReviews, false)
			if p.Broken != nil || len(p.Findings) > 0 || p.ByOwner != 1 || p.Landed != 2 || p.Spent != 0 {
				for _, line := range p.Trace {
					t.Log(line)
				}
				t.Errorf("%v: %+v; %d by hand, then %d for %d", p.Broken, p.Findings, p.ByOwner, p.Landed, p.Spent)
			}
		})
	}
}
