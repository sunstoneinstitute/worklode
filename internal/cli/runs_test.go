package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func renderRun(render func(w io.Writer)) string {
	var b strings.Builder
	render(&b)
	return b.String()
}

func wantAll(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func testRun() model.Run {
	started := time.Date(2026, 7, 19, 22, 0, 0, 0, time.UTC)
	ended := started.Add(8 * time.Hour)
	return model.Run{
		ID: 12, State: model.RunEnded, CreatedAt: started, EndedAt: &ended, EndReason: model.RunEndExpired,
		AuthorizedBy: "ada", SpentMicros: 41_204_000,
		Limits: model.RunLimits{Projects: []string{"worklode"}, Kinds: []string{"bug", "chore"}, MaxAgents: 3,
			BudgetMicros: 60_000_000, TaskMicros: 10_000_000, ExpiresAt: ended, MaxRestarts: 1, MaxRepairs: 2},
	}
}

func reportItems(n int, reason model.ParkReason) (out []model.RunReportItem) {
	for i := range n {
		out = append(out, model.RunReportItem{Task: fmt.Sprintf("WL-%d", i+1), Title: "Fix the thing", Reason: reason,
			State: model.AttemptParked, Repo: "sunstone/worklode", PRNumber: int64(100 + i), SpentMicros: 1_500_000})
	}
	return out
}

func TestRunReportRender(t *testing.T) {
	t.Parallel()
	rep := model.RunReport{Run: testRun(), Landed: reportItems(9, ""), LeftOver: 4,
		NeedsYou: []model.RunReportItem{
			{Task: "WL-50", Title: "Change a table", Reason: model.ParkReview, Repo: "sunstone/worklode", PRNumber: 7, Note: "It adds a\nmigration."},
			{Task: "WL-51", Title: "Which colour", Reason: model.ParkBlocked, Note: "The task names no colour"},
			{Task: "WL-52", Title: "Cut short", Reason: model.ParkStopped},
			{Task: "WL-53", Title: "Cut short with a pull request", Reason: model.ParkStopped, Repo: "sunstone/worklode", PRNumber: 8},
		}}
	got := renderRun(func(w io.Writer) { RunReportRender(w, rep) })
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if want := "9 landed, 3 need you, $41.20 of $60.00 spent."; lines[0] != want {
		t.Errorf("first line = %q, want %q", lines[0], want)
	}
	if len(lines) > reportHeight {
		t.Errorf("%d lines, want at most %d:\n%s", len(lines), reportHeight, got)
	}
	wantAll(t, got,
		"its time was up",
		"It needs your review: It adds a migration. Merge #7, or send it back.",
		"Its agent could not go on: The task names no colour. Answer in the task and name it in the next run (--task WL-51).",
		"The run ended before it was finished. Read #8 and merge it if its checks passed, or send it back.",
		"To send one back, write on its pull request what to change, and request changes there or name the task",
		"The next run goes on by itself with 1 task: WL-52.",
		"4 tasks ready that the run did not get to.")
	if a, b := strings.Index(got, "Needs you"), strings.Index(got, "Landed\n"); a < 0 || b < a {
		t.Errorf("what needs the person must come first:\n%s", got)
	}
	if strings.Contains(got, "WARNING") {
		t.Errorf("a warning without a reason:\n%s", got)
	}

	// A long night: the landed list gives way, what needs the person does not.
	rep.Landed = reportItems(40, "")
	rep.NeedsYou = reportItems(6, model.ParkChecks)
	got = renderRun(func(w io.Writer) { RunReportRender(w, rep) })
	if n := strings.Count(got, "\n"); n > reportHeight {
		t.Errorf("%d lines, want at most %d:\n%s", n, reportHeight, got)
	}
	if n := strings.Count(got, "checks still fail"); n != 6 {
		t.Errorf("%d of 6 tasks that need the person are listed", n)
	}
	wantAll(t, got, "40 landed, 6 need you", "more\n")

	// A quiet one, still going on, with a broken meter.
	r := testRun()
	r.State, r.EndedAt, r.ReservedMicros, r.OverspentMicros = model.RunActive, nil, 10_000_000, 250_000
	got = renderRun(func(w io.Writer) {
		RunReportRender(w, model.RunReport{Run: r, NeedsYou: reportItems(1, model.ParkReview), Underway: reportItems(2, "")})
	})
	wantAll(t, got, "0 landed, 1 needs you, $41.20 of $60.00 spent, $10.00 held for running agents.",
		"Run 12: active, until", "WARNING: agents spent $0.25 more", "2 tasks still under way: WL-1, WL-2.")
	if strings.Contains(got, "Landed\n") {
		t.Errorf("an empty list is printed:\n%s", got)
	}

	// On a person's plan nothing of it is money.
	r.State, r.EndedAt, r.EndReason, r.ReservedMicros, r.Limits.OnPlan = model.RunEnded, new(r.CreatedAt), model.RunEndBudget, 0, true
	got = renderRun(func(w io.Writer) { RunReportRender(w, model.RunReport{Run: r}) })
	wantAll(t, got, "0 landed, 0 need you, $41.20 of $60.00 spent (at list price, on your plan, not billed).",
		"its budget or the plan was used up", "Agents used $0.25 more than was set aside for them")
	if strings.Contains(got, "WARNING") || strings.Contains(got, "money") {
		t.Errorf("a plan is told like money:\n%s", got)
	}
	wantAll(t, renderRun(func(w io.Writer) { RunTable(w, []model.Run{r}) }), " on plan ")
}

// TestUnconfirmedSpend: what a dead runner's agents may have cost is told
// apart from what they did cost.
func TestUnconfirmedSpend(t *testing.T) {
	t.Parallel()
	r := testRun()
	r.SpentMicros, r.UnconfirmedMicros = 12_000_000, 9_200_000
	r.Attempts = []model.RunAttempt{{Task: "WL-1", State: model.AttemptParked, SpentMicros: 12_000_000, UnconfirmedMicros: 9_200_000}}
	item := reportItems(1, model.ParkCrashed)
	item[0].SpentMicros, item[0].UnconfirmedMicros = 12_000_000, 9_200_000
	const money = "$2.80 of $60.00 spent, and up to $9.20 more that nobody could confirm"
	got := renderRun(func(w io.Writer) { RunReportRender(w, model.RunReport{Run: r, NeedsYou: item}) })
	wantAll(t, got, "1 needs you, "+money+".\n", "(up to $12.00")
	got = renderRun(func(w io.Writer) { RunRender(w, r) })
	wantAll(t, got, money+"\n", "up to $12.00")
	wantAll(t, renderRun(func(w io.Writer) { RunTable(w, []model.Run{r}) }), "up to $12.00")
}

// parkReasons is every reason a run leaves a task for.
var parkReasons = []model.ParkReason{model.ParkReview, model.ParkMergeOff, model.ParkChecks, model.ParkConflict,
	model.ParkCrashed, model.ParkUnsaved, model.ParkTaskBudget, model.ParkBudget, model.ParkBlocked, model.ParkClosed, model.ParkTaken,
	model.ParkDeploy, model.ParkStopped, model.ParkNoChange, model.ParkOutage, model.ParkWaits}

// sentences splits a text the way a reader does.
func sentences(s string) []string { return strings.SplitAfter(strings.ReplaceAll(s, "? ", ". "), ". ") }

// TestParkedAdvice: whatever is there of a task, its lines in the report are
// at most three short sentences, name all of it, and send nobody to what does
// not exist.
func TestParkedAdvice(t *testing.T) {
	t.Parallel()
	const long = "the first thing that happened to it is told here. The second one is less important. The third is not. The fourth neither."
	for _, there := range []struct {
		name  string
		pr    int64
		saved string
	}{
		{"nothing", 0, ""}, {"a copy", 0, "branch saved/x on vm"}, {"a pull request", 3, ""}, {"both", 3, "x.bundle and .patch on vm"},
	} {
		seen := map[string]model.ParkReason{}
		for _, r := range parkReasons {
			name := string(r) + " with " + there.name
			item := model.RunReportItem{Task: "WL-1", Reason: r, PRNumber: there.pr, SavedAt: there.saved}
			got := parkedAdvice(item)
			if strings.Contains(got, "left it to you") {
				t.Errorf("%s has no advice", r)
			}
			if other, ok := seen[got]; ok {
				t.Errorf("%s: reads the same as %s", name, other)
			}
			seen[got] = r

			item.Note = long
			for _, got := range []string{got, parkedAdvice(item)} {
				if all := sentences(got); len(all) > 3 || slices.ContainsFunc(all, func(s string) bool { return len(s) > 170 }) {
					t.Errorf("%s: too long to read in the morning: %q", name, got)
				}
				if there.saved != "" && !strings.Contains(got, there.saved) {
					t.Errorf("%s: does not say where its work is: %q", name, got)
				}
				if has := strings.Contains(got, "#3"); has != (there.pr != 0) {
					t.Errorf("%s: names #3: %t: %q", name, has, got)
				}
				rest := strings.NewReplacer("o not merge", "", "may not merge", "", "open its pull request", "", "It merged", "").Replace(got)
				if there.pr == 0 && (strings.Contains(rest, "pull request") || strings.Contains(rest, "erge")) {
					t.Errorf("%s: speaks of a pull request: %q", name, got)
				}
				// What is not on the pull request can be the part that matters.
				if there.saved != "" && strings.Contains(strings.ToLower(rest), "merge") {
					t.Errorf("%s: has a person merge a part of the change: %q", name, got)
				}
			}
			if got := parkedAdvice(item); !strings.Contains(got, moreToRead) {
				t.Errorf("%s: hides that there is more to read: %q", name, got)
			}
		}
	}

	for _, tc := range []struct {
		item model.RunReportItem
		want string
	}{
		{model.RunReportItem{Reason: model.ParkReview, SavedAt: "x.bundle and .patch on vm",
			Note: "It changes files under .github/workflows, so no machine may push it. If the .patch file is good, git fetch it."},
			"It needs your review: It changes files under .github/workflows, so no machine may push it. […] " +
				"Read it, then push it and open its pull request yourself. Its work is in x.bundle and .patch on vm."},
		{model.RunReportItem{Reason: model.ParkReview, PRNumber: 5, Note: "it changes stored data. The agent says: I guessed the size."},
			"It needs your review: it changes stored data. The agent says: I guessed the size. Merge #5, or send it back."},
		{model.RunReportItem{Reason: model.ParkMergeOff, PRNumber: 5, Note: "it is ready, and this run may not merge"},
			"It is ready, and this run may not merge. Read #5 and merge it, or send it back."},
		{model.RunReportItem{Reason: model.ParkConflict, PRNumber: 5, Note: "it conflicts with main, and an agent could not resolve it"},
			"It conflicts with main, and an agent could not resolve it. Rebase #5 and settle the conflict, or send it back."},
		{model.RunReportItem{Reason: model.ParkBlocked, SavedAt: "branch saved/x", Note: "which colour? Red or blue would both do."},
			"Its agent could not go on: which colour? Red or blue would both do. " +
				"Answer in the task and name it in the next run (--task WL-1); its work is in branch saved/x."},
		{model.RunReportItem{Reason: model.ParkClosed, PRNumber: 5, Note: "pull request #5 was closed without merging"},
			"Somebody closed #5. Abandon the task; to start again, correct and reopen it, and name it in the next run."},
		{model.RunReportItem{Reason: "new-one", PRNumber: 5}, "The run left it to you (new-one). Look at #5."},
	} {
		tc.item.Task = "WL-1"
		if got := parkedAdvice(tc.item); got != tc.want {
			t.Errorf("got  %q\nwant %q", got, tc.want)
		}
	}
	// What an agent wrote goes to a terminal.
	if got := parkedAdvice(model.RunReportItem{Reason: model.ParkBlocked, Note: "a\x1b]52;c;eA==\x07b\u009bc\u202ed"}); strings.ContainsAny(got, "\x1b\x07\u009b\u202e") {
		t.Errorf("control characters are printed: %q", got)
	}
	if got := parkedAdvice(model.RunReportItem{Reason: model.ParkCrashed, Note: strings.Repeat("word ", 90)}); len(got) > 400 || !strings.Contains(got, "… "+moreToRead) {
		t.Errorf("a sentence without an end: %q", got)
	}
}

// holds are tasks that have to be merged before something else.
func holds(tasks ...string) (out []model.MergeWait) {
	for _, t := range tasks {
		out = append(out, model.MergeWait{Task: t, Title: "Do " + model.Markdown(t), State: "in_review", Needs: model.NeedsMerge})
	}
	return out
}

// longNight is a night of 20 invented tasks, with everything a report can say.
func longNight() model.RunReport {
	r := testRun()
	r.Limits.Tasks = []string{"WL-301", "WL-302"} // and the others
	rep := model.RunReport{Run: r}
	item := func(id int, title string, cents, pr int64) model.RunReportItem {
		return model.RunReportItem{Task: fmt.Sprintf("WL-%d", id), Title: model.Markdown(title), Repo: "sunstone/worklode", PRNumber: pr, SpentMicros: cents * 10_000}
	}
	for i, title := range []string{"Show the plan's owner in lode doc list", "Name the missing scope when a token is refused",
		"Sort skills by last use", "Keep the search text when the page reloads", "Say which rule a lint error comes from",
		"Do not count archived docs in the overview", "Round costs up in the session list", "Stop the board from jumping after a drop",
		"Accept a short commit id in lode show", "Fix the empty state of the ideas page", "Trim spaces around a task's assignee"} {
		it := item(301+i, title, int64(90+37*i), int64(701+i))
		it.Note = "the workflow deploy.yml succeeded, and that counts as its deploy to dev"
		if i == 2 {
			it.Note = "its deploy to dev failed at first, and passed when it was repeated. The" + it.Note[3:] + "."
		}
		rep.Landed = append(rep.Landed, it)
	}
	for _, n := range []struct {
		title  string
		pr     int64
		reason model.ParkReason
		note   string
	}{
		{"Move the health check to its own port", 712, model.ParkDeploy, "the deploy job failed: the new pod never became ready"},
		{"Keep deleted ideas for 30 days", 713, model.ParkReview, "it changes stored data"},
		{"Warn before a lease runs out", 714, model.ParkReview, "The agent says: I guessed ten minutes"},
		{"Show who approved a document", 0, model.ParkBlocked, "The task does not say what to show for approvals from before March"},
		{"Load the graph page in parts", 715, model.ParkChecks, "TestGraphPages still fails after two repairs"},
		{"Group events by day", 716, model.ParkClosed, "pull request #716 was closed without merging"},
		{"Export the task list as CSV", 0, model.ParkBudget, ""},
		{"Show when a deleted idea goes", 717, model.ParkWaits, ""},
		{"Restore a deleted idea", 718, model.ParkWaits, ""},
	} {
		i := item(312+len(rep.NeedsYou), n.title, 240, n.pr)
		i.Reason, i.Note = n.reason, n.note
		if n.reason == model.ParkWaits {
			i.WaitsFor = holds("WL-313")
		}
		rep.NeedsYou = append(rep.NeedsYou, i)
	}
	rep.NotTaken = []model.RunLeftOut{{Task: "WL-321", Reason: "it is assigned to a person"}, {Task: "WL-322", Reason: "other work must be finished first"},
		{Task: "WL-323", Reason: "other work must be finished first"}}
	rep.StillOpen = []model.RunLeftBefore{{Run: 10, Task: "WL-288"}, {Run: 11, Task: "WL-290"}, {Run: 11, Task: "WL-294"}}
	return rep
}

// TestLongNightReadsInAMinute: a person reads about 250 words in a minute, and
// takes a ref or a cost in at a glance. What went well is a list to skim.
func TestLongNightReadsInAMinute(t *testing.T) {
	t.Parallel()
	got := renderRun(func(w io.Writer) { RunReportRender(w, longNight()) })
	before, landed, _ := strings.Cut(got, "\nLanded\n")
	list, rest, _ := strings.Cut(landed, "\n\n")
	words := slices.DeleteFunc(strings.Fields(before+rest), func(s string) bool { return strings.ContainsAny(s, "$#") || strings.Contains(s, "WL-") })
	if len(words) > 240 {
		t.Errorf("%d words to read, want at most 240:\n%s", len(words), got)
	}
	if n := strings.Count(list, "\n") + 1; n > 11 {
		t.Errorf("%d lines of what landed:\n%s", n, got)
	}
	if s := "\n  Deploys: seen as success of deploy.yml; WL-303: its deploy to dev failed at first, and passed when it was repeated.\n"; !strings.Contains(got, s) {
		t.Errorf("it does not say in one line how things landed:\n%s", got)
	}
	wantAll(t, got, "11 landed, 6 need you, 2 finished and held by another task, $41.20",
		"Merge #713, or send it back.\n      After that merge #717 (WL-319), #718 (WL-320), or let the next run do it.\n",
		"\nNamed, but not taken\n  other work must be finished first: WL-322, WL-323\n  it is assigned to a person: WL-321\n",
		"\nStill open from earlier runs: 3 tasks (run 10: WL-288; run 11: WL-290, WL-294).\n\nLanded\n")

	rep := longNight()
	for i := range 9 {
		rep.StillOpen = append(rep.StillOpen, model.RunLeftBefore{Run: 11, Task: fmt.Sprintf("WL-29%d", i)})
	}
	rep.LeftOver, rep.Landed = 2, nil
	got = renderRun(func(w io.Writer) { RunReportRender(w, rep) })
	wantAll(t, got, "12 tasks (run 10: WL-288; run 11: WL-290, WL-294, WL-290, WL-291, WL-292 and 6 more).")
	if strings.Contains(got, "did not get to") {
		t.Errorf("it says twice what a run of named tasks did not take:\n%s", got)
	}
}

// TestReportGivesTheCommands: a finished change that no machine may push comes
// with the lines to copy, whole, and they do what they say.
func TestReportGivesTheCommands(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	git := func(in string, args ...string) string {
		t.Helper()
		out, err := gitexec.Text(dir+"/"+in, append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	const branch = "NS-3-cache-the-go-build-in-the-checks"
	base := dir + "/" + branch
	item := model.RunReportItem{Task: "NS-3", Title: "Cache the Go build", Reason: model.ParkReview, Repo: "a/b", Branch: branch,
		SavedAt: base + ".bundle and .patch on vm",
		Note: "It changes files under .github/workflows, so no machine may push it. If the .patch file is good, git fetch " + branch +
			" from the .bundle file, push it and open its pull request. The agent says: I guessed the key."}
	report := func(i model.RunReportItem) string {
		return renderRun(func(w io.Writer) {
			RunReportRender(w, model.RunReport{Run: testRun(), NeedsYou: []model.RunReportItem{i}})
		})
	}
	want := "      It needs your review: It changes files under .github/workflows, so no machine may push it. The agent says: I guessed the key.\n" +
		"      Read the patch on vm:\n        " + base + ".patch\n" +
		"      If it is good, run there, in a clone of a/b:\n        git fetch origin\n" +
		"        git fetch " + base + ".bundle " + branch + ":" + branch + "\n        git push origin " + branch + "\n"
	got := report(item)
	wantAll(t, got, want+"        gh pr create --head "+branch+" --fill\n")
	if strings.Contains(got, moreToRead) {
		t.Errorf("something is cut:\n%s", got)
	}
	// The person's clone is older than what the change is built on.
	git("", "init", "-q", "--bare", "-b", "main", "hub")
	git("", "clone", "-q", "hub", "vm")
	git("vm", "commit", "-q", "--allow-empty", "-m", "one")
	git("vm", "push", "-q", "origin", "HEAD:main")
	git("", "clone", "-q", "hub", "mine")
	git("vm", "commit", "-q", "--allow-empty", "-m", "two")
	git("vm", "push", "-q", "origin", "HEAD:main")
	git("vm", "checkout", "-q", "-b", branch)
	git("vm", "commit", "-q", "--allow-empty", "-m", "the change")
	git("vm", "bundle", "create", "--quiet", base+".bundle", "refs/heads/"+branch, "--not", "origin/main")
	for l := range strings.Lines(got) {
		if words := strings.Fields(l); len(words) > 1 && words[0] == "git" {
			git("mine", words[1:]...)
		}
	}
	if is, want := git("hub", "rev-parse", branch), git("vm", "rev-parse", "HEAD"); is != want {
		t.Errorf("the commands pushed %s, want %s", is, want)
	}

	older := item
	older.PRNumber = 5
	if got := report(older); !strings.Contains(got, want+"      That brings #5 up to date.\n") || strings.Contains(got, "gh pr create") {
		t.Errorf("with a pull request:\n%s", got)
	}

	// Copying the lines must not put a credential on GitHub.
	secret := item
	secret.Note = "main.go holds a GitHub token, so no machine may push it. Revoke that if it is real, git fetch " + branch +
		" from the .bundle file, take it out of every commit, and push it and open its pull request."
	got = report(secret)
	wantAll(t, got, "It needs your review: main.go holds a GitHub token, so no machine may push it. "+
		"Revoke that if it is real, and take it out of every commit before you push.\n", "To mend it there, in a clone of a/b:\n        git fetch origin\n        git fetch "+base)
	if strings.Contains(got, "git push") || strings.Contains(got, moreToRead) {
		t.Errorf("a change with a credential in it:\n%s", got)
	}
	address := item
	address.Note = strings.ReplaceAll(strings.ReplaceAll(secret.Note, "a GitHub token", "an address"), "Revoke that if it is real", "To push it yourself")
	got = report(address)
	wantAll(t, got, "It needs your review: main.go holds an address, so no machine may push it. Take it out of every commit before you push.\n")
	if strings.Contains(got, "git push") || strings.Contains(got, moreToRead) {
		t.Errorf("a change with an address in it:\n%s", got)
	}
	secret.SavedAt = "/a b'c.bundle and .patch on vm and branch saved/x"
	wantAll(t, report(secret), `git fetch '/a b'\''c.bundle' `, "\n      Older work of it is in branch saved/x.\n")
}

// TestReportGroupsByWhatHolds: finished work is under the one task a person has
// to see to first, in an order in which it can merge.
func TestReportGroupsByWhatHolds(t *testing.T) {
	t.Parallel()
	waits := func(task string, pr int64, on ...model.MergeWait) model.RunReportItem {
		return model.RunReportItem{Task: task, Title: "Finish " + model.Markdown(task), Reason: model.ParkWaits, PRNumber: pr, Repo: "a/b", WaitsFor: on}
	}
	far := func(task, state string, needs model.MergeNeed) model.MergeWait {
		return model.MergeWait{Task: task, Title: "Do " + model.Markdown(task), State: state, Needs: needs}
	}
	part := func(task string, needs model.MergeNeed) model.MergeWait {
		w := far(task, "in_review", needs)
		w.Parent = "WL-80"
		return w
	}
	review := model.RunReportItem{Task: "WL-1", Title: "Add a column", Reason: model.ParkReview, PRNumber: 1, Repo: "a/b", Note: "it is a migration"}
	const or = ", or let the next run do it.\n"
	for name, tc := range map[string]struct {
		items []model.RunReportItem
		want  []string
	}{
		"a chain, listed backwards": {[]model.RunReportItem{review, waits("WL-3", 3, holds("WL-2")...), waits("WL-2", 2, holds("WL-1")...)},
			[]string{"1 needs you, 2 finished and held", "Merge #1, or send it back.\n      After that merge in this order #2 (WL-2), #3 (WL-3)" + or}},
		"two tasks hold it": {[]model.RunReportItem{review, waits("WL-3", 3, holds("WL-1", "WL-9")...)},
			[]string{"After that merge #3 (WL-3, once WL-9 is merged)" + or}},
		"the deploy counts too": {[]model.RunReportItem{review, waits("WL-3", 3, far("WL-1", "in_review", model.NeedsDeploy))},
			[]string{"After that merge #3 (WL-3, once WL-1 is deployed)" + or}},
		"a task the run did not do": {[]model.RunReportItem{waits("WL-3", 3, holds("WL-9")...), waits("WL-4", 4, holds("WL-9")...)},
			[]string{"0 landed, 0 need you, 2 finished", "\nHolds up finished work\n  WL-9  Do WL-9  (in review)\n      It has to be merged first. " +
				"After that merge a/b#3 (WL-3), a/b#4 (WL-4)" + or}},
		"merged, not deployed": {[]model.RunReportItem{waits("WL-3", 3, far("WL-9", "merged", model.NeedsDeploy))},
			[]string{"(merged)\n      It has merged and has to be deployed first. After that merge a/b#3 (WL-3, once WL-9 is deployed)" + or}},
		"nobody heard of the deploy": {[]model.RunReportItem{waits("WL-3", 3, far("WL-9", "merged", model.NeedsLook))},
			[]string{"It has merged, but Worklode has heard of no deploy of its repository. Look whether it is deployed. After that merge a/b#3 (WL-3).\n"}},
		"merged in part": {[]model.RunReportItem{waits("WL-3", 3, far("WL-9", "merged", model.NeedsMerge))},
			[]string{"not all of it is on the default branch. Look at its pull requests."}},
		"nothing holds it now": {[]model.RunReportItem{waits("WL-3", 3)},
			[]string{"0 need you, $", "The next run goes on by itself with 1 task: WL-3."}},
		"it needs a person as well": {[]model.RunReportItem{review, {Task: "WL-3", Title: "Drop a column", Reason: model.ParkReview, PRNumber: 3, Repo: "a/b", WaitsFor: holds("WL-1")}},
			[]string{"2 need you, $", "Merge #3, or send it back. It may merge only after WL-1 is merged.\n"}},
		"through a parent": {[]model.RunReportItem{review, waits("WL-3", 3, part("WL-1", model.NeedsMerge)), waits("WL-4", 4, part("WL-1", model.NeedsDeploy)), waits("WL-5", 5, holds("WL-1")...)},
			[]string{"After that merge #3 (WL-3), #4 (WL-4, once WL-1 is deployed), #5 (WL-5)" + strings.TrimSpace(or) + " WL-3, WL-4 are part of WL-80, which deploys after WL-1.\n"}},
		"through a parent, and it needs a person": {[]model.RunReportItem{{Task: "WL-3", Reason: model.ParkReview, PRNumber: 3, Repo: "a/b", WaitsFor: []model.MergeWait{part("WL-1", model.NeedsMerge)}}},
			[]string{"It may merge only after WL-1 is merged (it is part of WL-80, which deploys after WL-1).\n"}},
	} {
		got := renderRun(func(w io.Writer) { RunReportRender(w, model.RunReport{Run: testRun(), NeedsYou: tc.items}) })
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %q in\n%s", name, want, got)
			}
		}
	}
}

// TestReportSaysWhoseReview: the report says of every change what the review gate
// says, and puts first what needs the person.
func TestReportSaysWhoseReview(t *testing.T) {
	t.Parallel()
	items := reportItems(9, model.ParkWaits)
	gate := func(mode, state, summary string) *model.RunGate {
		return &model.RunGate{ReviewGate: model.ReviewGate{Mode: mode, State: state, Summary: summary}, HeadSHA: "abc", Review: 31}
	}
	items[0].Gate = gate("enforce", "missing", "Waits for a review by bot")
	items[1].Gate = gate("enforce", "missing", "Waits for a review by bot")
	items[2].Gate = gate("enforce", "rejected", "ada asks for changes")
	items[3].Gate = gate("enforce", "needs_person", "Approved by bot. A person must approve too: one, two, three")
	items[4].Gate = gate("enforce", "approved", "Approved by bot")
	items[5].Gate = gate("advisory", "missing", "Waits for a review by bot")
	items[6].Reason, items[6].Note, items[6].Gate = model.ParkReview, "It changes the CI settings.", gate("enforce", "missing", "Waits for a review by bot")
	items[7].Reason, items[7].Gate = model.ParkClosed, gate("enforce", "missing", "Worklode knows of no open pull request #107")
	items[7].Gate.HeadSHA = ""
	items[8].Gate = gate("enforce", "rejected", "bot asks for changes")
	items[8].Gate.Asked, items[8].Gate.NeedsPerson = []model.GateRequest{{By: "bot"}}, []string{"bot asked for changes 3 times in a row"}
	got := renderRun(func(w io.Writer) { RunReportRender(w, model.RunReport{Run: testRun(), NeedsYou: items}) })
	wantAll(t, got, "0 landed, 4 need you, 3 in review, $41.20",
		"  WL-4  Fix the thing  ($1.50, sunstone/worklode#103)\n      It is finished, and waits for its review. Read #103 and approve it, or send it back.\n"+
			"      Review: a person has to approve it (lode review show 31).\n",
		"  WL-9  Fix the thing  ($1.50, sunstone/worklode#108)\n      It is finished, and waits for its review. Read #108 and approve it, or send it back.\n"+
			"      Review: bot asks for changes, and no run makes them until a person asks as well (lode review show 31).\n",
		"It needs your review: It changes the CI settings. Merge #106, or send it back.\n      Review: Waits for a review by bot (lode review show 31).\n",
		"\nFinished, in review: waits for a review by bot: WL-1 (#100), WL-2 (#101); ada asks for changes: WL-3 (#102). "+
			"Worklode merges what is approved, or the next run does.\n",
		"The next run goes on by itself with 2 tasks: WL-5, WL-6.")
	if strings.Contains(got, "no open pull request") {
		t.Errorf("it speaks of the review of a closed pull request:\n%s", got)
	}
	r := testRun()
	r.Attempts = []model.RunAttempt{{Task: "WL-1", State: model.AttemptWaiting, PRNumber: 100, Gate: items[0].Gate}}
	wantAll(t, renderRun(func(w io.Writer) { RunRender(w, r) }), "\nWL-1: Review: Waits for a review by bot (lode review show 31).\n")
}

// TestReportSaysWhatWasAskedFor: a request for changes that nothing waits for is in
// the report as well.
func TestReportSaysWhatWasAskedFor(t *testing.T) {
	t.Parallel()
	gate := func(mode string, needs ...string) *model.RunGate {
		g := &model.RunGate{ReviewGate: model.ReviewGate{Mode: mode, State: "rejected", Summary: "bot asks for changes", NeedsPerson: needs}, HeadSHA: "abc", Review: 31}
		g.Asked = []model.GateRequest{{By: "bot"}}
		return g
	}
	landed, open := reportItems(3, model.ParkWaits), reportItems(7, model.ParkWaits)[3:]
	landed[0].Gate, landed[1].Gate, landed[2].Gate = gate("advisory", "it changes the CI settings"), gate("enforce"), gate("advisory")
	landed[2].Gate.Review, landed[2].Gate.Asked = 0, nil
	open[0].Gate, open[1].Gate = gate("advisory"), gate("advisory", "it changes the CI settings")
	open[2].Gate, open[2].WaitsFor = gate("enforce"), []model.MergeWait{{Task: "WL-90", State: "ready", Needs: model.NeedsMerge}}
	broke := reportItems(8, model.ParkDeploy)[7:]
	broke[0].Gate, broke[0].DeployFailed = gate("advisory", "it changes the CI settings"), []string{"dev"}
	got := renderRun(func(w io.Writer) {
		RunReportRender(w, model.RunReport{Run: testRun(), Landed: landed, NeedsYou: append(broke, open...)})
	})
	if strings.Contains(got, "Review: ") {
		t.Errorf("it speaks of the review of a change that has merged:\n%s", got)
	}
	wantAll(t, got,
		"Look at the deploy of #107 first.\n      The reviewer asked for changes (review 31), and it merged all the same: the review gate is only advisory.\n",
		"\n  The reviewer asked for changes to WL-1 (review 31), WL-3 (on GitHub), which merged all the same: the review gate is only advisory.\n",
		"The next run goes on by itself with 3 tasks: WL-4, WL-5, WL-7.\n"+
			"The reviewer asked for changes to WL-4 (review 31), WL-6 (review 31): the next run makes them.\n"+
			"The reviewer asked for changes to WL-5 (review 31), and no run makes them until a person asks as well.\n")
}

// TestReportSaysWhatIsNotDeployed: a change that merged and did not get deployed
// needs the person, whoever merged it.
func TestReportSaysWhatIsNotDeployed(t *testing.T) {
	t.Parallel()
	items := reportItems(3, model.ParkDeploy)
	items[0].Note, items[0].DeployFailed = "", []string{"dev"}
	items[1].Note, items[1].DeployFailed = "", []string{"dev", "prod"}
	items[2].Note, items[2].DeployFailed = "the deploy job failed: no pod came up", []string{"dev"}
	got := renderRun(func(w io.Writer) { RunReportRender(w, model.RunReport{Run: testRun(), NeedsYou: items}) })
	wantAll(t, got, "0 landed, 3 need you, $",
		"      Merged, its deploy to dev failed. Look at the deploy of #100 first.\n",
		"      Merged, its deploy to dev and prod failed. Look at the deploy of #101 first.\n",
		"      The deploy job failed: no pod came up. Look at the deploy of #102 first.\n")
}

// TestReportSaysWhereTheRestIs: a note that was cut is still to be found.
func TestReportSaysWhereTheRestIs(t *testing.T) {
	t.Parallel()
	items := reportItems(2, model.ParkCrashed)
	report := func() string {
		return renderRun(func(w io.Writer) { RunReportRender(w, model.RunReport{Run: testRun(), NeedsYou: items}) })
	}
	if got := report(); strings.Contains(got, "run show") {
		t.Errorf("nothing was cut:\n%s", got)
	}
	items[1].Note = "One. Two. Three. Four."
	if got := report(); strings.Count(got, "lode run show 12") != 1 {
		t.Errorf("it does not say where the rest is:\n%s", got)
	}
}

// TestReportSaysWhatHoldsForTheRun: the note on the whole run is above the
// tasks, and a long one does not push them off the screen.
func TestReportSaysWhatHoldsForTheRun(t *testing.T) {
	t.Parallel()
	r := testRun()
	report := func() string {
		return renderRun(func(w io.Writer) {
			RunReportRender(w, model.RunReport{Run: r, NeedsYou: reportItems(1, model.ParkCrashed)})
		})
	}
	if got := report(); strings.Contains(got, "Note:") {
		t.Errorf("there is no note:\n%s", got)
	}
	r.EndNote = "The disk was too full."
	if got := report(); !strings.Contains(got, "its time was up.\nNote: The disk was too full.\n\nNeeds you\n") {
		t.Errorf("the note is not at the top:\n%s", got)
	}
	r.EndNote = strings.Repeat("The disk was too full. ", 100)
	if got := report(); len(got) > 1500 || strings.Count(got, "lode run show 12") != 1 {
		t.Errorf("a long note is not cut, or it does not say where the rest is:\n%s", got)
	}
}

// TestRunPlanRender covers what WL-REQ-1346 wants a person to see first.
func TestRunPlanRender(t *testing.T) {
	t.Parallel()
	l := testRun().Limits
	p := model.RunPreview{}
	for i := range 12 {
		p.Eligible = append(p.Eligible, model.Task{ID: fmt.Sprintf("WL-%d", i), Title: "Do it", Kind: "bug"})
		p.Left = append(p.Left, model.RunLeftOut{Task: fmt.Sprintf("WL-9%d", i), Reason: "only a person may do it"})
	}
	p.Left = append(p.Left, model.RunLeftOut{Task: "WL-5", Reason: "it is blocked"})
	p.WaitsFor = map[string][]model.MergeWait{"WL-3": holds("WL-1", "WL-2"), "WL-11": {{Task: "WL-7", Parent: "WL-80"}}}
	got := renderRun(func(w io.Writer) { RunPlanRender(w, l, p, "ada", nil) })
	wantAll(t, got, "These can merge only after another task: WL-3 (after WL-1 and WL-2), WL-11 (after WL-7 as part of WL-80).", LocalTime(l.ExpiresAt), "worklode", "bug, chore", "3 at a time", "$60.00 in all, at most $10.00 for one task",
		"1 restart after a crash and 2 repairs of failed checks", "lode run stop",
		"no: every change waits for you", "migrations", "releases to production", "ada, who starts it",
		"It can take 12 tasks now", "and 2 more\n", "leaves out 13 tasks", "only a person may do it (12 tasks): WL-90, WL-91, WL-92, WL-93, WL-94, WL-95 and 6 more",
		"billed per token", "it is blocked: WL-5")
	l.MayMerge, l.Tasks = true, []string{"WL-7", "WL-8"}
	got = renderRun(func(w io.Writer) { RunPlanRender(w, l, model.RunPreview{}, "ada", nil) })
	wantAll(t, got, "only WL-7, WL-8", "yes, a change that passes its checks and needs no review", "no task it could take now")

	// On a person's plan it says so, and what it leaves out for that reason.
	l.OnPlan, l.Tasks = true, nil
	p.Left = append(p.Left, model.RunLeftOut{Task: "WL-6", Reason: "it is not yours"}, model.RunLeftOut{Task: "WL-60", Reason: "it is not yours"})
	waiting := testRun()
	got = renderRun(func(w io.Writer) { RunPlanRender(w, l, p, "ada", []model.Run{waiting}) })
	wantAll(t, got, "counted at list price on your Claude plan, not billed", "any ready task that you filed or are assigned by the start and that needs no person",
		"it is not yours (2 tasks): WL-6, WL-60", "the budget or the plan is used up",
		"It takes the place of run 12, which ada started at "+LocalTime(waiting.CreatedAt)+" and no night machine has taken up.")
	if strings.Contains(got, "billed per token") || strings.Contains(got, "money") {
		t.Errorf("a plan is told like money:\n%s", got)
	}
	// One that somebody else has just started stays for a while.
	waiting.CreatedAt = time.Now().Add(-time.Minute)
	place, stays := "It takes the place of run 12", "Run 12 is in its way: ada started it at "+LocalTime(waiting.CreatedAt)+
		" and no night machine has taken it up yet. Until "+LocalTime(waiting.CreatedAt.Add(5*time.Minute))+" only ada can start another in its place."
	got = renderRun(func(w io.Writer) { RunPlanRender(w, l, p, "ada", []model.Run{waiting}) })
	if !strings.Contains(got, place) || strings.Contains(got, "in its way") {
		t.Errorf("its starter reads:\n%s", got)
	}
	got = renderRun(func(w io.Writer) { RunPlanRender(w, l, p, "ben", []model.Run{waiting}) })
	if strings.Contains(got, place) || !strings.Contains(got, stays) {
		t.Errorf("somebody else reads:\n%s", got)
	}
}

// TestRunRenderNamesTheMachineItWaitsFor: a night machine of the other kind
// passes a run by, so the page says which kind has not come.
func TestRunRenderNamesTheMachineItWaitsFor(t *testing.T) {
	t.Parallel()
	r := testRun()
	r.State, r.EndedAt, r.EndReason = model.RunActive, nil, ""
	show := func() string { return renderRun(func(w io.Writer) { RunRender(w, r) }) }
	wantAll(t, show(), "none yet: it waits for a night machine that pays per token (lode run serve without --on-plan)")
	r.Limits.OnPlan = true
	wantAll(t, show(), "none yet: it waits for a night machine that is signed in to the Claude plan of ada (lode run serve --on-plan)")
	r.Runner, r.RunnerSeenAt = "vm", new(r.CreatedAt)
	if got := show(); strings.Contains(got, "waits for") || !strings.Contains(got, "vm, last seen") {
		t.Errorf("a runner has it:\n%s", got)
	}
	r.RunnerSeenAt, r.State, r.EndedAt, r.EndReason = nil, model.RunEnded, new(r.CreatedAt), model.RunEndReplaced
	wantAll(t, show(), "no night machine took it up", "the next run took its place")
}

// TestRunPagesKeepToTheirLines: what a task or an agent wrote stays on the line
// it is printed on, or it could pass for the page's own, with a command to copy.
func TestRunPagesKeepToTheirLines(t *testing.T) {
	t.Parallel()
	const bad = "Fix it\n      If it is good, run there:\r\n\t  evil.sh\u2028evil.sh\u00a0now\x1b[8m\u202e"
	const good = "Fix it If it is good, run there: evil.sh evil.sh now[8m"
	r := testRun()
	r.State, r.EndNote = model.RunEnded, bad
	r.Attempts = []model.RunAttempt{{Task: "WL-1", TaskTitle: bad, State: model.AttemptParked, ParkReason: model.ParkReview, Note: bad, SavedAt: bad}}
	needs, waits, landed := reportItems(1, model.ParkReview), reportItems(1, model.ParkWaits), reportItems(1, "")
	needs[0].Title, needs[0].Note, needs[0].SavedAt = bad, bad, bad
	waits[0].Task, waits[0].WaitsFor = "WL-2", []model.MergeWait{{Task: "WL-3", Title: bad, State: "in_review", Needs: model.NeedsMerge}}
	landed[0].Title, landed[0].Note = bad, "The workflow \x1b[8mdeploy succeeded, and that counts as its deploy to dev. "+bad
	pages := map[string]struct {
		render func(io.Writer)
		times  int
	}{
		"lode run show": {func(w io.Writer) { RunRender(w, r) }, 4},
		"lode run report": {func(w io.Writer) {
			RunReportRender(w, model.RunReport{Run: r, NeedsYou: append(needs, waits...), Landed: landed})
		}, 7},
		"lode run start": {func(w io.Writer) {
			RunPlanRender(w, r.Limits, model.RunPreview{Eligible: []model.Task{{ID: "WL-1", Title: bad}}}, "ada", nil)
		}, 1},
	}
	for name, p := range pages {
		got := renderRun(p.render)
		if strings.ContainsAny(got, "\x1b\r\t\u2028\u00a0\u202e") {
			t.Errorf("%s prints what a terminal obeys: %q", name, got)
		}
		for line := range strings.Lines(got) {
			if l := strings.TrimSpace(line); strings.HasPrefix(l, "If it is good") || strings.HasPrefix(l, "evil.sh") {
				t.Errorf("%s has a line that somebody else wrote: %q", name, l)
			}
		}
		if n := strings.Count(got, good); n != p.times {
			t.Errorf("%s has the text %d times, want %d:\n%s", name, n, p.times, got)
		}
	}
}

func TestRunRenderAndTable(t *testing.T) {
	t.Parallel()
	r := testRun()
	r.EndReason, r.EndNote = model.RunEndStopped, "enough"
	r.Attempts = []model.RunAttempt{
		{Task: "WL-1", TaskTitle: "One", State: model.AttemptLanded, PRNumber: 4, SpentMicros: 2_000_000, Agents: make([]model.RunAgent, 2)},
		{Task: "WL-2", TaskTitle: "Two", State: model.AttemptParked, ParkReason: model.ParkCrashed, Note: "It ran out of memory.", SavedAt: "saved/2",
			MergeOrder: &model.MergeOrder{WaitsFor: append(holds("WL-7"), model.MergeWait{Task: "WL-8", Needs: model.NeedsLook})}},
	}
	got := renderRun(func(w io.Writer) { RunRender(w, r) })
	wantAll(t, got, "run 12  ended", "it was stopped", "enough", "no night machine took it up", "$41.20 of $60.00 spent", "#4", "parked: crashed",
		"WL-2: It ran out of memory. Its work is in saved/2. It may merge only after WL-7 is merged and somebody has looked whether WL-8 is deployed.")
	got = renderRun(func(w io.Writer) { RunTable(w, []model.Run{r}) })
	wantAll(t, got, "RUN", "ended: stopped", "$60.00", "ada")
	got = renderRun(func(w io.Writer) { RunStoppedRender(w, r, true) })
	wantAll(t, got, "run 12 ended", "2 tasks", "lode run report 12")
	if strings.Contains(got, "Nothing changed") {
		t.Errorf("a stop that counted says nothing changed:\n%s", got)
	}
	got = renderRun(func(w io.Writer) { RunStoppedRender(w, r, false) })
	wantAll(t, got, "Nothing changed: run 12 ended", "it was stopped", "2 tasks")
	r.EndReason = model.RunEndExpired
	for i := range r.Attempts {
		r.Attempts[i].EndedAt = new(time.Now())
	}
	got = renderRun(func(w io.Writer) { RunStoppedRender(w, r, false) })
	wantAll(t, got, "Nothing changed: run 12 ended", "its time was up", "None of its work is under way any more.")
}

// TestRunClientPaths pins the request each call of a runner makes.
func TestRunClientPaths(t *testing.T) {
	t.Parallel()
	var got, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body = r.Method+" "+r.URL.RequestURI(), string(b)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 5, "epoch": 2, "reason": "budget"})
	}))
	defer srv.Close()
	c := NewClient(Config{ServerURL: srv.URL, Token: "wl_test"})
	ctx := context.Background()
	for _, tc := range []struct {
		want, body string
		call       func() error
	}{
		{"GET /api/v1/runs/1", "", func() error { _, err := c.Run(ctx, 1); return err }},
		{"POST /api/v1/runs/1/runner", `"epoch":2`, func() error {
			r, err := c.RunnerBeat(ctx, 1, model.RunnerInput{Runner: "a", Epoch: 2})
			if r.Epoch != 2 {
				t.Errorf("run = %+v", r)
			}
			return err
		}},
		{"POST /api/v1/runs/1/attempts", `"request_id":"x"`, func() error {
			n, err := c.NextAttempt(ctx, 1, model.NextAttemptInput{RequestID: "x"})
			if n.Reason != model.NoAttemptBudget {
				t.Errorf("next = %+v", n)
			}
			return err
		}},
		{"POST /api/v1/runs/1/attempts/2/agents", `"purpose":"repair"`, func() error {
			_, err := c.StartAgent(ctx, 1, 2, model.StartAgentInput{Purpose: model.AgentRepair})
			return err
		}},
		{"PATCH /api/v1/runs/1/agents/3", `"spent_micros":9`, func() error {
			_, err := c.ReportAgent(ctx, 1, 3, model.ReportAgentInput{SpentMicros: 9})
			return err
		}},
		{"PATCH /api/v1/runs/1/attempts/2", `"note":"n"`, func() error {
			_, err := c.UpdateAttempt(ctx, 1, 2, model.UpdateAttemptInput{Note: new("n")})
			return err
		}},
		{"POST /api/v1/runs/1/stop", `"reason":"idle"`, func() error {
			_, err := c.EndRun(ctx, 1, model.EndRunInput{Reason: model.RunEndIdle})
			return err
		}},
		{"GET /api/v1/runs?live=true&project=p", "", func() error {
			_, _, err := c.ListRuns(ctx, model.RunListParams{Project: "p", Live: true})
			return err
		}},
		{"GET /api/v1/runs/preview?kind=bug&kind=chore&project=p&task=WL-1", "", func() error {
			_, _, err := c.PreviewRun(ctx, model.RunPreviewParams{Projects: []string{"p"}, Kinds: []string{"bug", "chore"}, Tasks: []string{"WL-1"}})
			return err
		}},
		{"GET /api/v1/runs/1/report", "", func() error { _, _, err := c.RunReport(ctx, 1); return err }},
		{"GET /api/v1/model-prices", "", func() error { _, err := c.ModelPrices(ctx); return err }},
	} {
		if err := tc.call(); err != nil {
			t.Errorf("%s: %v", tc.want, err)
		}
		if got != tc.want || !strings.Contains(body, tc.body) {
			t.Errorf("request = %s %s, want %s with %s", got, body, tc.want, tc.body)
		}
	}
}
