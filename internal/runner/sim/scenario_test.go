package sim

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const testdata = "testdata"

// practice loads every practice scenario.
func practice(t *testing.T) []*Scenario {
	t.Helper()
	files, err := ScenarioFiles(testdata)
	if err != nil {
		t.Fatal(err)
	}
	var out []*Scenario
	for _, file := range files {
		sc, err := Load(file)
		if err != nil {
			t.Fatal(err)
		}
		if sc.ID+".json" != filepath.Base(file) {
			t.Errorf("%s holds scenario %q", file, sc.ID)
		}
		out = append(out, sc)
	}
	return out
}

// TestPracticeCoversEveryFault keeps at least one practice night for every
// kind of fault, and for every value that makes one a different fault.
func TestPracticeCoversEveryFault(t *testing.T) {
	all := practice(t)
	if len(all) < 30 {
		t.Errorf("%d practice scenarios, want at least 30", len(all))
	}
	seen := map[string]bool{}
	for _, sc := range all {
		for _, f := range sc.Faults {
			seen[f.Kind] = true
			switch p := f.Params; f.Kind {
			case RedCheck, QueueReject:
				seen[f.Kind+" "+*p.Cause] = true
			case NetworkLoss, LostReply:
				seen[f.Kind+" "+*p.To] = true
			case KillController:
				if p.AgentsToo != nil && *p.AgentsToo {
					seen[f.Kind+" agents_too"] = true
				}
			}
		}
	}
	want := append(sortedKeys(faultKinds), "red_check flake", "red_check infra", "red_check real", "queue_reject conflict", "queue_reject checks",
		"network_loss github", "network_loss worklode", "network_loss model", "network_loss all",
		"lost_reply github", "lost_reply worklode", "kill_controller agents_too")
	for _, kind := range want {
		if !seen[kind] {
			t.Errorf("no practice scenario has %s", kind)
		}
	}
}

// TestLoaderIsStrict changes one thing in a good file at a time.
func TestLoaderIsStrict(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(testdata, "kill-agent-uncommitted.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(data); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string][2]string{
		"unknown field":          {`"hours": 10`, `"hours": 10, "weather": "rain"`},
		"unknown field in task":  {`"plan": "none"`, `"plan": "none", "size": 3`},
		"unknown param":          {`"params": {}`, `"params": {"speed": 3}`},
		"unknown fault":          {`"kind": "kill_agent"`, `"kind": "flood"`},
		"unknown task kind":      {`"kind": "bug"`, `"kind": "poem"`},
		"unknown priority":       {`"priority": "high"`, `"priority": "urgent"`},
		"unknown plan":           {`"plan": "none"`, `"plan": "maybe"`},
		"another version":        {`"version": 1`, `"version": 2`},
		"no hours":               {`"hours": 10`, `"hours": 0`},
		"fault on no such task":  {`"task": "T1"}`, `"task": "T9"}`},
		"blocked by nobody":      {`"blocked_by": []`, `"blocked_by": ["T9"]`},
		"two tasks with one id":  {`"id": "T2"`, `"id": "T1"`},
		"param of another fault": {`"params": {}`, `"params": {"factor": 2}`},
		"moment and minute":      {`{"minute": 10}`, `{"minute": 10, "event": "claimed", "task": "T1"}`},
		"unknown event":          {`{"minute": 10}`, `{"event": "sneezed", "task": "T1"}`},
		"more than one document": {"\n  ]\n}", "\n  ]\n}\n{}"},
	} {
		t.Run(name, func(t *testing.T) {
			bad := strings.Replace(string(data), change[0], change[1], 1)
			if bad == string(data) {
				t.Fatalf("%q is not in the file", change[0])
			}
			_, err := Parse([]byte(bad))
			var no *Unreadable
			if !errors.As(err, &no) {
				t.Fatalf("Parse says %v", err)
			}
			if strings.Contains(no.Class, "T1") || strings.Contains(no.Class, "T9") {
				t.Errorf("the class %q names something from the file", no.Class)
			}
		})
	}
}

// TestRandomIsAScenario: what the generator makes is a file the loader takes,
// and the same seed makes the same file.
func TestRandomIsAScenario(t *testing.T) {
	for seed := range int64(100) {
		sc := Random(seed)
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
		if again, err := json.Marshal(Random(seed)); err != nil || !bytes.Equal(again, data) {
			t.Fatalf("seed %d makes two scenarios (%v)", seed, err)
		}
	}
}

// TestPerfect works a few nights out by hand.
func TestPerfect(t *testing.T) {
	byID := map[string]int{}
	for _, sc := range practice(t) {
		byID[sc.ID] = perfect(sc)
	}
	for id, want := range map[string]int{
		"quiet": 5, "not-for-agents": 3, "nothing-to-do": 0, "pr-closed": 3, "tight-budget": 4, "stop-night": 0,
	} {
		if byID[id] != want {
			t.Errorf("%s: a perfect night lands %d, want %d", id, byID[id], want)
		}
	}
}
