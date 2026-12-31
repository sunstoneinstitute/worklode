package runner_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// TestMergedByHandBeforeTheRun tells the server before the run asks for a task,
// because the first one may be what waited for the merge.
func TestMergedByHandBeforeTheRun(t *testing.T) {
	for _, narrow := range []bool{false, true} {
		n := leftBefore(t, "it adds a migration", good)
		n.server.NoGoingOn = narrow
		n.hub.MergeAs(1)
		want := []model.MergedPullRequest{{Repo: "o/r", Number: 1, MergeSHA: n.remote.Main()}}
		var told []model.MergedPullRequest
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if name == "server.NextAttempt" && told == nil {
				told = append([]model.MergedPullRequest{}, n.server.ByHand()...)
			}
			return runnertest.None
		}
		n.play()
		if !slices.Equal(told, want) || !slices.Equal(n.server.ByHand(), want) {
			t.Errorf("before the first task the server knew %+v, and in the end %+v\n%s", told, n.server.ByHand(), n.story())
		}
		if !n.said("WL-7: pull request #1, which a run had left to a person, has merged as ") {
			t.Errorf("nobody said so:\n%s", n.story())
		}
	}
}

// TestMergedByHandInTheNight frees what waits for it within minutes, also when
// the runner dies or a call fails at any moment.
func TestMergedByHandInTheNight(t *testing.T) {
	play := func(merge bool, at int, fault runnertest.Fault) *night {
		n := leftBefore(t, "it adds a migration", good)
		n.hub.Queue = true // it tests WL-1 together with what the person merged
		merged := !merge
		n.calls.Fault = func(k int, name string) runnertest.Fault {
			if name == "github.OpenPullRequest" {
				n.server.Hold("WL-1", "WL-7")
			}
			if !merged && n.clock.Now().Sub(n.server.Record().CreatedAt) > 75*time.Minute { // the run began after an hour, and WL-1 is checked for 8 minutes
				merged = true
				n.hub.MergeAs(1)
			}
			if k == at {
				return fault
			}
			return runnertest.None
		}
		n.play()
		return n
	}
	if a := play(false, 0, runnertest.None).attempt("WL-1"); a.ParkReason != model.ParkWaits {
		t.Fatalf("without the merge it came to %s (%s)", a.State, a.ParkReason)
	}
	whole := play(true, 0, runnertest.None)
	if a := whole.attempt("WL-1"); a.State != model.AttemptLanded {
		t.Fatalf("it came to %s\n%s", a.State, whole.story())
	}
	names := whole.calls.Names()
	for at := slices.Index(names, "github.Merge") - 25; at < len(names); at++ {
		for _, fault := range []runnertest.Fault{runnertest.Kill, runnertest.LoseReply, runnertest.Fail} {
			n := play(true, at, fault)
			if a := n.attempt("WL-1"); a.State != model.AttemptLanded || len(n.server.ByHand()) != 1 {
				t.Fatalf("fault %d at call %d (%s): it came to %s, %q, and the server knows %+v\n%s", fault, at, names[at-1], a.State, a.Note, n.server.ByHand(), n.story())
			}
			if err := n.clean(); err != nil {
				t.Errorf("fault %d at call %d: %v", fault, at, err)
			}
		}
	}
}

