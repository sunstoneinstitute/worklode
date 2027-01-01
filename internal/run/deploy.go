package run

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// deployWaits are the pauses before a failed deploy to dev is repeated. When
// the repeat after the last one fails too, the deploy counts as broken.
var deployWaits = []time.Duration{0, 10 * time.Minute, 30 * time.Minute}

// brokenEvery is how often a broken deploy is repeated.
const brokenEvery = time.Hour

// askedToRedeploy starts the name under which Outages remembers a deploy that
// was repeated.
const askedToRedeploy = "deploy of "

// deployHealth is what the deploy of one merged change means for the others.
type deployHealth int

const (
	deployFine   deployHealth = iota // confirmed, or on its way
	deployTrying                     // it failed, and is repeated soon or right now
	deployBroken                     // it failed, and quick repeats did not help or are not possible
)

// deploys is what the deploys to dev of one repository allow in this pass. It
// exists only while one of them is not fine.
//
// While a failed one is tried again, nothing merges. When it is broken, a
// change that depends on it stays held, and the others merge one at a time:
// each has to reach dev before the next one goes. When a second deploy fails
// too, nothing merges until one is confirmed.
type deploys struct {
	failed []Attempt // merged changes whose deploy is not fine
	parked []string  // tasks given up for it earlier; what they changed is not known
	trying bool
	second bool // more than one deploy failed
	// redeploy is the attempt whose deploy is repeated in this pass.
	redeploy int64
	// turn is the attempt that merges now, or merged and is on its way to dev.
	turn     int64
	turnTask string
}

func isMerged(a Attempt) bool {
	return a.State == model.AttemptMerged || a.PR != nil && a.PR.Merged && a.PR.OtherBase == ""
}

// readDeploys finds out what the deploys allow.
func (p *pass) readDeploys() {
	p.deploys = map[string]*deploys{}
	at := func(repo string) *deploys {
		if p.deploys[repo] == nil {
			p.deploys[repo] = &deploys{}
		}
		return p.deploys[repo]
	}
	due := map[string]int64{}
	for _, a := range p.open {
		health, now := p.deployOf(a)
		if health == deployFine {
			continue
		}
		d := at(a.Repo)
		d.trying = d.trying || health == deployTrying
		// The merge queue may land two changes at once, and then one deploy
		// carries both. The first of them has it repeated.
		known := slices.ContainsFunc(d.failed, func(b Attempt) bool {
			return a.DeployRun != nil && b.DeployRun != nil && a.DeployRun.RunID == b.DeployRun.RunID
		})
		if now && !known {
			due[a.Repo] = a.ID
		}
		d.second = d.second || a.DeployNewer || len(d.failed) > 0 && !known
		d.failed = append(d.failed, a)
	}
	for _, a := range p.Run.Attempts {
		if a.ParkReason == model.ParkDeploy && !p.DeployFixed[a.Repo] {
			d := at(a.Repo)
			d.parked = append(d.parked, a.Task)
			d.second = d.second || len(d.parked)+len(d.failed) > 1
		}
	}
	for repo, d := range p.deploys {
		for _, a := range p.open { // on its way to dev
			if health, _ := p.deployOf(a); a.Repo == repo && isMerged(a) && a.Deploy != DeployConfirmed && health == deployFine {
				d.turn, d.turnTask = a.ID, a.Task
			}
		}
		for _, a := range p.open { // on its way to the default branch
			going := a.PR != nil && !a.PR.Dequeued && (a.PR.Queued || a.State == model.AttemptMerging)
			if d.turn == 0 && a.Repo == repo && !isMerged(a) && going && p.held(a) == "" {
				d.turn, d.turnTask = a.ID, a.Task
			}
		}
		// What goes to dev now carries the failed change along.
		if id := due[repo]; id != 0 && d.turn == 0 && !p.Down[ServiceGitHub] && !p.Down[ServiceWorklode] && !p.Down[ServiceDev] {
			d.redeploy, d.trying = id, true
		}
	}
}

// deployOf says how the deploy of a change does, and whether it is time to
// repeat it.
func (p *pass) deployOf(a Attempt) (health deployHealth, due bool) {
	c, asked := a.DeployRun, p.Outages[askedToRedeploy+a.Task]
	switch {
	case !isMerged(a) || a.Deploy == DeployConfirmed:
		return deployFine, false
	case a.Deploy == DeployFailed:
	case a.State != model.AttemptMerged || p.Down[ServiceGitHub] || p.Down[ServiceDev]:
		return deployFine, false // nobody knows yet
	case p.since(deployNeeds, a.UpdatedAt, asked.LastRetry) >= deployLimit:
		return deployBroken, false
	case !asked.LastRetry.IsZero() || c != nil:
		return deployTrying, false // the repeat runs, or a later deploy
	default:
		return deployFine, false
	}
	// A repeat deploys the commit of its own run, so that must be the newest.
	if c == nil || c.RunID == 0 || a.DeployNewer || p.late || !p.Run.Limits.MayMerge {
		return deployBroken, false
	}
	if asked.LastRetry.After(c.FinishedAt) { // the repeat does not show yet
		if p.since(deployNeeds, asked.Asked) >= repeatLimit {
			return deployBroken, false
		}
		return deployTrying, !c.RunBusy && p.since(deployNeeds, asked.LastRetry) >= lagLimit
	}
	health, wait := deployBroken, brokenEvery
	if tries := max(c.Attempt, 1); tries <= len(deployWaits) {
		health, wait = deployTrying, deployWaits[tries-1]
	}
	failedAt := c.FinishedAt
	if failedAt.IsZero() {
		failedAt = a.UpdatedAt
	}
	return health, !c.RunBusy && p.since(nil, failedAt) >= wait
}

