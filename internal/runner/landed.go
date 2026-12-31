package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// A copy of unfinished work is there for whoever goes on with the task. Once
// the task has landed nobody does, and a copy with nothing else in it goes. One
// with anything that did not land stays for a person, and the report names it.

// LandedCopies is implemented by a Repo that can tell whether a copy holds more
// than what landed.
type LandedCopies interface {
	// SavedCopies returns the names of all copies on GitHub.
	SavedCopies(ctx context.Context) ([]string, error)
	// DropLanded removes the copies of branch's work whose every version of
	// every file is also in head, the change that merged, or on the default
	// branch, which has it as merge. The branch itself stays, and counts among
	// More when it went on after that with something no copy holds.
	DropLanded(ctx context.Context, branch, head, merge string) (Dropped, error)
}

// Dropped says what became of the copies of a branch's work, by name.
type Dropped struct {
	Gone []string
	More []string // they hold more than what landed, and were not touched. The branch may be among them
	// Stuck hold nothing more, and GitHub refuses to delete them. Why is what it
	// says. Asking again changes nothing.
	Stuck []string
	Why   string
}

// SavedCopies is for LandedCopies.
func (g *GitRepo) SavedCopies(ctx context.Context) ([]string, error) {
	// It needs no commit from there, but git has to run somewhere.
	if err := g.open(ctx); err != nil {
		return nil, err
	}
	heads, err := g.remote(ctx, SavedPrefix+"*")
	if err != nil {
		return nil, err
	}
	var out []string
	for name := range heads {
		out = append(out, name)
	}
	slices.Sort(out)
	return out, nil
}

// DropLanded is for LandedCopies.
func (g *GitRepo) DropLanded(ctx context.Context, branch, head, merge string) (out Dropped, err error) {
	if _, err := g.main(ctx, 0); err != nil {
		return out, err
	}
	if err := g.check(ctx, branch); err != nil {
		return out, err
	}
	landed, err := g.resolve(ctx, merge)
	if err != nil {
		return out, err
	}
	if landed != "" {
		in, err := g.isAncestor(ctx, landed, g.mainRef())
		if err != nil {
			return out, err
		}
		if !in {
			landed = ""
		}
	}
	if landed == "" {
		return out, fmt.Errorf("the merge of %s is not on the default branch", branch)
	}
	heads, err := g.remote(ctx, append(copyNames(branch), branch)...)
	if err != nil {
		return out, err
	}
	names := sortedCopies(heads, branch)
	if tip := heads[branch]; tip != "" && tip != head {
		names = append(names, branch)
	}
	incoming := func(i int) string { return fmt.Sprintf("refs/worklode/incoming/%d/%s", i, esc(branch)) }
	if len(names) > 0 {
		get := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", g.cfg.URL}
		var gone []string
		for i, name := range names {
			get = append(get, "+refs/heads/"+name+":"+incoming(i))
			gone = append(gone, "delete "+incoming(i))
		}
		defer func() {
			if derr := g.refs(context.WithoutCancel(ctx), gone...); err == nil {
				err = derr
			}
		}()
		if _, err := g.remoteGit(ctx, get...); err != nil {
			return out, err
		}
	}
	// The branch may be gone from GitHub, and its commits never here.
	if head != "" {
		if head, err = g.resolve(ctx, head); err != nil {
			return out, err
		}
	}
	for _, name := range names {
		sha := heads[name]
		more, err := g.holdsMore(ctx, sha, head, landed)
		if err != nil {
			return out, err
		}
		if more {
			if name != branch || !slices.ContainsFunc(out.More, func(c string) bool { return heads[c] == sha }) {
				out.More = append(out.More, name)
			}
			continue
		}
		if name == branch {
			continue // it is GitHub's or a person's to delete
		}
		switch why, err := g.deleteBranch(ctx, name, sha); {
		case err != nil:
			return out, err
		case why != "":
			out.Stuck, out.Why = append(out.Stuck, name), why
		default:
			out.Gone = append(out.Gone, name)
		}
	}
	return out, nil
}

