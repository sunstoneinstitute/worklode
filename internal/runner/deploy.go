package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
)

// Deploy is what GitHub knows about the deploy to dev of a merged commit.
type Deploy struct {
	// State is how the newest deploy that contains the commit does. One that
	// worked is enough all the same: what failed after it was somebody else's.
	State run.DeployState
	// Run is the first failed job in the newest try of the workflow run that
	// was started for the commit. It is nil when none failed, or none is known.
	Run *run.Check
	// Newer is whether a deploy of a later commit has started since. A repeat
	// of Run would put the older commit back.
	Newer bool
	// Workflow is the workflow whose runs say all this, or empty when GitHub's
	// deployments do.
	Workflow string
}

// deploy is what GitHub last said about an attempt's deploy.
type deploy struct {
	Deploy
	at  time.Time
	why string // what GitHub says when it does not show it
	// What the merge changed, and when it was. It is asked for once a deploy
	// fails, since other changes may then have to wait for this one.
	landed   bool
	mergedAt time.Time
	files    []run.DiffFile
}

func (r *Runner) deployFacts(ctx context.Context, s *seen) {
	s.Deploy = run.DeployPending
	sha := cmp.Or(s.MergeSHA, s.PR.MergeSHA)
	if sha == "" {
		return
	}
	now := r.cfg.Now()
	var d *deploy
	r.set(func() { d = r.deploys[s.ID] })
	if (d == nil || now.Sub(d.at) >= r.cfg.PollEvery) && !r.skipGitHub() {
		got, err := r.askDeploy(ctx, sha)
		switch {
		case err == nil:
			next := &deploy{}
			if d != nil {
				*next = *d
			}
			next.Deploy, next.at, next.why = got, now, ""
			d = next
			r.set(func() { r.deploys[s.ID] = d })
		case refused(err) && (d == nil || d.State != run.DeployFailed):
			d = &deploy{Deploy: Deploy{State: run.DeployHidden}, at: now, why: err.Error()}
			r.set(func() { r.deploys[s.ID] = d })
		}
	}
	if d == nil {
		return
	}
	if d.State != run.DeployNone {
		s.Deploy, s.DeployHiddenWhy = d.State, d.why
	}
	s.DeployRun, s.DeployNewer, s.DeployWorkflow = d.Run, d.Newer, d.Workflow
	if s.Deploy == run.DeployConfirmed || s.Deploy != run.DeployFailed && d.Run == nil {
		return
	}
	if !d.landed && !r.skipGitHub() {
		sctx, cancel := r.step(ctx)
		at, files, err := r.cfg.GitHub.Landed(sctx, s.PR.Number)
		cancel()
		r.askedGitHub(ctx, fmt.Sprintf("read what #%d changed", s.PR.Number), err)
		if err == nil {
			next := *d
			next.landed, next.mergedAt, next.files = true, at, files
			d = &next
			r.set(func() { r.deploys[s.ID] = d })
		}
	}
	if d.landed { // else the rules take it that every change depends on this one
		s.PR.MergedAt, s.Change.Diff.Files = d.mergedAt, d.files
	}
}

func (r *Runner) askDeploy(ctx context.Context, sha string) (Deploy, error) {
	sctx, cancel := r.step(ctx)
	defer cancel()
	d, err := r.cfg.GitHub.Deploy(sctx, sha)
	r.askedGitHub(ctx, "read the deploy of "+short(sha), err)
	return d, err
}