// held says why the deploys to dev keep a change from merging, or nothing.
func (p *pass) held(a Attempt) string {
	d := p.deploys[a.Repo]
	if d == nil {
		return ""
	}
	those := d.String()
	switch {
	case d.trying:
		return those + ", and nothing merges while it is tried again"
	case d.second:
		return those + ", and nothing merges until a deploy is confirmed"
	case len(d.parked) > 0:
		return those + ", and it is not known what depends on it"
	}
	for _, f := range d.failed {
		if why := p.dependsOn(a, f); why != "" {
			return those + ", and this change " + why
		}
	}
	if d.turn != 0 && d.turn != a.ID {
		return those + ", so changes go one at a time, and it is the turn of " + d.turnTask
	}
	return ""
}

// String says which deploys failed. waitsFor reads the tasks between notOnDev and
// " failed" or unconfirmed.
func (d *deploys) String() string {
	names := slices.Clone(d.parked)
	for _, f := range d.failed {
		names = append(names, f.Task)
	}
	those := "the " + notOnDev + strings.Join(names, " and of ")
	if len(d.parked) == 0 && !slices.ContainsFunc(d.failed, func(f Attempt) bool { return f.Deploy == DeployFailed }) {
		return those + unconfirmed
	}
	return those + " failed"
}

const (
	notOnDev    = "deploy to dev of "
	unconfirmed = " is not confirmed"
)

// manyFiles is how many files a change may have before it counts as one that
// concerns everything. GitHub does not even list all files of a very big one.
const manyFiles = 300

// dependsOn says why a change may depend on another one that merged and did
// not reach dev, or nothing. What is not known counts as yes. Documents do not
// count, since they are not deployed.
//
// It does not ask which package uses which. Both changes passed their checks
// together with the default branch, so that is no sign of trouble by itself. A
// deployDependsOn edge is certain, and that there is none proves nothing. The
// merge of the other one is all that such an edge asks for in one repository
// (WL-REQ-1901). It is the failed deploy that holds the change here.
func (p *pass) dependsOn(a, merged Attempt) string {
	if goesAfter(a, merged.Task) {
		return "has to be deployed after it"
	}
	k := [2]int64{a.ID, merged.ID}
	why, ok := p.depends[k]
	if !ok {
		why = dependsOn(a, merged)
		p.depends[k] = why
	}
	return why
}

func dependsOn(a, merged Attempt) string {
	at := time.Time{}
	if merged.PR != nil {
		at = merged.PR.MergedAt
	}
	later := func(t time.Time) bool { return at.IsZero() || t.IsZero() || !t.Before(at) }
	for _, c := range []Attempt{a, merged} {
		switch n := len(c.Change.Diff.Files); {
		case n == 0:
			return "may depend on it, since the files of " + c.Task + " are not known"
		case n > manyFiles:
			return fmt.Sprintf("may depend on it, since %s changes %d files", c.Task, n)
		}
	}
	if later(a.StartedAt) || slices.ContainsFunc(a.Agents, func(g model.RunAgent) bool { return later(g.StartedAt) }) {
		return "may depend on it, since an agent worked on it after that one merged"
	}
	ours, theirs := deployedFiles(a), deployedFiles(merged)
	for _, x := range folders(theirs) {
		for _, y := range folders(ours) {
			switch {
			case x == "." || y == ".":
				return "may depend on it, since one of them changes the top folder"
			case inside(y, x):
				return "may depend on it, since both change " + x
			case inside(x, y):
				return "may depend on it, since both change " + y
			}
		}
	}
	for _, name := range slices.Concat(theirs, ours) {
		if what := concerns(name); what != "" {
			return "may depend on it, since " + name + " belongs to " + what
		}
	}
	return ""
}

var deployPolicy = sync.OnceValue(DefaultPolicy)

// concerns says what a file is when the whole program may depend on it: what
// always needs a person, and stored data.
func concerns(name string) string {
	p := deployPolicy()
	for _, r := range p.Paths {
		if matchAny(r.Globs, name) {
			return r.Reason
		}
	}
	if matchAny(p.Storage, name) {
		return "the stored data"
	}
	return ""
}