// reNotAllowed is GitHub's refusal of a credential that may not write there.
var reNotAllowed = regexp.MustCompile(`returned error: 403|Permission to \S+ denied`)

// deleteBranch deletes a branch on GitHub that still ends in sha. no is why
// GitHub does not allow it, for good.
func (g *GitRepo) deleteBranch(ctx context.Context, name, sha string) (no string, err error) {
	ref := "refs/heads/" + name
	out, err := g.remoteGit(ctx, "push", "--porcelain", "--no-verify", "--force-with-lease="+ref+":"+sha, g.cfg.URL, ":"+ref)
	if err == nil || ctx.Err() != nil {
		return "", err
	}
	if i := strings.Index(out, "[remote rejected]"); i >= 0 { // a protected branch
		no, _, _ = strings.Cut(out[i+len("[remote rejected]"):], "\n")
		return strings.Trim(no, " ()"), nil
	}
	if m := reNotAllowed.FindString(err.Error()); m != "" {
		return "its credential may not (403)", nil
	}
	return "", err
}

// sortedCopies returns which of heads are copies of a branch's work, in order.
func sortedCopies(heads map[string]string, branch string) []string {
	var out []string
	for name := range heads {
		if copyNumber(name, branch) > 0 {
			out = append(out, name)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return copyNumber(a, branch) - copyNumber(b, branch) })
	return out
}

// holdsMore reports whether any commit of a copy puts something into a file, or
// takes one away, that no commit of the change that landed or of the default
// branch did.
func (g *GitRepo) holdsMore(ctx context.Context, sha, head, landed string) (bool, error) {
	known := []string{g.mainRef()}
	if head != "" {
		known = append(known, head)
	}
	mine, err := g.changes(ctx, append([]string{sha, "--not"}, known...)...)
	if err != nil {
		return false, err
	}
	base, err := g.line(ctx, opt{}, "merge-base", sha, g.mainRef())
	if err != nil {
		return false, err
	}
	theirs, err := g.changes(ctx, append(slices.Clone(known), "--not", base)...)
	if err != nil {
		return false, err
	}
	maps.DeleteFunc(mine, func(c change, _ bool) bool { return theirs[c] })
	// It may also be as it was before, or as the merge left it.
	for _, at := range []string{base, landed} {
		if len(mine) == 0 {
			break
		}
		there, err := g.entries(ctx, at)
		if err != nil {
			return false, err
		}
		maps.DeleteFunc(mine, func(c change, _ bool) bool { return there[c.path] == c.entry })
	}
	return len(mine) > 0, nil
}

// change is a file, and its mode and content after a commit.
type change struct{ path, entry string }

// noEntry stands for no file, as a missing one does in entries.
const noEntry = ""

// changes returns what the commits of a rev-list make of the files they change.
func (g *GitRepo) changes(ctx context.Context, revs ...string) (map[change]bool, error) {
	// A merge counts for what it adds to the branch it was made on.
	args := append([]string{"log", "--format=", "--raw", "-z", "--no-abbrev", "--no-renames", "--no-ext-diff", "--no-textconv",
		"--root", "--diff-merges=first-parent", "--ignore-submodules=none"}, revs...)
	out, err := g.git(ctx, opt{}, append(args, "--")...)
	if err != nil {
		return nil, err
	}
	all := map[change]bool{}
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); i++ {
		// :100644 100644 <blob> <blob> M, and then the path
		meta, ok := strings.CutPrefix(strings.TrimSpace(parts[i]), ":")
		if !ok && meta == "" {
			continue // between two commits
		}
		f := strings.Fields(meta)
		if !ok || len(f) != 5 || i+1 == len(parts) {
			return nil, fmt.Errorf("git log says %q", parts[i])
		}
		i++
		c := change{path: parts[i], entry: f[1] + " " + f[3]}
		if f[4] == "D" {
			c.entry = noEntry
		}
		all[c] = true
	}
	return all, nil
}

