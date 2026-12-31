package run

import (
	"path"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// askedToUpdate starts the name under which Outages remembers the rebases of a
// change that only had to see what landed since.
const askedToUpdate = "update of "

// untested says why a change has to move onto the newest default branch before
// it merges, or nothing. A merge queue tests the two together by itself.
// Without one, passed checks say nothing about what landed since the change
// left the default branch, unless one of the two is only documents.
func untested(a Attempt, pr *PullRequest) string {
	switch {
	case pr.Queue:
		return ""
	case pr.Outdated:
		return "GitHub merges it only on top of the newest main"
	case !pr.Behind:
		return ""
	case pr.Since == nil:
		return "main has moved, and it is not known what changed there"
	}
	var ours []string
	for _, f := range a.Change.Diff.Files {
		ours = append(ours, f.Path)
		if f.OldPath != "" {
			ours = append(ours, f.OldPath)
		}
	}
	if len(ours) == 0 {
		return "main has moved, and it is not known what the change touches"
	}
	for _, name := range pr.Since {
		if slices.Contains(ours, name) {
			return "main has moved, and " + name + " changed there too"
		}
	}
	code := func(name string) bool { return !onlyRead(name) }
	if !slices.ContainsFunc(pr.Since, code) || !slices.ContainsFunc(ours, code) {
		return ""
	}
	return "main has moved, and no check has seen the two together"
}

// onlyRead is whether a file is a document that only people read. One beside
// code may be built in or compared by a test, and agents act on some of them. A
// text file counts by its name only: builds read many, such as CMakeLists.txt.
func onlyRead(name string) bool {
	if path.Dir(name) != "." && !strings.HasPrefix(name, "docs/") {
		return false
	}
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case "", ".txt", ".md", ".rst", ".adoc":
	default:
		return false
	}
	switch strings.TrimSuffix(strings.ToLower(path.Base(name)), ext) {
	case "readme", "license", "licence", "copying", "notice", "authors", "contributors", "changelog", "changes":
		return true
	}
	return ext != "" && ext != ".txt" && concerns(name) == ""
}

// update moves a change whose checks passed onto the newest default branch, so
// that they run on both. It gives up when others land faster than the checks
// run. What this run merges itself does not count, since that comes to an end.
func (p *pass) update(a Attempt, why string) []Action {
	if o, again := p.Outages[askedToUpdate+a.Task]; again {
		if p.Now.Sub(o.LastRetry) < lagLimit {
			return withState(a, model.AttemptWaiting) // it may not show yet
		}
		if p.since(hubNeeds, o.Since, p.lastMerge(a.Repo)) >= stuckLimit {
			return park(a, model.ParkReview, "its checks passed, and main moves on each time before they have run on top of it")
		}
	}
	return p.rebase(a, why, askedToUpdate+a.Task)
}

// lastMerge is when a merge of this run into a repository last moved on.
func (p *pass) lastMerge(repo string) time.Time {
	at := time.Time{}
	for _, a := range p.Run.Attempts {
		if a.Repo == repo && (a.State == model.AttemptMerged || a.State == model.AttemptLanded) && a.UpdatedAt.After(at) {
			at = a.UpdatedAt
		}
	}
	return at
}