// deployedFiles are the files of a change, without documents.
func deployedFiles(a Attempt) []string {
	var out []string
	for _, f := range a.Change.Diff.Files {
		for _, name := range []string{f.Path, f.OldPath} {
			if name != "" && !document(name) {
				out = append(out, name)
			}
		}
	}
	return out
}

func folders(files []string) []string {
	var out []string
	for _, f := range files {
		if d := path.Dir(f); !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// inside is whether a folder is another one, or stands in it.
func inside(in, dir string) bool { return in == dir || strings.HasPrefix(in, dir+"/") }

// merged follows a change on the default branch to dev, also after the run is
// over: the report must say what is true. A failed deploy keeps the attempt
// open, because a repeat or a later deploy may still carry it.
func (p *pass) merged(a Attempt) []Action {
	if a.State != model.AttemptMerged {
		return withState(a, model.AttemptMerged)
	}
	if a.Deploy == DeployConfirmed {
		g := withState(a, model.AttemptLanded)
		if a.DeployRun != nil {
			g[0].Note = "its own deploy to dev failed, and a later one carried it"
		} else if _, asked := p.Outages[askedToRedeploy+a.Task]; asked {
			g[0].Note = "its deploy to dev failed at first, and passed when it was repeated"
		}
		if a.DeployWorkflow != "" {
			g[0].Note = sentences(g[0].Note, "the workflow "+a.DeployWorkflow+" succeeded, and that counts as its deploy to dev")
		}
		return g
	}
	if a.Deploy != DeployFailed && p.Down[ServiceGitHub] && p.over && p.Now.Sub(a.UpdatedAt) >= deployLimit {
		return park(a, model.ParkDeploy, "it merged, and GitHub cannot be asked about the deploy to dev")
	}
	health, _ := p.deployOf(a)
	if health == deployFine {
		return nil
	}
	d := p.deploys[a.Repo]
	if d.redeploy == a.ID {
		c := *a.DeployRun
		act := one(a, ActRedeploy, fmt.Sprintf("the deploy to dev failed at try %d: %s", max(c.Attempt, 1), p.read(c).what))
		act.Check, act.Outage = &c, askedToRedeploy+a.Task
		return []Action{act}
	}
	// What is on its way may still carry it.
	if health == deployBroken && !d.trying && d.turn == 0 && (p.late || p.over || !p.Run.Limits.MayMerge) {
		return p.giveUpDeploy(a)
	}
	return nil
}

// onlyHeld is whether nothing is under way but merged changes whose deploy is
// broken, and changes that wait for a task this run does not help along. They
// do not keep a run alive that has nothing else to do.
func (p *pass) onlyHeld() bool {
	if p.late || !p.Run.Limits.MayMerge {
		return false // merged gives them up, and green parks them
	}
	return !slices.ContainsFunc(p.open, func(a Attempt) bool {
		if p.inOrder[a.ID] {
			return !p.waitsInVain(a)
		}
		if p.inReview[a.ID] != "" {
			return !p.reviewedInVain(a)
		}
		health, _ := p.deployOf(a)
		return a.State != model.AttemptMerged || health != deployBroken || p.deploys[a.Repo].trying
	})
}

// giveUpDeploy leaves a deploy that did not work to a person, with what it
// holds.
func (p *pass) giveUpDeploy(a Attempt) []Action {
	what := "the deploy to dev"
	if a.DeployWorkflow != "" {
		what = "the workflow " + a.DeployWorkflow + " that deploys to dev"
	}
	note := "it merged, and " + what + " failed"
	switch c := a.DeployRun; {
	case a.Deploy == DeployHidden:
		note = because("it merged, and GitHub does not show whether it reached dev", a.DeployHiddenWhy)
	case a.Deploy != DeployFailed:
		note = fmt.Sprintf("it merged, and %s is not confirmed after %d minutes", what, int(deployLimit.Minutes()))
	case c != nil && c.Attempt > 1:
		note = because(fmt.Sprintf("%s %d times", note, c.Attempt), p.read(*c).what)
	case c != nil:
		note = because(note, p.read(*c).what)
	}
	var held []string
	for _, b := range p.open {
		if b.Repo == a.Repo && !isMerged(b) && b.Change.SHA != "" && p.held(b) != "" {
			held = append(held, b.Task)
		}
	}
	for _, b := range p.Run.Attempts {
		if b.Repo == a.Repo && b.ParkReason == model.ParkStopped && waitsFor(b.Note, a.Task) && !slices.Contains(held, b.Task) {
			held = append(held, b.Task)
		}
	}
	holds := ""
	if len(held) > 0 {
		holds = "it holds " + strings.Join(held, ", ")
	}
	return park(a, model.ParkDeploy, sentences(note, "a person has to repair the deploy or take the change back", holds))
}

// waitsFor is whether a note that held wrote names the deploy of a task.
func waitsFor(note, task string) bool {
	_, names, ok := strings.Cut(note, notOnDev)
	names, _, _ = strings.Cut(names, " failed")
	names, _, _ = strings.Cut(names, unconfirmed)
	return ok && slices.Contains(strings.Split(names, " and of "), task)
}