// entries returns the mode and the content of every file of a commit.
func (g *GitRepo) entries(ctx context.Context, sha string) (map[string]string, error) {
	out, err := g.git(ctx, opt{}, "ls-tree", "-r", "-z", "--full-tree", sha)
	if err != nil {
		return nil, err
	}
	all := map[string]string{}
	for l := range strings.SplitSeq(strings.Trim(out, "\x00"), "\x00") {
		// 100644 blob <blob>\t<path>
		meta, path, _ := strings.Cut(l, "\t")
		if f := strings.Fields(meta); len(f) == 3 {
			all[path] = f[0] + " " + f[2]
		}
	}
	return all, nil
}

// dropLanded removes the copies of a change that has landed, and returns the
// place that the server is to name after that. Trouble with it is no reason to
// call the change anything but landed.
func (r *Runner) dropLanded(ctx context.Context, s *seen, place *string) (*string, Dropped, error) {
	repo, ok := r.cfg.Repo.(LandedCopies)
	merge := s.MergeSHA
	if s.PR != nil && s.PR.MergeSHA != "" {
		merge = s.PR.MergeSHA
	}
	if !ok || merge == "" {
		return place, Dropped{}, nil
	}
	got, err := r.dropCopies(ctx, repo, s.Branch, s.HeadSHA, merge, s.Task)
	if err != nil {
		r.githubAway(ctx, err)
		if key := fmt.Sprintf("drop landed %d", s.ID); !r.failed(key, 3, 0) {
			return nil, Dropped{}, err
		}
		r.sayErr(s.Task+" landed copy", err)
		return place, Dropped{}, nil
	}
	was := s.SavedAt
	if place != nil {
		was = *place
	}
	now := placesLeft(was, s.Branch, got.More)
	err = r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) {
		if name := copyIn(st.Place); name != "" && !slices.Contains(got.More, name) {
			st.Place, st.PlaceOf, st.Dropped = "", "", true
		}
	})
	if err != nil || place == nil && now == s.SavedAt {
		return place, got, err
	}
	return &now, got, nil
}

// stuckNote asks a person to delete the copies that the runner may not.
func stuckNote(names []string) string {
	if len(names) == 0 {
		return ""
	}
	more := ""
	if n := len(names) - 3; n > 0 {
		names, more = names[:3], fmt.Sprintf(" and %d more", n)
	}
	return "A person can delete " + strings.Join(names, ", ") + more + ": all of it has landed, and GitHub does not let the runner."
}

// dropCopies does it for one branch, and says what came of it.
func (r *Runner) dropCopies(ctx context.Context, repo LandedCopies, branch, head, merge, task string) (Dropped, error) {
	sctx, cancel := r.step(ctx)
	defer cancel()
	got, err := repo.DropLanded(sctx, branch, head, merge)
	for _, name := range got.Gone {
		r.say(task, fmt.Sprintf("removed %s: all that is in it has landed.", name))
		r.cfg.Metrics.savedCopy(copyDeleted)
	}
	if err != nil {
		return got, fmt.Errorf("remove the copies of %s, which has landed: %w", branch, err)
	}
	for _, name := range got.More {
		r.say(task, fmt.Sprintf("%s stays: it holds work that did not land.", name))
		if name != branch {
			r.cfg.Metrics.savedCopy(copyKept)
		}
	}
	for _, name := range got.Stuck {
		r.say(task, fmt.Sprintf("%s stays: all of it has landed, and GitHub does not let the runner delete it: %s.", name, got.Why))
		r.cfg.Metrics.savedCopy(copyKept)
	}
	return got, nil
}

// reCopyPlace is a copy in what the server knows of a place, with the words
// that tie it to the next one.
var reCopyPlace = regexp.MustCompile(`( and )?branch (` + regexp.QuoteMeta(SavedPrefix) + `[^\s,;]+)(, and what its agent did after that in | and )?`)

