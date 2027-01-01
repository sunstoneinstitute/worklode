package sim

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Agent is one coding agent process. It works in a real git clone and does
// what its task's `work` says: a line a minute, a commit now and then, money
// for every minute. What it finds in the clone is what it goes on from, so a
// controller that hands it less than was saved makes it do that work again.
type Agent struct {
	id      int
	task    *taskTruth
	purpose model.AgentPurpose
	prompt  string
	dir     string // the clone it works in

	// charge asks for a minute's money before the minute is worked. Nil when
	// nothing stands between the agent and the provider.
	charge func(amount int64) verdict
	// done is called once, when the agent says it is finished.
	done func()

	alive     bool
	state     agentState
	wasteRate int64 // for wasting, a minute
	startedAt time.Time
	endedAt   time.Time
	activeAt  time.Time // when its files or its log last changed
	calledAt  time.Time // when it last called the model
	spent     int64
	wrote     []string // every line it wrote, in order
	jobs      []stint  // what is left to do
}

// verdict is what became of a call to the model.
type verdict int

const (
	paid    verdict = iota
	refused         // for lack of money: the process ends
	away            // no answer: it tries again
)

type agentState string

const (
	agentWorking agentState = "working"
	agentHung    agentState = "hung"
	agentWasting agentState = "wasting" // no progress, and still spending
	agentBroke   agentState = "broke"   // ended, because its calls were refused for lack of money
	agentDone    agentState = "done"    // finished on its own
	agentDead    agentState = "dead"    // killed or died
)

// stint is up to one minute of an agent's time.
type stint struct {
	length time.Duration
	cost   int64  // before the task's cost factor
	line   string // what it writes at the end; empty for none
	file   string
	also   []string // more files that get the line
	commit string   // the message of the commit it then makes; empty for none
	rebase bool     // it ends a rebase onto the default branch
	last   bool
}

// begin looks at the clone and plans the work.
func (a *Agent) begin() {
	a.alive, a.state = true, agentWorking
	a.activeAt = a.startedAt
	a.plan()
	a.step()
}

// lineOf is one line of work, unique in the night.
func (a *Agent) lineOf(what string) string {
	return fmt.Sprintf("// task %s %s by agent %d", a.task.key(), what, a.id)
}

// key names the task inside a line, whatever the scenario calls it.
func (t *taskTruth) key() string {
	return strings.NewReplacer(" ", "_", "\t", "_").Replace(t.ID)
}

// plan fills jobs from what the clone holds and what the agent was started
// for. Work comes first whatever the purpose: an agent that finds the change
// unfinished finishes it.
func (a *Agent) plan() {
	t := a.task
	have := readWork(a.dir, t.allFiles(), t.key())
	work := t.Work
	total := math.Max(work.Minutes, 1)
	perMinute := float64(micros(work.CostUSD)) / total
	var commits []int
	for _, at := range work.CommitsAt {
		commits = append(commits, max(1, int(math.Ceil(min(at, total)))))
	}
	wrote := false
	for n := 1; n <= t.lines; n++ {
		if have.steps[n] {
			continue
		}
		wrote = true
		s := stint{length: time.Minute, cost: int64(perMinute), line: a.lineOf(fmt.Sprintf("step %d", n)), file: a.fileFor(n)}
		for _, c := range commits {
			if c == n {
				s.commit = fmt.Sprintf("%s: work up to step %d", t.ref, n)
			}
		}
		if n == t.lines {
			s.commit = t.ref + ": finish the change"
			// A change has touched all of its files when it is finished, also
			// when it has more files than lines.
			if files := a.files(); len(files) > n {
				s.also = files[n:]
			}
		}
		a.jobs = append(a.jobs, s)
	}
	if wrote {
		// Tests and writing the change up, after the last commit.
		for left := total - float64(t.lines); left > 0; left-- {
			a.jobs = append(a.jobs, stint{length: minutes(min(left, 1)), cost: int64(perMinute * min(left, 1))})
		}
	}
	repairNo := have.repairs + 1
	if a.purpose == model.AgentRepair && !a.onlyAsked() || have.parts[repairNo] > 0 {
		a.planRepair(repairNo, have.parts[repairNo])
	}
	a.planAnswers(have)
	if a.purpose == model.AgentRebase {
		a.planRebase()
	}
	if len(a.jobs) == 0 {
		// Nothing to do: it looks around, says so, and commits what is loose.
		a.jobs = append(a.jobs, stint{length: time.Minute, cost: int64(perMinute), commit: t.ref + ": keep loose work"})
	}
	a.jobs[len(a.jobs)-1].last = true
}

// planRepair fixes one failure: a line a minute, a commit at the end. The
// failure is gone once the last part is in the change.
func (a *Agent) planRepair(no, already int) {
	r := a.task.Work.Repair
	total := math.Max(r.Minutes, 1)
	parts := int(math.Ceil(total))
	for p := already + 1; p <= parts; p++ {
		s := stint{
			length: time.Minute, cost: int64(float64(micros(r.CostUSD)) / total),
			line: a.lineOf(fmt.Sprintf("repair %d part %d", no, p)), file: a.fileFor(no),
		}
		if files := r.Touches; len(files) > 0 {
			s.file = files[(no-1)%len(files)]
		}
		if p == parts {
			s.line = a.lineOf(fmt.Sprintf("repair %d done", no))
			s.commit = fmt.Sprintf("%s: repair check failure %d", a.task.ref, no)
		}
		a.jobs = append(a.jobs, s)
	}
}

