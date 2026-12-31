package runner_test

import (
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// writes is an agent that changes one file.
func writes(file string) func(runner.Spec) runnertest.Script {
	return func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Last = func(dir string) {
			runnertest.Write(dir, file, "mine")
			runnertest.CommitAll(dir, "Do "+spec.Task)
		}
		return s
	}
}

// TestMainMovesAtTheMerge lands somebody else's change around the merge, in a
// repository without a merge queue. The change goes on without an agent: it
// merges on its old checks when what landed cannot matter to it, and else it is
// checked again on top of that. The fake GitHub reports a merge that skips this.
func TestMainMovesAtTheMerge(t *testing.T) {
	const code, docs = "internal/orders/orders.go", "docs/orders.md"
	land := func(files ...string) func(*night) {
		return func(n *night) {
			c := runnertest.Commit{Msg: "Theirs", Files: map[string]string{}}
			for _, f := range files {
				c.Files[f] = "mine" // the same text, so that it does not conflict
			}
			n.remote.Land(c)
		}
	}
	for name, tc := range map[string]struct {
		mine   string
		during func(*night) // while GitHub merges, which it then does not
		before func(*night) // after the last look, before the merge
		first  func(*night) // while the checks run
		queue  bool
		strict bool
		pushes int // 1 is no rebase
		asks   int // for the merge
	}{
		"nothing moves":                              {mine: code, pushes: 1, asks: 1},
		"GitHub says so, and nothing shows":          {mine: code, during: func(*night) {}, pushes: 1, asks: 2},
		"an empty commit lands during the merge":     {mine: code, during: land(), pushes: 1, asks: 2},
		"code lands during the merge":                {mine: code, during: land("internal/stock/stock.go"), pushes: 2, asks: 2},
		"the same file lands during the merge":       {mine: code, during: land(code), pushes: 2, asks: 2},
		"a document lands during the merge":          {mine: code, during: land("README.md"), pushes: 1, asks: 2},
		"code lands during the merge of a document":  {mine: docs, during: land(code), pushes: 1, asks: 2},
		"the same document lands during the merge":   {mine: docs, during: land(docs), pushes: 2, asks: 2},
		"code lands after the last look":             {mine: code, before: land("internal/stock/stock.go"), pushes: 2, asks: 1},
		"a document lands after the last look":       {mine: code, before: land("README.md"), pushes: 1, asks: 1},
		"code lands while its checks run":            {mine: code, first: land("internal/stock/stock.go"), pushes: 2, asks: 1},
		"a document lands, and the rules are strict": {mine: code, first: land("README.md"), strict: true, pushes: 2, asks: 1},
		"code lands, and there is a merge queue":     {mine: code, first: land("internal/stock/stock.go"), queue: true, pushes: 1, asks: 1},
	} {
		t.Run(name, func(t *testing.T) {
			n := one(t, nil, writes(tc.mine))
			n.hub.Queue, n.hub.UpToDate = tc.queue, tc.strict
			if tc.during != nil {
				n.hub.Meanwhile = func() bool {
					n.hub.Meanwhile = nil
					tc.during(n)
					return true
				}
			}
			asks := 0
			n.calls.Fault = func(_ int, name string) runnertest.Fault {
				switch {
				case name == "github.Merge":
					asks++
				case name == "github.DefaultBranchHead" && tc.before != nil:
					tc.before(n)
					tc.before = nil
				}
				return runnertest.None
			}
			n.until(func() bool { return n.attempt("WL-1").PRNumber != 0 })
			if tc.first != nil {
				tc.first(n)
			}
			n.play()
			a := n.attempt("WL-1")
			if a.State != model.AttemptLanded || len(a.Agents) != 1 || a.Repairs+a.Reruns != 0 {
				t.Errorf("it is %s after %d agents", a.State, len(a.Agents))
			}
			pushes := 0
			for _, p := range n.remote.Pushes() {
				if strings.HasPrefix(p, a.Branch+" ") {
					pushes++
				}
			}
			if pushes != tc.pushes || asks != tc.asks {
				t.Errorf("pushed %d times and asked for the merge %d times; want %d and %d", pushes, asks, tc.pushes, tc.asks)
			}
			if p := n.calls.Problems(); len(p) > 0 {
				t.Error(p)
			}
			if t.Failed() {
				t.Logf("\n%s", n.story())
			}
		})
	}
}

// TestNoMergeWithoutTheNewestCommit merges nothing while GitHub does not say
// what the newest commit of the default branch is.
func TestNoMergeWithoutTheNewestCommit(t *testing.T) {
	n := one(t, nil, writes("a.go"))
	silent, merged := false, false
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		switch {
		case name == "github.DefaultBranchHead" && silent:
			return runnertest.Fail
		case name == "github.Merge":
			merged = true
		}
		return runnertest.None
	}
	n.until(func() bool { return n.attempt("WL-1").PRNumber != 0 })
	silent = true
	n.minutes(20)
	if merged || n.attempt("WL-1").EndedAt != nil {
		t.Errorf("it merged, or gave up\n%s", n.story())
	}
	silent = false
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded {
		t.Errorf("it is %s\n%s", a.State, n.story())
	}
}

// TestTwoReadyAtOnce has two changes pass at the same moment. The second one is
// checked again on top of the first.
func TestTwoReadyAtOnce(t *testing.T) {
	n := newNight(t, runnertest.Limits(), func(spec runner.Spec) runnertest.Script { return writes(spec.Task + ".go")(spec) }, "WL-1", "WL-2")
	n.play()
	if len(n.hub.Merges()) != 2 || len(n.remote.Pushes()) != 3 {
		t.Errorf("merged %q after the pushes %q\n%s", n.hub.Merges(), n.remote.Pushes(), n.story())
	}
	if p := n.calls.Problems(); len(p) > 0 {
		t.Error(p)
	}
}