// placesLeft is a place without the copies of branch that are gone, and with
// all that are left.
func placesLeft(place, branch string, left []string) string {
	place = reCopyPlace.ReplaceAllStringFunc(place, func(m string) string {
		p := reCopyPlace.FindStringSubmatch(m)
		if copyNumber(p[2], branch) == 0 || slices.Contains(left, p[2]) {
			return m
		}
		if p[1] != "" && p[3] != "" {
			return " and "
		}
		return ""
	})
	for _, name := range left {
		if !slices.Contains(reCopy.FindAllString(place, -1), name) {
			if place != "" {
				place += " and "
			}
			place += "branch " + name
		}
	}
	return place
}

// sweeping is the job that looks at old copies, in the place of an attempt.
const sweeping = 0

// oldCopies looks at the copies of tasks that landed after their run, mostly by
// a person's hand. It does so once for each start of the runner, and one task a
// pass. Nothing waits for it, so it runs beside the pass, and trouble with it
// says nothing about GitHub: whatever needs GitHub finds out by itself.
func (r *Runner) oldCopies(ctx context.Context, w *view) {
	repo, ok := r.cfg.Repo.(LandedCopies)
	if !ok || r.isDraining() || w.run.State != model.RunActive || r.skipGitHub() || r.isBusy(sweeping) || r.copiesListed && len(r.oldBranches) == 0 {
		return
	}
	var own []string // this run sees to them
	for _, a := range w.run.Attempts {
		own = append(own, a.Branch)
	}
	r.do(ctx, sweeping, func(ctx context.Context) {
		if !r.copiesListed {
			sctx, cancel := r.step(ctx)
			names, err := repo.SavedCopies(sctx)
			cancel()
			if err != nil {
				r.copiesListed = r.failed("list copies", 3, 0)
				r.sayErr("copies", fmt.Errorf("list the copies of unfinished work: %w", err))
				return
			}
			var stuck []string
			r.st.read(func(s *state) { stuck = slices.Clone(s.Stuck) })
			names = slices.DeleteFunc(names, func(name string) bool { return slices.Contains(stuck, name) })
			r.copiesListed, r.oldBranches = true, copiedBranches(names)
		}
		if len(r.oldBranches) == 0 {
			return
		}
		branch := r.oldBranches[0]
		r.oldBranches = r.oldBranches[1:]
		if slices.Contains(own, branch) {
			return
		}
		if err := r.oldCopy(ctx, repo, branch); err != nil && !errors.Is(err, context.Canceled) {
			r.sayErr("copies", err) // the next start tries again
		}
	})
}

func (r *Runner) oldCopy(ctx context.Context, repo LandedCopies, branch string) error {
	sctx, cancel := r.step(ctx)
	defer cancel()
	pr, err := r.cfg.GitHub.PullRequest(sctx, branch, 0)
	if err != nil {
		return fmt.Errorf("read the pull request of %s: %w", branch, err)
	}
	if pr == nil || !pr.Merged || pr.MergeSHA == "" {
		return nil
	}
	switch d, err := r.cfg.GitHub.Deploy(sctx, pr.MergeSHA); {
	case err != nil:
		return fmt.Errorf("read the deploy of %s: %w", branch, err)
	case d.State != run.DeployConfirmed:
		return nil
	}
	got, err := r.dropCopies(ctx, repo, branch, pr.HeadSHA, pr.MergeSHA, "")
	if err != nil || len(got.Stuck) == 0 {
		return err
	}
	// The end of the run names them, and this run does not ask again.
	return r.st.update(func(s *state) { s.Stuck = append(s.Stuck, got.Stuck...) })
}

// copiedBranches returns the branches that names may be copies of. A name that
// ends in a number is the copy of either of two, and of the one that has a pull
// request in the end.
func copiedBranches(names []string) []string {
	var out []string
	add := func(b string) {
		if b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	for _, name := range names {
		b, ok := strings.CutPrefix(name, SavedPrefix)
		if !ok {
			continue
		}
		add(b)
		if i := strings.LastIndex(b, "-"); i > 0 {
			if n, err := strconv.Atoi(b[i+1:]); err == nil && n > 1 {
				add(b[:i])
			}
		}
	}
	return out
}
