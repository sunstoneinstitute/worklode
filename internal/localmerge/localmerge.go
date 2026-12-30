// Package localmerge answers from a local clone whether a task branch's work
// has landed: for a git hook reporting what one event brought in (Probe), and
// on demand for the manual close (Landed). The answer is heuristic.
//
// It is a leaf (stdlib and internal/gitexec) so that both lode and lode-hook
// can import it.
package localmerge

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
)

// maxSquashScan bounds how many commits one probe hashes for the squash
// test. For an event the window is what it added to the default branch — one
// commit for a local squash, a day's work for a pull — so the cap only bites
// on an unusually large fetch or a long-forked branch, where the probe says so.
const maxSquashScan = 200

// maxBranchLog bounds how many of a branch's reflog entries committedOn reads.
const maxBranchLog = 100

// Landed reports whether branch's work is contained in target right now,
// with no event window (WL-REQ-135). target is a local branch name or a
// remote-tracking ref such as origin/main. HEAD is never consulted: in a task
// worktree it is the task branch itself. warn may be nil.
func Landed(root, branch, target string, warn func(string, ...any)) bool {
	// Ancestry alone cannot tell merged work from a branch that never had a
	// commit: after a merge the merge base is the branch tip either way.
	if gitexec.OK(root, "merge-base", "--is-ancestor", branch, target) {
		return committedOn(root, branch)
	}
	// --fork-point reads target's reflog, so it survives a rewritten target.
	fork, ok := gitexec.Line(root, "merge-base", "--fork-point", target, branch)
	if !ok {
		fork, ok = gitexec.Line(root, "merge-base", target, branch)
	}
	if !ok {
		return false // unrelated history, or no such branch
	}
	// Only merge commits of its own: cherry would print nothing, which
	// replayLanded reads as landed.
	n, ok := gitexec.Line(root, "rev-list", "--no-merges", "--count", target+".."+branch)
	if !ok || n == "0" {
		return false
	}
	p := &Probe{Warn: warn, root: root, prev: fork, head: target, window: "on " + target + " since the branch forked"}
	return p.replayLanded(branch) || p.squashLanded(branch)
}

// committedOn reports whether a commit made on branch is still part of it, as
// itself or replayed by a rebase. The branch reflog is the only record of
// that. Without one (expired, or a branch only ever fetched) the answer is
// false: an accepted false negative.
func committedOn(root, branch string) bool {
	out, err := gitexec.Bytes(root, "log", "-g", "-n", strconv.Itoa(maxBranchLog),
		"--format=%H %gs", "refs/heads/"+branch, "--")
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		sha, action, _ := strings.Cut(line, " ")
		verb, _, _ := strings.Cut(action, ":")
		switch verb {
		case "commit", "commit (amend)", "commit (initial)", "cherry-pick", "revert", "am":
		default:
			continue // created, reset, merged or rebased: not new work
		}
		// No "+" line: sha is in branch, or its patch is. A commit that was
		// reset away is neither.
		left, err := gitexec.Bytes(root, "cherry", branch, sha, sha+"~1")
		if err == nil && !strings.HasPrefix(string(left), "+") {
			return true
		}
	}
	return false
}

func (p *Probe) warn(format string, args ...any) {
	if p.Warn != nil {
		p.Warn(format, args...)
	}
}

// Probe answers "did this branch's work land in HEAD with this event?"
// once per candidate branch, holding the one part of the answer that is
// per-event rather than per-branch: the patch ids of the commits this event
// added, computed lazily and at most once.
type Probe struct {
	// Warn receives what the probe could not fully check; nil means silent.
	Warn func(format string, args ...any)

	root   string
	prev   string          // the commit HEAD was at before this event
	def    string          // the repo's default branch name, e.g. "main"
	head   string          // where the work has to have arrived; "HEAD" for an event
	window string          // names prev..head in the scan-cap warning
	landed map[string]bool // patch ids in prev..head; see landedPatches
	loaded bool
}

// NewProbe probes what one event added to the default branch def: the commits
// between prev, where HEAD was before it, and HEAD.
func NewProbe(root, prev, def string, warn func(string, ...any)) *Probe {
	return &Probe{Warn: warn, root: root, prev: prev, def: def, head: "HEAD", window: "this event added"}
}

// LandedNow reports whether branch's work is in HEAD now and was not in prev
// (the commit this event built on).
//
// Three ways for work to arrive, cheapest first; each runs only for a branch
// the one before it rejected:
//
//   - branch is an ancestor of HEAD — a true merge or a fast-forward, SHAs
//     intact.
//   - every commit in branch has a patch-equivalent commit in HEAD — commits
//     replayed one for one, as a rebase or a run of cherry-picks does.
//   - branch's combined diff is one of the commits this event added — a
//     squash, where N commits collapsed into one and nothing matches
//     commit-for-commit.
//
// hasNoOwnCommits guards against a still-empty task branch, whether it has
// sat untouched since creation or was rebased onto an incoming commit during
// this very event — ordinary practice whenever a worktree's base has drifted
// from origin. Either way its tip ends up contained in origin's default
// branch without branch itself having contributed anything: a real local
// merge is what this handler exists to catch (repos with no webhook, so
// nothing has reached origin yet), so any commit of branch's own shows up as
// ahead of origin here, landed or not. A repo with no origin/def to compare
// against (never fetched) answers false, leaving the ancestry checks below as
// the only guard, same as before this existed.
func (p *Probe) hasNoOwnCommits(branch string) bool {
	count, ok := gitexec.Line(p.root, "rev-list", "--count", "origin/"+p.def+".."+branch)
	return ok && count == "0"
}