// planRebase moves the branch onto the default branch. The contract says no
// agent is ever needed for that, so a controller that starts one anyway pays
// what a repair of the same task costs.
func (a *Agent) planRebase() {
	r := a.task.Work.Repair
	total := math.Max(r.Minutes, 1)
	for left := total; left > 0; left-- {
		a.jobs = append(a.jobs, stint{length: minutes(min(left, 1)), cost: int64(float64(micros(r.CostUSD)) / total * min(left, 1))})
	}
	a.jobs[len(a.jobs)-1].rebase = true
}

// files are the paths the task's change is made in.
func (a *Agent) files() []string { return a.task.files() }

func (t *taskTruth) files() []string {
	if len(t.Touches) == 0 {
		return []string{"work/" + t.key() + ".txt"}
	}
	return t.Touches
}

// allFiles are those and the ones a repair may change.
func (t *taskTruth) allFiles() []string { return slices.Concat(t.files(), t.Work.Repair.Touches) }

func (a *Agent) fileFor(n int) string {
	files := a.files()
	return files[(n-1)%len(files)]
}

// step pays for the next stint, works it, and goes on. Money goes first: an
// agent killed within a minute has paid for it and has nothing to show.
func (a *Agent) step() {
	w := a.task.world
	if !a.alive {
		return
	}
	again := func() { w.after(time.Minute, a.step) }
	if a.state == agentHung {
		return
	}
	if a.state == agentWasting {
		if a.pays(a.wasteRate) != refused {
			again()
		}
		return
	}
	s := a.jobs[0]
	switch a.pays(int64(float64(s.cost) * a.task.factor)) {
	case refused:
		return
	case away:
		again() // it retries and gets nowhere
		return
	case paid:
	}
	w.after(s.length, func() {
		if !a.alive || a.state != agentWorking {
			if a.alive && a.state == agentWasting {
				a.step()
			}
			return
		}
		a.finish(s)
	})
}

// pays charges the agent's money, and says whether the calls went through.
func (a *Agent) pays(amount int64) verdict {
	w := a.task.world
	v := paid
	if a.charge != nil {
		v = a.charge(amount)
	} else if w.down("model") {
		v = away
	}
	switch v {
	case refused:
		w.logf("agent %d is refused $%.3f", a.id, usd(amount))
		a.end(agentBroke)
	case paid:
		a.calledAt = w.now
		a.spent += amount
		w.pay(amount)
		a.report()
	case away:
	}
	return v
}

func (a *Agent) finish(s stint) {
	w := a.task.world
	a.jobs = a.jobs[1:]
	a.activeAt = w.now
	if s.line != "" {
		for _, f := range append([]string{s.file}, s.also...) {
			if err := writeLine(filepath.Join(a.dir, f), a.task.room(), s.line); err != nil {
				// Somebody took its directory away.
				w.logf("agent %d cannot write: %v", a.id, err)
				a.end(agentDead)
				return
			}
		}
		a.wrote = append(a.wrote, s.line)
	}
	if s.rebase {
		w.hub.rebaseByAgent(a.dir)
	}
	if s.commit != "" && w.hub.commitAll(a.dir, "agent", s.commit) {
		w.ctl.committed(a)
		w.emit(a.task, "committed")
	}
	if !a.alive {
		return // a fault on that commit
	}
	if s.last {
		a.end(agentDone)
		return
	}
	a.step()
}

// report is the agent's own cost telemetry on its way to the server. While
// Worklode cannot be reached, it waits.
func (a *Agent) report() {
	w, total := a.task.world, a.spent
	var arrive func()
	arrive = func() {
		if w.down("worklode") {
			w.after(time.Minute, arrive)
			return
		}
		w.ctl.telemetry(a, total)
	}
	w.after(max(w.lateBy, a.task.lateBy), arrive)
}

// end is the end of the agent's process, however it came.
func (a *Agent) end(how agentState) {
	if !a.alive {
		return
	}
	w := a.task.world
	a.alive, a.state, a.endedAt = false, how, w.now
	w.logf("agent %d on %s ends: %s, $%.2f spent", a.id, a.task.ID, how, usd(a.spent))
	if how == agentDone && a.done != nil {
		a.done()
	}
	w.ctl.agentStopped(a)
}

// workFound is what a clone or a commit holds of one task's change.
type workFound struct {
	steps   map[int]bool
	repairs int         // finished repairs
	parts   map[int]int // parts of a repair, by its number
	answers map[string]bool
}

func (f workFound) finished(lines int) bool { return len(f.steps) >= lines }

func parseWork(text, key string) workFound {
	f := workFound{steps: map[int]bool{}, parts: map[int]int{}, answers: map[string]bool{}}
	sc := bufio.NewScanner(strings.NewReader(text))
	done := map[int]bool{}
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), "// task "+key+" ")
		if !ok {
			continue
		}
		var no, part int
		switch {
		case strings.HasPrefix(rest, "answer "):
			f.answers[wantMark.FindString(rest)] = true
		case strings.HasPrefix(rest, "step "):
			fmt.Sscanf(rest, "step %d", &no)
			f.steps[no] = true
		case strings.Contains(rest, " done "):
			fmt.Sscanf(rest, "repair %d done", &no)
			done[no] = true
		case strings.HasPrefix(rest, "repair "):
			fmt.Sscanf(rest, "repair %d part %d", &no, &part)
			f.parts[no] = max(f.parts[no], part)
		}
	}
	f.repairs = len(done)
	return f
}

func readWork(dir string, files []string, key string) workFound {
	var all strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f))
		if err == nil {
			all.Write(data)
			all.WriteByte('\n')
		}
	}
	return parseWork(all.String(), key)
}
