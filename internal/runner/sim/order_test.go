package sim

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// TestInOrder: the order of deploys comes on top of a night and changes nothing
// else in it, the loader takes it, and it adds edges to most nights.
func TestInOrder(t *testing.T) {
	const nights = 100
	edges := 0
	for seed := range int64(nights) {
		sc := InOrder(Hard(seed), seed)
		data, err := json.Marshal(sc)
		if err != nil {
			t.Fatal(err)
		}
		back, err := Parse(data)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if !reflect.DeepEqual(back, sc) {
			t.Fatalf("seed %d: the scenario comes back changed", seed)
		}
		if sc.ordered() {
			edges++
		}
		was := Hard(seed)
		for i := range was.Tasks {
			now := sc.Tasks[i]
			now.DeployAfter, now.Touches = nil, was.Tasks[i].Touches
			if !reflect.DeepEqual(now, was.Tasks[i]) {
				t.Errorf("seed %d: task %s changed", seed, now.ID)
			}
		}
		if !reflect.DeepEqual(sc.Faults[:len(was.Faults)], was.Faults) {
			t.Errorf("seed %d: the faults changed", seed)
		}
	}
	if edges < nights/2 {
		t.Errorf("%d of %d nights have an order", edges, nights)
	}
}

// TestLoaderRefusesOrder changes one thing in a good file at a time.
func TestLoaderRefusesOrder(t *testing.T) {
	good := func() *Scenario { return Hard(1) }
	for name, spoil := range map[string]func(*Scenario){
		"after nothing":         func(s *Scenario) { s.Tasks[1].DeployAfter = []string{"T99"} },
		"after itself":          func(s *Scenario) { s.Tasks[1].DeployAfter = []string{"T2"} },
		"after a rally":         func(s *Scenario) { s.Tasks[0].Kind = "rally"; s.Tasks[1].DeployAfter = []string{"T1"} },
		"elsewhere and waits":   func(s *Scenario) { s.Tasks[1].Elsewhere, s.Tasks[1].DeployAfter = &Elsewhere{}, []string{"T1"} },
		"blocked by elsewhere":  func(s *Scenario) { s.Tasks[0].Elsewhere, s.Tasks[1].BlockedBy = &Elsewhere{}, []string{"T1"} },
		"deployed, not merged":  func(s *Scenario) { s.Tasks[0].Elsewhere = &Elsewhere{DeploysAtMin: new(5.0)} },
		"deployed before":       func(s *Scenario) { s.Tasks[0].Elsewhere = &Elsewhere{new(9.0), new(5.0)} },
		"an edge without after": func(s *Scenario) { s.Faults = []Fault{{Kind: EdgeAdded, Task: "T1", When: When{Minute: new(1.0)}}} },
		"an edge to itself": func(s *Scenario) {
			s.Faults = []Fault{{Kind: EdgeAdded, Task: "T1", When: When{Minute: new(1.0)}, Params: Params{After: new("T1")}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			sc := good()
			spoil(sc)
			data, err := json.Marshal(sc)
			if err != nil {
				t.Fatal(err)
			}
			var no *Unreadable
			if _, err := Parse(data); !errors.As(err, &no) {
				t.Errorf("Parse says %v", err)
			}
		})
	}
}

// TestTotalsWithoutOrder: a set of nights with no order in it prints what it
// always did.
func TestTotalsWithoutOrder(t *testing.T) {
	for _, ordered := range []bool{false, true} {
		totals := NewTotals("new")
		totals.Add(&Result{Ordered: ordered})
		var out bytes.Buffer
		PrintTotals(&out, totals)
		if strings.Contains(out.String(), string(OutOfOrder)) != ordered {
			t.Errorf("ordered %v:\n%s", ordered, &out)
		}
	}
}
