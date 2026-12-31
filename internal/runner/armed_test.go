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

// repaired plays a task whose first check fails, and whose repair adds file.
// Somebody says yes to the pull request while the repair goes on.
func repaired(t *testing.T, file string, queue bool, yes func(*runnertest.Hub)) *night {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		if spec.Agent.Purpose == model.AgentRepair {
			s.Last = func(dir string) {
				runnertest.Write(dir, file, "more")
				runnertest.CommitAll(dir, "Mend "+spec.Task)
			}
		}
		return s
	})
	n.hub.Queue = queue
	n.hub.Checks = func(h runnertest.Head) run.Check {
		if h.Nth == 1 {
			return run.Check{Conclusion: "failure", Log: "--- FAIL: TestIt"}
		}
		return run.Check{}
	}
	said := false
	n.calls.Fault = func(int, string) runnertest.Fault {
		if !said && yes != nil && n.hub.PRs() > 0 && len(n.server.Record().Attempts[0].Agents) > 1 {
			said = true
			yes(n.hub)
		}
		return runnertest.None
	}
	return n
}

// TestNothingUnseenMergesOnAYes keeps a repair that a person has to look at off
// a pull request that a person has said yes to.
func TestNothingUnseenMergesOnAYes(t *testing.T) {
	copied := runner.SavedPrefix + runnertest.Branch("WL-1")
	for what, tc := range map[string]struct {
		yes  func(*runnertest.Hub)
		says string
	}{
		"an order to merge": {func(h *runnertest.Hub) { h.Arm(1, "alice") }, "alice told GitHub to merge #1"},
		"an approval":       {func(h *runnertest.Hub) { h.Approve(1, "alice") }, "alice approved #1"},
	} {
		for _, queue := range []bool{false, true} {
			t.Run(what, func(t *testing.T) {
				n := repaired(t, "secret/more.txt", queue, tc.yes)
				n.play()
				a := n.attempt("WL-1")
				want := tc.says + ", and what the run did since needs a person: it changes secret/more.txt. It is in branch " + copied +
					", and not on #1. Push it to " + runnertest.Branch("WL-1") + " if you agree."
				if a.State != model.AttemptParked || a.ParkReason != model.ParkReview || a.Note != want || !strings.Contains(a.SavedAt, copied) {
					t.Errorf("it came to %s (%s), kept at %q:\n%s\n%s", a.State, a.ParkReason, a.SavedAt, a.Note, n.story())
				}
				if len(n.hub.Merges()) > 0 || n.remote.Files(runnertest.Branch("WL-1"))["secret/more.txt"] != "" {
					t.Errorf("the repair is on the pull request, and merged are %q", n.hub.Merges())
				}
				if n.remote.Files(copied)["secret/more.txt"] == "" {
					t.Error("the repair is not in the copy")
				}
				if err := n.clean(); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// TestUnseenChangeAndADeadRunner kills the runner at every call around that.
func TestUnseenChangeAndADeadRunner(t *testing.T) {
	arm := func(h *runnertest.Hub) { h.Arm(1, "alice") }
	whole := repaired(t, "secret/more.txt", true, arm)
	whole.play()
	names := whole.calls.Names()
	asked := slices.Index(names, "github.Yes")
	if asked < 0 {
		t.Fatal("nobody asked")
	}
	for at := asked - 5; at < len(names); at++ {
		for _, fault := range []runnertest.Fault{runnertest.Kill, runnertest.Fail} {
			n := repaired(t, "secret/more.txt", true, arm)
			before := n.calls.Fault
			n.calls.Fault = func(k int, name string) runnertest.Fault {
				before(k, name)
				if k == at {
					return fault
				}
				return runnertest.None
			}
			n.play()
			if a := n.attempt("WL-1"); a.ParkReason != model.ParkReview || len(n.hub.Merges()) > 0 || !strings.Contains(a.Note, "alice told GitHub") {
				t.Fatalf("fault %d at call %d (%s): %s, %q, merged %q\n%s", fault, at, names[at-1], a.State, a.Note, n.hub.Merges(), n.story())
			}
		}
	}
}

// TestHarmlessRepairOfAnArmedMerge is pushed as ever, and merges on the
// person's order.
func TestHarmlessRepairOfAnArmedMerge(t *testing.T) {
	for _, queue := range []bool{false, true} {
		n := repaired(t, "more.txt", queue, func(h *runnertest.Hub) { h.Arm(1, "alice") })
		n.play()
		if a := n.attempt("WL-1"); a.State != model.AttemptLanded || len(n.hub.Merges()) != 1 || n.calls.Count("github.Disarm") > 0 {
			t.Errorf("queue %t: it came to %s, %q\n%s", queue, a.State, a.Note, n.story())
		}
	}
}

// TestArmedDuringThePush is the moment between the question and the push.
func TestArmedDuringThePush(t *testing.T) {
	for _, refused := range []bool{false, true} {
		n := repaired(t, "secret/more.txt", true, nil)
		n.hub.NoDisarm = refused
		pushes := 0
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if name == "repo.Push" {
				if pushes++; pushes == 2 {
					n.hub.Arm(1, "alice")
				}
			}
			return runnertest.None
		}
		n.play()
		a, end := n.attempt("WL-1"), n.server.Record().EndNote
		const said = "alice told GitHub to merge #1 while the run pushed to it"
		if a.ParkReason != model.ParkReview || !strings.Contains(a.Note, said) || !strings.Contains(a.Note, "t changes secret/more.txt") || a.SavedAt != "" {
			t.Errorf("refused %t: it came to %s, %q\n%s", refused, a.State, a.Note, n.story())
		}
		if refused != strings.HasPrefix(end, "WL-1: "+said+", and that needs a person: it changes secret/more.txt. GitHub does not let the run take the order back") {
			t.Errorf("refused %t: the run's note is %q", refused, end)
		}
		if refused == strings.Contains(a.Note, "took the order back") || !refused && len(n.hub.Merges()) > 0 {
			t.Errorf("refused %t: %q, and merged are %q", refused, a.Note, n.hub.Merges())
		}
	}
}

// armedInPush is that moment, with what more goes wrong from the push on: fault
// is asked about each call after it, the push itself being the first one.
func armedInPush(t *testing.T, queue, refused bool, fault func(k int, name string) runnertest.Fault) *night {
	n := repaired(t, "secret/more.txt", queue, nil)
	n.hub.NoDisarm = refused
	pushes, since := 0, 0
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "repo.Push" {
			if pushes++; pushes == 2 {
				n.hub.Arm(1, "alice")
			}
		}
		if pushes < 2 {
			return runnertest.None
		}
		since++
		return fault(since, name)
	}
	return n
}

// told is whether a person hears first of all that a change merged, or may,
// that nobody may have looked at.
func (n *night) told() bool {
	return strings.HasPrefix(n.server.Record().EndNote, "WL-1: ") && strings.Contains(n.server.Record().EndNote, "#1")
}

// TestArmedDuringThePushAndTrouble breaks each call after that push once.
func TestArmedDuringThePushAndTrouble(t *testing.T) {
	for _, queue := range []bool{false, true} {
		for _, refused := range []bool{false, true} {
			var names []string
			armedInPush(t, queue, refused, func(_ int, name string) runnertest.Fault {
				names = append(names, name)
				return runnertest.None
			}).play()
			last := len(names) - 1 // of the attempt; what follows is the end of the run
			for names[last] != "server.UpdateAttempt" {
				last--
			}
			for at, name := range names[:last+1] {
				for _, fault := range []runnertest.Fault{runnertest.Kill, runnertest.LoseReply, runnertest.Fail} {
					n := armedInPush(t, queue, refused, func(k int, _ string) runnertest.Fault {
						if k == at+1 {
							return fault
						}
						return runnertest.None
					})
					n.play()
					a := n.attempt("WL-1")
					if a.ParkReason != model.ParkReview || !strings.Contains(a.Note, "alice told GitHub to merge #1") || len(n.hub.Merges()) > 0 && !(refused && n.told()) {
						t.Fatalf("queue %t, refused %t, fault %d at call %d (%s): %s (%s), %q, merged %q, the run's note is %q\n%s",
							queue, refused, fault, at, name, a.State, a.ParkReason, a.Note, n.hub.Merges(), n.server.Record().EndNote, n.story())
					}
				}
			}
		}
	}
}

// TestArmedDuringThePushAndALostMachine has another machine go on from there.
// It cannot know which commit the person saw.
func TestArmedDuringThePushAndALostMachine(t *testing.T) {
	for _, slow := range []bool{false, true} { // whether the checks still run when it comes
		for _, refused := range []bool{false, true} {
			for at := 1; at < 12; at++ {
				n := armedInPush(t, false, refused, func(k int, _ string) runnertest.Fault {
					if k == at {
						return runnertest.Kill
					}
					return runnertest.None
				})
				if slow {
					n.hub.CheckTime = 40 * time.Minute
				}
				n.start()
				for killed := false; !killed; {
					var done bool
					if done, killed, _ = n.pass(); done {
						t.Fatalf("nobody was killed at call %d\n%s", at, n.story())
					}
					_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
				}
				n.gone()
				n.play()
				merged := len(n.hub.Merges()) > 0
				if a := n.attempt("WL-1"); merged && !n.told() && !strings.Contains(a.Note, "Look at it first.") || slow && !refused && merged || !strings.Contains(a.Note, "#1") {
					t.Errorf("slow %t, refused %t, call %d: %s, %q, merged %q, the run's note is %q\n%s", slow, refused, at, a.State, a.Note, n.hub.Merges(), n.server.Record().EndNote, n.story())
				}
			}
		}
	}
}

// TestSince tells what the run did from what others landed.
func TestSince(t *testing.T) {
	const table = "db/1.sql"
	paths := func(d run.Diff) (out []string) {
		for _, f := range d.Files {
			out = append(out, f.Path)
		}
		return out
	}
	for what, tc := range map[string]struct {
		next func(o *origin, ws string)
		want []string
	}{
		"nothing": {next: func(*origin, string) {}},
		"a rebase, where others changed the same file": {next: func(o *origin, ws string) {
			o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n", "db/0.sql": "theirs\n"})
			sh(t, ws, "pull", "--quiet", "--rebase", o.url, "main")
		}},
		"a merge of the default branch": {next: func(o *origin, ws string) {
			o.push("main", map[string]string{"db/0.sql": "theirs\n"})
			sh(t, ws, "pull", "--quiet", "--no-rebase", "--no-edit", o.url, "main")
		}},
		"a file more": {want: []string{"db/2.sql"}, next: func(_ *origin, ws string) {
			write(t, ws, "db/2.sql", "2\n")
			commit(t, ws, "Add 2")
		}},
		"other text in a file that was there": {want: []string{table}, next: func(_ *origin, ws string) {
			write(t, ws, table, "other\n")
			commit(t, ws, "Mend 1")
		}},
		"another mode": {want: []string{table}, next: func(_ *origin, ws string) {
			sh(t, ws, "update-index", "--chmod=+x", table)
			sh(t, ws, "commit", "--quiet", "-m", "Make it run")
			sh(t, ws, "reset", "--quiet", "--hard")
		}},
		"a rebase and a line in another place": {want: []string{"README.md"}, next: func(o *origin, ws string) {
			o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n"})
			sh(t, ws, "pull", "--quiet", "--rebase", o.url, "main")
			write(t, ws, "README.md", "four\nzero\none\ntwo\nthree\n")
			commit(t, ws, "Mend it")
		}},
		"a rebase and other lines": {want: []string{"README.md"}, next: func(o *origin, ws string) {
			o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n"})
			sh(t, ws, "pull", "--quiet", "--rebase", o.url, "main")
			write(t, ws, "README.md", "zero\none\ntwo\nthree\nfive\n")
			commit(t, ws, "Mend it")
		}},
	} {
		t.Run(what, func(t *testing.T) {
			o := newOrigin(t)
			ws, base := o.workspace(o.repo)
			write(t, ws, table, "1\n")
			write(t, ws, "logo.png", "\x00\x01")
			write(t, ws, "README.md", "one\ntwo\nthree\nfour\n")
			commit(t, ws, "Add 1")
			shown := save(t, o.repo, export(t, ws, base)).SHA
			tc.next(o, ws)
			if _, err := o.repo.Rebase(t.Context(), task); err != nil && what != "nothing" {
				t.Logf("the default branch is not here: %v", err)
			}
			save(t, o.repo, export(t, ws, base))
			was, now, fresh, err := o.repo.Since(t.Context(), task, shown, "")
			if err != nil || !slices.Equal(paths(fresh), tc.want) || len(was.Files) != 3 || slices.Contains(paths(now), "db/0.sql") {
				t.Errorf("new are %q, of %q, before %q, %v", paths(fresh), paths(now), paths(was), err)
			}
			if _, now, fresh, err := o.repo.Since(t.Context(), task, strings.Repeat("ab", 20), ""); err != nil || len(fresh.Files) != len(now.Files) {
				t.Errorf("since a commit that is not here, new are %q, %v", paths(fresh), err)
			}
		})
	}
}

// TestYes reads what people have said for a merge.
func TestYes(t *testing.T) {
	const reviews = "GET " + repoPath + "/pulls/7/reviews"
	approval := func(login, state, at string) string {
		return `{"id":1,"state":"` + state + `","user":{"login":"` + login + `","type":"User"},"submitted_at":"2026-01-02T0` + at + `:00:00Z"}`
	}
	for what, tc := range map[string]struct {
		set  func(h *hub)
		want runner.Yes
	}{
		"nobody": {func(*hub) {}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA}},
		"an order to merge": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"open","auto_merge":{"enabled_by":{"login":"alice"},"merge_method":"squash"}`)
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Armed: "alice"}},
		"a closed one": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"closed","auto_merge":{"enabled_by":{"login":"alice"}}`)
		}, runner.Yes{Number: 7, HeadSHA: headSHA}},
		"a merged one": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"closed","merged":true,"created_at":"2026-01-02T02:00:00Z"`)
		}, runner.Yes{Number: 7, HeadSHA: headSHA, Merged: true, OpenedAt: time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC)}},
		"none": {func(h *hub) { h.reply["GET "+repoPath+"/pulls"] = `[]` }, runner.Yes{}},
		"the last word counts": {func(h *hub) {
			h.reply[reviews] = "[" + approval("alice", "APPROVED", "1") + "," + approval("bob", "APPROVED", "2") + "," + approval("bob", "DISMISSED", "3") + "," + approval("alice", "COMMENTED", "4") + "]"
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Approved: "alice"}},
		"a reader": {func(h *hub) {
			h.reply[reviews] = "[" + approval("mallory", "APPROVED", "1") + "]"
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA}},
		"GitHub does not say who may write": {func(h *hub) {
			h.reply[reviews] = "[" + approval("carol", "APPROVED", "1") + "]"
			h.reply["GET "+repoPath+"/collaborators/carol/permission"] = `{"message":"Resource not accessible by integration"}`
			h.code["GET "+repoPath+"/collaborators/carol/permission"] = http.StatusForbidden
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Approved: "carol"}},
		"in the queue": {func(h *hub) {
			h.reply["GET "+repoPath+"/rules/branches/main"] = `[{"type":"merge_queue","parameters":{"merge_method":"SQUASH"}}]`
			h.reply["GET "+repoPath+"/issues/7/events"] = `[{"event":"added_to_merge_queue"},{"event":"removed_from_merge_queue"},{"event":"added_to_merge_queue"}]`
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Queued: true}},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHub(t)
			h.reply["POST /graphql"] = `{"data":{"viewer":{"login":"our-app[bot]"}}}`
			for _, who := range []string{"alice", "bob"} {
				h.reply["GET "+repoPath+"/collaborators/"+who+"/permission"] = `{"permission":"write"}`
			}
			h.reply["GET "+repoPath+"/collaborators/mallory/permission"] = `{"permission":"read"}`
			tc.set(h)
			if got, err := h.client("").Yes(t.Context(), "b", 0); err != nil || got != tc.want {
				t.Errorf("GitHub says %+v, %v", got, err)
			}
		})
	}
}

// TestDisarm takes an order back, or hears that GitHub does not allow it.
func TestDisarm(t *testing.T) {
	const pull, post = "GET " + repoPath + "/pulls/7", "POST /graphql"
	armed := pullBody(`"state":"open","auto_merge":{"enabled_by":{"login":"alice"}}`)
	for what, tc := range map[string]struct {
		set func(h *hub)
		ok  bool
	}{
		"there is none": {ok: true, set: func(h *hub) { h.reply[pull] = pullBody(`"state":"open","auto_merge":null`) }},
		"it goes": {ok: true, set: func(h *hub) {
			h.extra = func(_ http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/graphql" {
					h.reply[pull] = pullBody(`"state":"open"`)
				}
				return false
			}
		}},
		"it still stands":           {set: func(*hub) {}},
		"GitHub does not allow it":  {set: func(h *hub) { h.reply[post] = `{"errors":[{"message":"Resource not accessible by integration"}]}` }},
		"no GraphQL for this token": {set: func(h *hub) { h.code[post] = http.StatusForbidden }},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHub(t)
			h.reply[pull], h.reply[post] = armed, `{"data":{}}`
			tc.set(h)
			err := h.client("").Disarm(t.Context(), 7)
			if tc.ok != (err == nil) || !tc.ok && !isRefused(err) {
				t.Errorf("GitHub says %v", err)
			}
			if sent := h.sent[post]; what == "it goes" && (!strings.Contains(sent, "disablePullRequestAutoMerge") || !strings.Contains(sent, "PR_7")) {
				t.Errorf("sent %s", sent)
			}
		})
	}
}