// LandedNow applies the three tests above. The prev test excludes what prev
// already contained, which makes the handler self-limiting: the commit after a merge does not re-report it.
func (p *Probe) LandedNow(branch string) bool {
	if p.hasNoOwnCommits(branch) {
		return false // nothing of branch's own has landed anywhere
	}
	if gitexec.OK(p.root, "merge-base", "--is-ancestor", branch, p.prev) {
		return false // already delivered before this event
	}
	if gitexec.OK(p.root, "merge-base", "--is-ancestor", branch, p.head) {
		return true
	}
	return p.replayLanded(branch) || p.squashLanded(branch)
}

// replayLanded reports whether every commit in branch has a patch-equivalent
// commit already in HEAD. `git cherry` prints one line per commit, "+" for
// one with no equivalent upstream and "-" for one whose patch is already
// there, so "landed" means no "+" line, not no output.
func (p *Probe) replayLanded(branch string) bool {
	out, err := gitexec.Bytes(p.root, "cherry", p.head, branch)
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "+") {
			return false
		}
	}
	return true
}

// squashLanded reports whether branch's combined diff arrived as one of the
// commits this event added — a squash merge.
//
// replayLanded cannot see this: it matches patch ids commit by commit, so
// squashing more than one commit into one matches nothing and every commit
// comes back "+". Hashing the branch's whole diff instead matches the squash
// however many commits went into it — which is the common case, "Squash and
// merge" on a branch with more than one commit being GitHub's default.
//
// Scoping the match to the commits this event added is what keeps it from
// re-reporting: a squashed branch is never an ancestor of anything, so the
// prev test above cannot retire it, but the squash commit sits in this
// event's window exactly once.
func (p *Probe) squashLanded(branch string) bool {
	base, ok := gitexec.Line(p.root, "merge-base", p.prev, branch)
	if !ok {
		return false // unrelated history: no combined diff to speak of
	}
	ids := gitPatchIDs(p.root, nil, "diff-tree", "-p", "-r", "--no-renames", "--no-color", base, branch)
	if len(ids) != 1 {
		return false // an empty diff is not a delivery
	}
	return p.landedPatches()[ids[0]]
}

// landedPatches returns the patch ids of the commits this event added to the
// default branch, computing them at most once per event. Merges are skipped:
// they carry no diff of their own, and a squash is never one.
func (p *Probe) landedPatches() map[string]bool {
	if p.loaded {
		return p.landed
	}
	p.loaded = true
	out, err := gitexec.Bytes(p.root, "rev-list", "--no-merges", p.prev+".."+p.head)
	if err != nil {
		return nil
	}
	revs := strings.Fields(string(out))
	if len(revs) == 0 {
		return nil // a merge commit alone adds no diff a squash could match
	}
	if len(revs) > maxSquashScan {
		p.warn("squash probe reads the newest %d of the %d commits %s; an older squash falls back to the webhook",
			maxSquashScan, len(revs), p.window)
		revs = revs[:maxSquashScan]
	}
	stdin := []byte(strings.Join(revs, "\n") + "\n")
	p.landed = make(map[string]bool, len(revs))
	for _, id := range gitPatchIDs(p.root, stdin, "diff-tree", "--stdin", "-p", "-r", "--no-renames", "--no-color") {
		p.landed[id] = true
	}
	return p.landed
}

// gitPatchIDs runs a diff-producing git command and hashes its output with
// `git patch-id`, the same normalizing hash `git cherry` compares — it
// ignores whitespace, so a squash that reflows still matches. Rename
// detection is forced off on both sides of every comparison so the answer
// does not depend on the repo's diff config.
//
// It returns one id per patch, in order, and nothing at all for an empty
// diff: patch-id prints a line only for a patch that changes something.
func gitPatchIDs(root string, stdin []byte, args ...string) []string {
	diff := gitexec.Cmd(root, args...)
	diff.Stdin = bytes.NewReader(stdin)
	patch, err := diff.Output()
	if err != nil || len(patch) == 0 {
		return nil
	}
	hash := gitexec.Cmd(root, "patch-id", "--stable")
	hash.Stdin = bytes.NewReader(patch)
	out, err := hash.Output()
	if err != nil {
		return nil
	}
	var ids []string
	for line := range strings.SplitSeq(string(out), "\n") {
		// Each line is "<patch id> <commit id>"; the commit id is zero for a
		// diff fed in without its commit header.
		if id, _, found := strings.Cut(strings.TrimSpace(line), " "); found && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// DefaultBranch resolves the repo's default branch from origin/HEAD, the ref
// `git clone` sets and `git remote set-head origin -a` repairs.
//
// A clone without it falls back to the conventional names, accepting one of
// them only when it is the sole candidate present: guessing wrong here would
// report merges from a long-lived branch as deliveries, so an ambiguous repo
// reports nothing and leaves delivery to the webhook.
func DefaultBranch(root string) (string, bool) {
	if ref, ok := gitexec.Line(root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); ok {
		if _, name, found := strings.Cut(ref, "/"); found && name != "" {
			return name, true
		}
	}
	local := LocalBranches(root)
	var found string
	for _, name := range []string{"main", "master"} {
		if !local[name] {
			continue
		}
		if found != "" {
			return "", false // ambiguous
		}
		found = name
	}
	return found, found != ""
}

// LocalBranches returns the set of branch names in root, in one git call.
func LocalBranches(root string) map[string]bool {
	out, err := gitexec.Bytes(root, "for-each-ref", "--format=%(refname:short)", "refs/heads/")
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			set[name] = true
		}
	}
	return set
}
