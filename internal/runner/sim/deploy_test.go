package sim

import (
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
)

// nobody is a night without a controller.
type nobody struct{ controller }

func (nobody) webhook(string, any) {}
func (nobody) over() bool          { return false }

// TestDeploysFail plays the deploys of two commits, the first of which carries
// the fault, and repeats the first deploy until it works or three repeats are
// over.
func TestDeploysFail(t *testing.T) {
	for name, c := range map[string]struct {
		params  Params
		repeats int // until the first deploy works; 0 is never
		next    run.DeployState
	}{
		"for good":           {Params{}, 0, run.DeployFailed},
		"once":               {Params{Cause: new("flake")}, 1, run.DeployConfirmed},
		"three times":        {Params{Cause: new("flake"), Calls: new(3)}, 3, run.DeployConfirmed},
		"for this commit":    {Params{Cause: new("flake"), Calls: new(99)}, 0, run.DeployConfirmed},
		"for three minutes":  {Params{Cause: new("infra"), Minutes: new(3.0)}, 1, run.DeployConfirmed},
		"until it is mended": {Params{Cause: new("real"), Minutes: new(500.0)}, 0, run.DeployFailed},
	} {
		t.Run(name, func(t *testing.T) {
			sc := &Scenario{Version: 1, ID: "deploys", StartsAt: time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC), Hours: 2,
				CI:    CI{Minutes: 5, Jobs: []string{"test"}},
				Tasks: []Task{{ID: "T1", Touches: []string{"a.go"}}, {ID: "T2", Touches: []string{"b.go"}}}}
			w, err := newWorld(sc, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			w.ctl = nobody{}
			t1, t2 := w.tasks["T1"], w.tasks["T2"]
			play := func() { w.Advance(w.now.Add(deployMinutes * time.Minute)) }
			if !w.hub.breakDeploy(t1, c.params) {
				t.Fatal("nothing to break")
			}
			w.hub.mergeOther(t1.files())
			w.hub.main[1].task = t1
			play()
			if w.hub.main[1].deploy != run.DeployFailed || !w.hub.main[1].own || w.hub.main[1].log == "" {
				t.Fatalf("the first deploy: %+v", w.hub.main[1])
			}
			worked := 0
			for i := 1; i <= 3 && worked == 0; i++ {
				if err := w.hub.rerunFailed(w.hub.main[1].run); err != nil {
					t.Fatal(err)
				}
				play()
				if w.hub.main[1].deploy == run.DeployConfirmed {
					worked = i
				}
			}
			if worked != c.repeats {
				t.Errorf("worked at repeat %d, want %d", worked, c.repeats)
			}
			if err := w.hub.rerunFailed(w.hub.main[1].run); (err == nil) != (worked == 0) {
				t.Errorf("a repeat of what is not failed: %v", err)
			}
			w.hub.mergeOther(t2.files())
			w.hub.main[2].task = t2
			play()
			if state, l := w.hub.deployOfTask(t2); state != c.next || l.own {
				t.Errorf("the next deploy is %s (own fault: %v), want %s", state, l.own, c.next)
			}
			if t2.dependsOn(t1) || !t1.dependsOn(t1) {
				t.Error("who depends on whom is wrong")
			}
		})
	}
}
