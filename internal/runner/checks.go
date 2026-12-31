package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

const (
	actionsApp = "github-actions"
	// logTail is how much of a failed job's log the rules get: its last
	// megabyte. maxLogRead is where the runner stops reading.
	logTail    = 1 << 20
	maxLogs    = 50
	maxLogRead = 256 << 20
	// logLines and maxLog bound the part of it an agent gets.
	logLines = 200
	maxLog   = 15_000
)

// checkRun is one run of one check, as GitHub describes it.
type checkRun struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	CompletedAt time.Time `json:"completed_at"`
	DetailsURL  string    `json:"details_url"`
	App         struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
	} `json:"app"`
	Suite struct {
		ID int64 `json:"id"`
	} `json:"check_suite"`
}

type checkRuns struct {
	Runs []checkRun `json:"check_runs"`
}

// found is a check and who reported it. app is 0 for a commit status, which
// does not say.
type found struct {
	run.Check
	app int64
}

func passed(conclusion string) bool {
	return conclusion == "success" || conclusion == "neutral" || conclusion == "skipped"
}

var actionsRun = regexp.MustCompile(`/actions/runs/(\d+)`)

// checked is what is known of the checks of one commit.
type checked struct {
	checks []run.Check
	done   bool // whether they are all over
	free   bool // none is required, so they are all there are
	// order and review are what the statuses of Worklode say:
	// run.PullRequest.DeployOrder and ReviewStatus.
	order, review string
}

// checks returns the checks that count on a commit: the required ones, or every
// one there is when none is required. With a required check that failed, or was
// skipped, come the failed jobs of the same workflow run. Logs are filled for
// all that failed; one that nobody can read stays empty.
//
// The statuses that Worklode posts are none of them. The one for the deploy order
// is pending for as long as another task takes, the one for the review for as long
// as a reviewer does, and no run of either could fail.
func (g *GitHubREST) checks(ctx context.Context, sha string, required []requiredCheck) (got checked, err error) {
	all, err := g.checkRuns(ctx, sha)
	if err != nil {
		return got, err
	}
	statuses, err := g.statuses(ctx, sha)
	if err != nil {
		return got, err
	}
	required = slices.DeleteFunc(slices.Clone(required), func(want requiredCheck) bool {
		switch want.Context {
		case githubauth.DeployOrderStatus:
			got.order = "pending" // GitHub merges nothing before it is there
		case reviewStatus:
			got.review = "pending"
		default:
			return false
		}
		return true
	})
	for _, c := range statuses {
		switch c.Name {
		case githubauth.DeployOrderStatus:
			got.order = cmp.Or(c.Conclusion, "pending")
		case reviewStatus:
			if got.review != "" { // else it holds nothing, and the gate itself says more
				got.review = cmp.Or(c.Conclusion, "pending")
			}
		default:
			all = append(all, c)
		}
	}

	var out []run.Check
	done := true
	if got.free = len(required) == 0; got.free {
		for _, c := range all {
			out = append(out, c.Check)
		}
		if done, err = g.suitesDone(ctx, sha); err != nil {
			return got, err
		}
	}
	for _, want := range required {
		reported := false
		for _, c := range all {
			if c.Name == want.Context && (want.App == nil || c.app == 0 || c.app == *want.App) {
				reported = true
				if !slices.Contains(out, c.Check) { // two rulesets may ask for the same
					out = append(out, c.Check)
				}
			}
		}
		if !reported {
			out = append(out, run.Check{Name: want.Context})
		}
	}
	// A required check is often a job that only sums up the others. What went
	// wrong is in the logs of those. One that was skipped may have been skipped
	// because of them, and GitHub would let that pass.
	for _, sum := range out {
		if sum.RunID == 0 || sum.Conclusion == "" || (passed(sum.Conclusion) && sum.Conclusion != "skipped") {
			continue
		}
		for _, c := range all {
			if c.RunID == sum.RunID && c.Conclusion != "" && !passed(c.Conclusion) && !slices.Contains(out, c.Check) {
				out = append(out, c.Check)
			}
		}
	}
	busy := map[int64]bool{} // by workflow run
	for _, c := range all {
		if c.RunID != 0 && c.Conclusion == "" {
			busy[c.RunID] = true
		}
	}
	for i := range out {
		c := &out[i]
		if c.Conclusion == "" {
			done = false
			continue
		}
		if passed(c.Conclusion) {
			continue
		}
		if c.JobID != 0 {
			c.Log, _ = g.jobLog(ctx, c.JobID) // without it the failure is still one
		}
		if c.RunID != 0 {
			if _, known := busy[c.RunID]; !known {
				busy[c.RunID] = g.runBusy(ctx, c.RunID)
			}
			c.RunBusy = busy[c.RunID]
		}
	}
	got.checks, got.done = out, done
	return got, ctx.Err()
}