// redeploy repeats a failed deploy. It deploys the commit of its own run, and
// people merge too, so it looks once more whether that is still the newest.
func (r *Runner) redeploy(ctx context.Context, s *seen, act run.Action) error {
	c := act.Check
	if c == nil || c.RunID == 0 {
		return errors.New("the rules named no deploy to repeat")
	}
	if ok, err := r.mayStart(ctx, s.ID); err != nil {
		return err
	} else if !ok || r.timeUp() {
		return ErrRunBusy // nothing is repeated, and the next pass sees why
	}
	d, err := r.askDeploy(ctx, s.MergeSHA)
	if err != nil {
		return fmt.Errorf("look at the deploy again: %w", err)
	}
	r.forget(s.ID)
	if d.State != run.DeployFailed || d.Newer || d.Run == nil || d.Run.RunID != c.RunID || d.Run.Attempt != c.Attempt {
		return ErrRunBusy
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	err = r.cfg.GitHub.RerunFailed(sctx, c.RunID)
	if errors.Is(err, ErrRunBusy) {
		return err
	}
	r.githubAway(ctx, err)
	if err != nil {
		return fmt.Errorf("repeat the deploy: %w", err)
	}
	r.say(s.Task, "repeating the deploy to dev"+orNote(act.Note))
	return nil
}

// deployment is one deploy to an environment, by whatever means.
type deployment struct {
	ID  int64  `json:"id"`
	SHA string `json:"sha"`
}

type deployStatus struct {
	State  string `json:"state"`
	Log    string `json:"log_url"`
	Target string `json:"target_url"`
}

// Deploy says how the deploy to dev of a commit does. See GitHub.
//
// A deployment that worked is the only proof that something arrived. But a
// workflow makes its deployment late, after it has built what it deploys, so
// whether a deploy goes on or has failed is also read from the workflow's runs.
//
// With DeployWorkflow the runs are all there is. They say that the workflow
// went well, and whoever named it vouches that something has arrived then.
func (g *GitHubREST) Deploy(ctx context.Context, sha string) (Deploy, error) {
	workflow := g.cfg.DeployWorkflow
	if g.cfg.Environment == "" && workflow == "" {
		return Deploy{State: run.DeployConfirmed}, nil
	}
	var list []deployment
	if workflow == "" {
		if err := g.get(ctx, g.path+"/deployments?environment="+url.QueryEscape(g.cfg.Environment)+"&per_page=30", &list); err != nil {
			return Deploy{}, err
		}
	}
	var heads []string // what was deployed with the commit in it, newest first
	var worked, failed bool
	var link int64
	for i, d := range list { // newest first
		holds, err := g.contains(ctx, d.SHA, sha)
		if err != nil {
			return Deploy{}, err
		}
		if !holds && (link != 0 || i > 2) {
			continue
		}
		var statuses []deployStatus
		if err := g.get(ctx, fmt.Sprintf("%s/deployments/%d/statuses?per_page=100", g.path, d.ID), &statuses); err != nil {
			return Deploy{}, err
		}
		for _, s := range statuses {
			link = cmp.Or(link, runIn(s.Log), runIn(s.Target))
			worked = worked || holds && s.State == "success" // even when a newer one has replaced it since
		}
		if holds {
			if len(heads) == 0 && len(statuses) > 0 {
				failed = statuses[0].State == "failure" || statuses[0].State == "error"
			}
			heads = append(heads, d.SHA)
		}
	}
	runs, whole, err := g.deployRuns(ctx, link, sha)
	if err != nil {
		return Deploy{}, err
	}
	own := ""
	if len(runs) > 0 {
		own = runs[len(runs)-1].SHA
		switch c := runs[0].Conclusion; {
		case runs[0].Status != "completed":
			failed = false
		case !passed(c) && (c != "cancelled" || workflow != ""): // the newest gave way to none
			failed = true
		}
	} else if len(heads) > 0 {
		own = heads[len(heads)-1]
	}
	out := Deploy{State: run.DeployPending, Newer: !whole, Workflow: workflow}
	for _, r := range runs {
		out.Newer = out.Newer || r.SHA != own
		worked = worked || workflow != "" && r.Conclusion == "success"
	}
	for _, head := range heads {
		out.Newer = out.Newer || head != own
	}
	switch {
	case worked:
		out.State = run.DeployConfirmed
	case failed:
		out.State = run.DeployFailed
	}
	if len(runs) > 0 && whole {
		out.Run, err = g.failedJob(ctx, runs[len(runs)-1], out.State == run.DeployFailed && !out.Newer)
	}
	return out, err
}

// runIn is the workflow run that an address on GitHub belongs to, or 0.
func runIn(address string) int64 {
	m := actionsRun.FindStringSubmatch(address)
	if m == nil {
		return 0
	}
	id, _ := strconv.ParseInt(m[1], 10, 64) // digits only
	return id
}

// deployRuns returns the runs that deployed a commit, newest first. link is any
// run of the same workflow; without one there are none. Of a DeployWorkflow only
// those count that a push to the default branch started. The last one was started
// for the commit itself, or for the merge queue's group that it landed in,
// unless whole is false: then there are too many to see it.
func (g *GitHubREST) deployRuns(ctx context.Context, link int64, sha string) (runs []workflowRun, whole bool, err error) {
	workflow := url.PathEscape(g.cfg.DeployWorkflow) + "/runs?event=push&"
	if g.cfg.DeployWorkflow == "" {
		if link == 0 {
			return nil, true, nil
		}
		of, err := g.workflowRun(ctx, link)
		if status(err) == http.StatusNotFound || err == nil && of.Workflow == 0 {
			return nil, true, nil // GitHub deletes old runs
		}
		if err != nil {
			return nil, false, err
		}
		workflow = strconv.FormatInt(of.Workflow, 10) + "/runs?"
	}
	repo, err := g.facts(ctx)
	if err != nil {
		return nil, false, err
	}
	var page struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	const most = 50
	if err := g.get(ctx, fmt.Sprintf("%s/actions/workflows/%sbranch=%s&per_page=%d", g.path, workflow, url.QueryEscape(repo.DefaultBranch), most), &page); err != nil {
		return nil, false, err
	}
	for i, r := range page.Runs {
		// Each run on the default branch is of its newest commit, so those
		// before this one do not have the commit either.
		if holds, err := g.contains(ctx, r.SHA, sha); err != nil {
			return nil, false, err
		} else if !holds {
			return page.Runs[:i], true, nil
		}
	}
	return page.Runs, len(page.Runs) < most, nil
}

// failedJob returns the job that failed first in the newest try of a run, with
// its log, or nil. One that somebody cancelled counts only when asked for: a
// later run cancels one that has not begun.
func (g *GitHubREST) failedJob(ctx context.Context, r workflowRun, cancelled bool) (*run.Check, error) {
	if r.Status != "completed" || passed(r.Conclusion) {
		return nil, nil //nolint:nilnil // nothing failed
	}
	type job struct {
		ID          int64     `json:"id"`
		Name        string    `json:"name"`
		Conclusion  string    `json:"conclusion"`
		CompletedAt time.Time `json:"completed_at"`
	}
	type jobs struct {
		Jobs []job `json:"jobs"`
	}
	var failed []job
	err := pages(ctx, g, fmt.Sprintf("%s/actions/runs/%d/jobs?filter=latest&per_page=100", g.path, r.ID), func(page jobs) {
		for _, j := range page.Jobs {
			if j.Conclusion != "" && !passed(j.Conclusion) && (cancelled || j.Conclusion != "cancelled") {
				failed = append(failed, j)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	c := &run.Check{Name: r.Name, RunID: r.ID, Attempt: max(r.Attempt, 1), Conclusion: r.Conclusion, FinishedAt: r.UpdatedAt}
	if len(failed) == 0 {
		if r.Conclusion == "startup_failure" {
			return c, nil // it never had a job
		}
		return nil, nil //nolint:nilnil // it was cancelled
	}
	slices.SortStableFunc(failed, func(a, b job) int {
		// What was cancelled was so because of what failed.
		if x, y := a.Conclusion == "cancelled", b.Conclusion == "cancelled"; x != y {
			if x {
				return 1
			}
			return -1
		}
		return a.CompletedAt.Compare(b.CompletedAt)
	})
	c.Name, c.JobID, c.Conclusion = failed[0].Name, failed[0].ID, failed[0].Conclusion
	c.Log, _ = g.jobLog(ctx, c.JobID) // without it the failure is still one
	return c, ctx.Err()
}

// contains reports whether sha is head or one of its ancestors.
func (g *GitHubREST) contains(ctx context.Context, head, sha string) (bool, error) {
	if head == sha {
		return true, nil
	}
	key := [2]string{head, sha}
	g.mu.Lock()
	holds, known := g.holds[key]
	g.mu.Unlock()
	if known {
		return holds, nil // it cannot change
	}
	var cmp struct {
		Status string `json:"status"`
	}
	err := g.get(ctx, g.path+"/compare/"+url.PathEscape(sha)+"..."+url.PathEscape(head)+"?per_page=1&page=2", &cmp)
	if status(err) == http.StatusNotFound {
		return false, nil // a commit GitHub no longer has
	}
	if err != nil {
		return false, err
	}
	holds = cmp.Status == "ahead" || cmp.Status == "identical"
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holds[key] = holds
	return holds, nil
}

// Landed says what a merged pull request changed. See GitHub.
func (g *GitHubREST) Landed(ctx context.Context, number int64) (at time.Time, files []run.DiffFile, err error) {
	p, err := g.pull(ctx, number)
	if err != nil {
		return at, nil, err
	}
	type file struct {
		Name     string `json:"filename"`
		Status   string `json:"status"`
		Previous string `json:"previous_filename"`
	}
	err = pages(ctx, g, g.pullPath(number)+"/files?per_page=100", func(page []file) {
		for _, f := range page {
			d := run.DiffFile{Path: f.Name, Status: "M"}
			switch f.Status {
			case "added", "copied":
				d.Status = "A"
			case "removed":
				d.Status = "D"
			case "renamed":
				d.Status, d.OldPath = "R", f.Previous
			}
			files = append(files, d)
		}
	})
	return p.MergedAt, files, err
}