// TestLookingHoldsNothingUp plays a night in which nobody can say how the pull
// request does, and one with a server that does not want to know.
func TestLookingHoldsNothingUp(t *testing.T) {
	play := func(change func(*night)) *night {
		n := leftBefore(t, "it adds a migration", good)
		n.server.NoGoingOn = true // a run that may go on with it does wait for GitHub
		change(n)
		n.play()
		return n
	}
	quiet := play(func(*night) {}).attempt("WL-1")
	for what, n := range map[string]*night{
		"GitHub does not answer": play(func(n *night) {
			n.calls.Fault = func(_ int, name string) runnertest.Fault {
				if name == "github.Standing" {
					return runnertest.Fail
				}
				return runnertest.None
			}
		}),
		"an old server": play(func(n *night) {
			n.server.OldServer = true
			n.hub.MergeAs(1)
		}),
	} {
		a := n.attempt("WL-1")
		if a.State != model.AttemptLanded || !a.StartedAt.Equal(quiet.StartedAt) || !a.EndedAt.Equal(*quiet.EndedAt) || len(n.server.ByHand()) > 0 {
			t.Errorf("%s: it came to %s, from %s to %s, and without that from %s to %s\n%s", what, a.State, a.StartedAt, a.EndedAt, quiet.StartedAt, quiet.EndedAt, n.story())
		}
		if said := strings.Count(n.story(), "the server does not take which pull requests"); (said == 1) != (what == "an old server") {
			t.Errorf("%s: the log speaks %d times of the server\n%s", what, said, n.story())
		}
	}
}

// TestClosedByHand is asked about once an hour, and an open one every five
// minutes.
func TestClosedByHand(t *testing.T) {
	count := func(closed bool) int {
		n := leftBefore(t, "it adds a migration", good)
		n.server.NoGoingOn = true
		n.hub.CheckTime = 2 * time.Hour
		if closed {
			n.hub.Edit(1, func(p *run.PullRequest) { p.Open = false })
		}
		n.minutes(85)
		return n.calls.Count("github.Standing")
	}
	if open, closed := count(false), count(true); open < 15 || open > 18 || closed != 2 {
		t.Errorf("in 85 minutes it asked %d times about an open one, and %d times about a closed one", open, closed)
	}
}

// TestMergedAMomentAgo looks again after five minutes, not after an hour.
func TestMergedAMomentAgo(t *testing.T) {
	n := leftBefore(t, "it adds a migration", good)
	n.hub.MergeAs(1)
	n.hub.Lags = func() bool { return n.calls.Count("github.Standing") < 2 }
	n.minutes(7)
	if got := n.server.ByHand(); len(got) != 1 {
		t.Errorf("the server knows %+v\n%s", got, n.story())
	}
}

// TestStandingOfAMergedPullRequest names the commit only when the default
// branch has it.
func TestStandingOfAMergedPullRequest(t *testing.T) {
	sha := strings.Repeat("cd", 20)
	const pull = "GET " + repoPath + "/pulls/7"
	compare := "GET " + repoPath + "/compare/" + sha + "..." + mainSHA
	body := func(base string) string {
		return `{"number":7,"state":"closed","merged":true,"merge_commit_sha":"` + sha + `","user":{"login":"our-app[bot]","type":"Bot"},
			"head":{"sha":"` + headSHA + `","ref":"b","repo":{"id":1}},"base":{"ref":"` + base + `","repo":{"id":1}}}`
	}
	for what, tc := range map[string]struct {
		set  func(h *hub)
		want string
		bad  bool
	}{
		"on the default branch":     {set: func(h *hub) { h.reply[compare] = `{"behind_by":0,"ahead_by":3}` }, want: sha},
		"no longer there":           {set: func(h *hub) { h.reply[compare] = `{"behind_by":1}` }},
		"GitHub has no such commit": {set: func(*hub) {}},
		"GitHub leaves that out":    {set: func(h *hub) { h.reply[compare] = `{}` }},
		"into another branch":       {set: func(h *hub) { h.reply[pull], h.reply[compare] = body("release"), `{"behind_by":0}` }},
		"no answer": {bad: true, set: func(h *hub) {
			h.reply[compare], h.code[compare] = `{}`, http.StatusBadGateway
		}},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHub(t)
			h.reply["POST /graphql"], h.reply[pull] = `{"data":{"viewer":{"login":"our-app[bot]"}}}`, body("main")
			tc.set(h)
			got, err := h.client("").Standing(t.Context(), 7)
			if (err != nil) != tc.bad || got.MergeSHA != tc.want || !tc.bad && (got.Open || !got.Merged || got.Branch != "b") {
				t.Errorf("GitHub says %+v, %v", got, err)
			}
		})
	}
}

var _ runner.Reviews = (*runner.GitHubREST)(nil)