// workflowRun is one run of a workflow, as GitHub describes it.
type workflowRun struct {
	ID         int64     `json:"id"`
	Workflow   int64     `json:"workflow_id"`
	Name       string    `json:"name"`
	SHA        string    `json:"head_sha"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	Attempt    int       `json:"run_attempt"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func (g *GitHubREST) workflowRun(ctx context.Context, id int64) (workflowRun, error) {
	var r workflowRun
	err := g.get(ctx, fmt.Sprintf("%s/actions/runs/%d", g.path, id), &r)
	return r, err
}

// runBusy reports whether a workflow run still goes on. A job that waits for
// another one is in no list yet, so the jobs alone do not tell. Where GitHub
// does not say, RerunFailed finds out.
func (g *GitHubREST) runBusy(ctx context.Context, id int64) bool {
	r, err := g.workflowRun(ctx, id)
	return err == nil && r.Status != "" && r.Status != "completed"
}

// checkRuns returns the latest run of every check on a commit. The same name
// in two check suites is two checks: one workflow may run for the push and for
// the pull request, and either can fail.
func (g *GitHubREST) checkRuns(ctx context.Context, sha string) ([]found, error) {
	type key struct {
		name       string
		app, suite int64
	}
	byKey := map[key][]checkRun{}
	var order []key
	err := pages(ctx, g, g.path+"/commits/"+sha+"/check-runs?filter=all&per_page=100", func(page checkRuns) {
		for _, r := range page.Runs {
			k := key{r.Name, r.App.ID, r.Suite.ID}
			if byKey[k] == nil {
				order = append(order, k)
			}
			byKey[k] = append(byKey[k], r)
		}
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(order, func(a, b key) int {
		return cmp.Or(strings.Compare(a.name, b.name), cmp.Compare(a.suite, b.suite))
	})
	var out []found
	for _, k := range order {
		runs := byKey[k]
		slices.SortFunc(runs, func(a, b checkRun) int { return cmp.Compare(a.ID, b.ID) })
		last := runs[len(runs)-1]
		c := run.Check{Name: last.Name, Attempt: len(runs)}
		if last.Status == "completed" {
			c.Conclusion, c.FinishedAt = last.Conclusion, last.CompletedAt
		}
		if last.App.Slug == actionsApp {
			c.JobID = last.ID
			c.RunID = runIn(last.DetailsURL)
		}
		for _, r := range runs[:len(runs)-1] {
			c.PassedBefore = c.PassedBefore || r.Conclusion == "success"
		}
		out = append(out, found{Check: c, app: k.app})
	}
	return out, nil
}

// statuses returns the latest commit status of every context.
func (g *GitHubREST) statuses(ctx context.Context, sha string) ([]found, error) {
	type commitStatus struct {
		State     string    `json:"state"`
		Context   string    `json:"context"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	at := map[string]int{}
	var out []found
	err := pages(ctx, g, g.path+"/commits/"+sha+"/statuses?per_page=100", func(page []commitStatus) {
		for _, s := range page { // newest first
			i, known := at[s.Context]
			if !known {
				i = len(out)
				at[s.Context] = i
				c := run.Check{Name: s.Context}
				switch s.State {
				case "pending":
				case "success":
					c.Conclusion, c.FinishedAt = "success", s.UpdatedAt
				default:
					c.Conclusion, c.FinishedAt = "failure", s.UpdatedAt
				}
				out = append(out, found{Check: c})
			}
			if s.State != "pending" || !known {
				out[i].Attempt++
			}
			if known && s.State == "success" {
				out[i].PassedBefore = true
			}
		}
	})
	return out, err
}

// suitesDone says whether anything on the commit is still to come, where no
// rule names what must. A job that waits for another one is not in the list
// of check runs yet, only its suite is. A commit without any suite is done
// too: the rules wait a while for a first check, and then ask a person.
func (g *GitHubREST) suitesDone(ctx context.Context, sha string) (bool, error) {
	type suites struct {
		Suites []struct {
			Status string `json:"status"`
			Runs   int    `json:"latest_check_runs_count"`
			App    struct {
				Slug string `json:"slug"`
			} `json:"app"`
		} `json:"check_suites"`
	}
	done := true
	err := pages(ctx, g, g.path+"/commits/"+sha+"/check-suites?per_page=100", func(page suites) {
		for _, s := range page.Suites {
			// Some apps open a suite on every commit and never report in it.
			if s.Runs == 0 && s.App.Slug != actionsApp {
				continue
			}
			done = done && s.Status == "completed"
		}
	})
	return done, err
}

// DefaultBranchFailures returns the checks that fail on the newest commit of
// the default branch. See MainChecks.
func (g *GitHubREST) DefaultBranchFailures(ctx context.Context) ([]run.Check, error) {
	sha, err := g.DefaultBranchHead(ctx)
	if err != nil {
		return nil, err
	}
	got, err := g.checks(ctx, sha, nil)
	return slices.DeleteFunc(got.checks, func(c run.Check) bool { return c.Conclusion == "" || passed(c.Conclusion) }), err
}

// jobLog returns the end of a failed job's log. A job that failed stays as it
// is, so its log is read once.
func (g *GitHubREST) jobLog(ctx context.Context, job int64) (string, error) {
	g.mu.Lock()
	text, known := g.logs[job]
	until := g.until
	g.mu.Unlock()
	if known {
		return text, nil
	}
	if g.cfg.Now().Before(until) {
		return "", errors.New("GitHub asked for fewer requests")
	}
	raw, err := g.readLog(ctx, job)
	if err != nil {
		return "", fmt.Errorf("GitHub: read the log of job %d: %s", job, g.hide.clean(err.Error()))
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.logs) >= maxLogs {
		clear(g.logs)
	}
	g.logs[job] = raw
	return raw, nil
}

func (g *GitHubREST) readLog(ctx context.Context, job int64) (string, error) {
	// GitHub answers with a redirect to signed storage. The token stays here,
	// and the signature out of every error.
	token, err := g.token(ctx)
	if err != nil {
		return "", err
	}
	client := *g.cfg.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	target := fmt.Sprintf("%s%s/actions/jobs/%d/logs", g.cfg.BaseURL, g.path, job)
	for hop := range 4 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return "", errors.New("GitHub sent an address nobody can read")
		}
		if hop == 0 {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", errors.New("no answer")
		}
		switch {
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			next, err := resp.Location()
			resp.Body.Close()
			if err != nil {
				return "", errors.New("GitHub sent a redirect to nowhere")
			}
			target = next.String()
			continue
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			resp.Body.Close()
			return "", nil // the job never got to write one, or it has expired
		case resp.StatusCode != http.StatusOK:
			resp.Body.Close()
			return "", fmt.Errorf("status %d", resp.StatusCode)
		}
		defer resp.Body.Close()
		return tail(io.LimitReader(resp.Body, maxLogRead), logTail)
	}
	return "", errors.New("too many redirects")
}

// tail returns the last n bytes of r.
func tail(r io.Reader, n int) (string, error) {
	var kept []byte
	buf := make([]byte, 64<<10)
	for {
		k, err := r.Read(buf)
		kept = append(kept, buf[:k]...)
		if len(kept) > 2*n {
			kept = append(kept[:0], kept[len(kept)-n:]...)
		}
		if err == io.EOF {
			return string(kept[max(0, len(kept)-n):]), nil
		}
		if err != nil {
			return "", errors.New("the log was cut off")
		}
	}
}

var (
	logStamp = regexp.MustCompile(`^\x{feff}?\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d+Z `)
	logColor = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")
	// logFailure is a line that starts to say what went wrong. A test run
	// goes on for thousands of lines after it.
	logFailure = regexp.MustCompile(`^\s*--- FAIL|^FAIL\b|^panic: |DATA RACE|(?i:^\s*(fatal )?error\b)|(?i:: error\b)|##\[error\]`)
)

// cutLog is the part of a failed job's log that an agent needs: the last lines
// up to where the job stopped, and before them what each failure says, within
// maxLog bytes.
func cutLog(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	last := -1
	for i, l := range lines {
		l = logColor.ReplaceAllString(logStamp.ReplaceAllString(strings.TrimSuffix(l, "\r"), ""), "")
		if len(l) > 2000 {
			l = l[:2000] + " ..."
		}
		lines[i] = l
		if strings.Contains(l, "##[error]") {
			last = i
		}
	}
	end := len(lines)
	if last >= 0 {
		end = min(last+10, len(lines)) // after it comes only cleaning up
	}
	start := max(0, end-logLines)

	size := 0
	for i := end - 1; i >= start; i-- {
		if size += len(lines[i]) + 1; size > maxLog/2 {
			start = i + 1
			break
		}
	}
	size = 0
	for _, l := range lines[start:end] {
		size += len(l) + 1
	}
	var early []string
	upTo := 0 // the first line not yet taken
	for i := 0; i < start; i++ {
		if !logFailure.MatchString(lines[i]) || i < upTo {
			continue
		}
		from, to := max(upTo, i-5), min(start, i+15)
		part := lines[from:to]
		n := 4
		for _, l := range part {
			n += len(l) + 1
		}
		if size+n > maxLog {
			break
		}
		size += n
		if from > upTo {
			early = append(early, "...")
		}
		early = append(early, part...)
		upTo = to
	}
	if start > upTo {
		early = append(early, "...")
	}
	return strings.ToValidUTF8(strings.Join(append(early, lines[start:end]...), "\n"), "?") + "\n"
}
