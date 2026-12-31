package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/review"
	"github.com/sunstoneinstitute/worklode/internal/worktree"
)

// The change arm of `lode review` (WL-REQ-1775, WL-REQ-1326): reviews of a
// change, whose threads anchor to lines of the branch. The git reads use
// the checkout, and fall back to the API, which reads the pull request's
// repository on GitHub.

// worktreeRoot is the git worktree root of the working directory. A run under
// WithClient has none: the process's working directory is the server's.
func worktreeRoot(ctx context.Context) (string, error) {
	if _, ok := inProcessFromContext(ctx); ok {
		return "", errors.New("no checkout on the server")
	}
	dir, err := workingDir()
	if err != nil {
		return "", err
	}
	root, ok := worktree.Root(dir)
	if !ok {
		return "", errors.New("not inside a git worktree")
	}
	return root, nil
}

// openChangeReview opens a review over a task's change.
func openChangeReview(cmd *cobra.Command, taskID, baseRef, reason string, allowReady bool) error {
	ctx := cmd.Context()
	c, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	if baseRef == "" {
		root, err := worktreeRoot(cmd.Context())
		if err != nil {
			return fmt.Errorf("%w: pass --base-ref <sha> to review a branch head from here", err)
		}
		if baseRef, err = gitexec.Text(root, "rev-parse", "HEAD"); err != nil {
			return err
		}
	}
	t, _, err := c.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if reason == "" && t.Lease != nil {
		me, _, err := c.WhoAmI(ctx)
		if err != nil {
			return err
		}
		if t.Lease.ActorID == me.ID {
			return errors.New("the lease holder opens a review with --reason \"<why>\": one line saying why this change needs a reviewer")
		}
	}
	r, raw, err := c.OpenReview(ctx, model.OpenReviewInput{Task: taskID, BaseRef: baseRef, Reason: reason, AllowReady: allowReady})
	if err != nil {
		return err
	}
	if len(t.Reviewers) == 0 && !jsonOut(cmd) {
		cli.Fprintf(cmd.ErrOrStderr(), "no reviewers were set; defaulted to %s\n", strings.Join(r.Reviewers, ", "))
	}
	printReview(cmd, r, raw)
	return nil
}

// parseChangeAnchor splits <repo>:<path>:<additions|deletions>:<line>. The
// path may itself hold colons: repo is the first field, side and line the
// last two.
func parseChangeAnchor(s string) (model.ReviewAnchor, error) {
	f := strings.Split(s, ":")
	if len(f) < 4 {
		return model.ReviewAnchor{}, fmt.Errorf("--anchor %q is not <repo>:<path>:<additions|deletions>:<line>", s)
	}
	line, err := strconv.Atoi(f[len(f)-1])
	side := f[len(f)-2]
	if err != nil || line < 1 || (side != "additions" && side != "deletions") {
		return model.ReviewAnchor{}, fmt.Errorf("--anchor %q is not <repo>:<path>:<additions|deletions>:<line>", s)
	}
	return model.ReviewAnchor{Repo: f[0], Path: strings.Join(f[1:len(f)-2], ":"), Side: side, Line: line}, nil
}

// fileLines splits file text into lines, dropping the final newline's empty tail.
func fileLines(text string) []string {
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// changeAnchor fills the anchor_text and blob_sha of an anchor on r's change:
// text from the working tree at that line, else from `git show
// <base_ref>:<path>`; anchorText overrides for a reviewer with no checkout
// (WL-REQ-1317). The blob comes from the API when the checkout has no such commit.
func changeAnchor(ctx context.Context, c *cli.Client, r model.Review, a model.ReviewAnchor, anchorText string) (model.ReviewAnchor, error) {
	baseRef := r.BaseRef
	root, rootErr := worktreeRoot(ctx)
	if rootErr == nil {
		a.BlobSHA, _ = gitexec.Text(root, "rev-parse", baseRef+":"+a.Path)
	}
	a.AnchorText = anchorText
	if a.AnchorText == "" {
		if rootErr != nil {
			return a, fmt.Errorf("%w: pass --anchor-text with the line's text", rootErr)
		}
		text := ""
		if b, err := os.ReadFile(filepath.Join(root, a.Path)); err == nil {
			text = string(b)
		} else if text, err = gitexec.Text(root, "show", baseRef+":"+a.Path); err != nil {
			return a, fmt.Errorf("read %s: neither in the working tree nor at %s: %w", a.Path, baseRef, err)
		}
		lines := fileLines(text)
		if a.Line > len(lines) {
			return a, fmt.Errorf("%s has %d lines, not %d", a.Path, len(lines), a.Line)
		}
		a.AnchorText = lines[a.Line-1]
	}
	if a.BlobSHA == "" {
		b, _, err := c.GetReviewBlob(ctx, r.ID, a.Path)
		if err != nil {
			return a, fmt.Errorf("cannot read the blob of %s at %s: %w", a.Path, baseRef, err)
		}
		a.BlobSHA = b.SHA
	}
	return a, nil
}

// commentOnChange opens a thread on a line of a change review.
func commentOnChange(cmd *cobra.Command, c *cli.Client, r model.Review, anchor, anchorText, intent, body string) error {
	a, err := parseChangeAnchor(anchor)
	if err != nil {
		return err
	}
	if a, err = changeAnchor(cmd.Context(), c, r, a, anchorText); err != nil {
		return err
	}
	th, raw, err := c.OpenReviewThread(cmd.Context(), r.ID, model.OpenThreadInput{
		Anchor: a, Intent: intent, Body: body, RaisedByTask: currentTaskID(cmd.Context()), RaisedBySession: currentSessionID(cmd.Context()),
	})
	if err != nil {
		return err
	}
	if jsonOut(cmd) {
		printRaw(cmd, raw)
		return nil
	}
	cli.ReviewThreadRender(cmd.OutOrStdout(), th)
	return nil
}

// submitChange is the author round of a change review: HEAD is the new base,
// and every open thread on an additions line is re-anchored by
// review.ReanchorLine against HEAD, or marked obsolete when it drifted.
// ponytail: deletions threads are left as they were; they anchor into the
// old file, which this round does not change.
func submitChange(cmd *cobra.Command, c *cli.Client, r model.Review) error {
	root, err := worktreeRoot(cmd.Context())
	if err != nil {
		return fmt.Errorf("%w: submit a change review from the change's worktree", err)
	}
	head, err := gitexec.Text(root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	var reanchors []model.ThreadReanchor
	var report []func(w io.Writer)
	for _, t := range r.Threads {
		a := t.Anchor
		if t.Status != "open" || a.Side != "additions" {
			continue
		}
		oldText, err := gitexec.Text(root, "show", a.BlobSHA)
		if err != nil {
			return fmt.Errorf("thread %d: read blob %s: %w", t.ID, a.BlobSHA, err)
		}
		newText, newErr := gitexec.Text(root, "show", "HEAD:"+a.Path)
		line, stage, ok := 0, "drifted", false
		if newErr == nil {
			line, stage, ok = review.ReanchorLine(fileLines(oldText), fileLines(newText), a.Line, a.AnchorText)
		}
		ra := model.ThreadReanchor{Thread: t.ID}
		if ok {
			blob, err := gitexec.Text(root, "rev-parse", "HEAD:"+a.Path)
			if err != nil {
				return err
			}
			ra.Anchor = model.ReviewAnchor{Line: line, BlobSHA: blob}
		} else {
			ra.Status = "obsolete"
		}
		reanchors = append(reanchors, ra)
		id, path, from := t.ID, a.Path, a.Line
		report = append(report, func(w io.Writer) { cli.ReanchorRender(w, id, path, from, line, stage, ok) })
	}
	r, raw, err := c.SubmitReviewRound(cmd.Context(), r.ID, model.ReviewRoundInput{BaseRef: head, Client: "cli", Reanchors: reanchors})
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if jsonOut(cmd) {
		w = cmd.ErrOrStderr()
	}
	for _, f := range report {
		f(w)
	}
	printReview(cmd, r, raw)
	return nil
}

// gated reports whether a verdict on r must name the commits it covers: it is a
// change with an open pull request in a project with a review gate.
func gated(r model.Review) bool {
	return r.Gate != nil && r.Gate.Mode != review.GateOff && len(r.Pulls) > 0
}

// recordHeads remembers the commits r was just shown with, for the verdict that
// follows. Without a review gate the diff shown is not that of the pull requests. A
// run under WithClient has no machine to remember them on.
func recordHeads(cmd *cobra.Command, c *cli.Client, r model.Review) {
	if _, ok := inProcessFrom(cmd); ok || !gated(r) {
		return
	}
	if err := c.RecordReviewHeads(r, time.Now()); err != nil {
		cli.Fprintf(cmd.ErrOrStderr(), "could not remember the commits of review %d: %v\n", r.ID, err)
	}
}

// seenHeads are the commits review id was last shown with here, nil when it was
// not.
func seenHeads(cmd *cobra.Command, c *cli.Client, id int64) []model.ReviewHead {
	if _, ok := inProcessFrom(cmd); ok {
		return nil
	}
	return c.SeenReviewHeads(id)
}

// verdictHeads are the commits a verdict on r covers (WL-REQ-1777), nil where
// there is no review gate. seen are the ones its author read, nil when that is
// not known. A verdict never covers a commit that came after them.
func verdictHeads(r model.Review, seen []model.ReviewHead) ([]model.ReviewHead, error) {
	if !gated(r) {
		return nil, nil
	}
	for _, p := range r.Pulls {
		if p.HeadSHA == "" || p.BaseRef == "" {
			return nil, fmt.Errorf("the commit of %s#%d is not known to Worklode yet: try again in a few minutes", p.Repo, p.Number)
		}
	}
	if seen != nil {
		if moved := cli.HeadsMoved(r, seen); moved != "" {
			return nil, fmt.Errorf("review %d changed since you read it: %s. Read it again with `lode review show %d`, then decide", r.ID, moved, r.ID)
		}
	}
	return cli.PullHeads(r), nil
}

// oneDesk refuses the crit desk on a gated change with several pull requests: crit shows
// one checkout, and the server takes a verdict on all of them or none.
func oneDesk(r model.Review) error {
	if !gated(r) || len(r.Pulls) < 2 {
		return nil
	}
	var names []string
	for _, p := range r.Pulls {
		names = append(names, fmt.Sprintf("%s#%d", p.Repo, p.Number))
	}
	return fmt.Errorf("a verdict on review %d covers %s, and crit shows one of them: read them all with `lode review show %d`, comment with `lode review comment %d`, then run `lode review approve %d` or `lode review set verdict changes_requested %d`",
		r.ID, strings.Join(names, " and "), r.ID, r.ID, r.ID, r.ID)
}

// checkoutHead refuses a checkout at root that is at none of the commits a
// verdict on r covers: crit shows the checkout, not the pull request.
func checkoutHead(root string, r model.Review) error {
	if len(r.Pulls) == 0 {
		return nil
	}
	head, err := gitexec.Text(root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	var want []string
	for _, p := range r.Pulls {
		if p.HeadSHA == head {
			return nil
		}
		want = append(want, fmt.Sprintf("%s#%d is at %s", p.Repo, p.Number, p.HeadSHA))
	}
	return fmt.Errorf("%s is at %s, and %s: check that commit out and re-run", root, head, strings.Join(want, ", "))
}

// checkoutDiff is the raw `git diff <merge-base>..<sha>` of a change, read in the
// working directory's checkout (WL-REQ-1326). The merge base is against branch
// into, or the default branch when into is "".
func checkoutDiff(ctx context.Context, sha, into string) (string, error) {
	root, err := worktreeRoot(ctx)
	if err != nil {
		return "", err
	}
	cands := []string{"origin/" + into, into}
	if into == "" {
		cands = []string{"main", "master"}
		if b, err := worktree.DefaultBranch(root); err == nil {
			cands = append([]string{"origin/" + b}, cands...)
		}
	}
	for _, cand := range cands {
		base, err := gitexec.Text(root, "merge-base", cand, sha)
		if err != nil {
			continue
		}
		out, err := gitexec.Bytes(root, "diff", base+".."+sha)
		return string(out), err
	}
	return "", fmt.Errorf("no merge base of %s with %s here", sha, cmp.Or(into, "the default branch"))
}

// printReviewDiff prints the change's diff after the threads. Where there is a
// review gate that is the diff of every pull request at the commit a verdict
// covers, and an error when one can only be read at another commit. Else it is the
// one at the review's base_ref.
func printReviewDiff(cmd *cobra.Command, c *cli.Client, r model.Review) error {
	where := "the worktree of " + r.Task
	if r.Task == "" {
		where = "a checkout of " + r.PRRepo
	}
	if !gated(r) {
		return printDiff(cmd, c, r, "diff", where, model.ReviewHead{HeadSHA: r.BaseRef})
	}
	for _, p := range r.Pulls {
		if err := printDiff(cmd, c, r, fmt.Sprintf("diff of %s#%d", p.Repo, p.Number), "a checkout of "+p.Repo, p.ReviewHead); err != nil {
			return err
		}
	}
	return nil
}

// printDiff prints the diff of h under title, from the checkout or else the API,
// or says how to read it in where. The API reads the newest commit it knows. When h
// names a pull request and that is another commit, it is an error.
func printDiff(cmd *cobra.Command, c *cli.Client, r model.Review, title, where string, h model.ReviewHead) error {
	w := cmd.OutOrStdout()
	diff, err := checkoutDiff(cmd.Context(), h.HeadSHA, h.BaseRef)
	if err != nil {
		var d model.ReviewDiff
		d, _, err = c.GetReviewDiff(cmd.Context(), r.ID, model.ReviewDiffParams{Repo: h.Repo, Number: h.Number})
		diff = d.Diff
		if err == nil && h.Number != 0 && d.HeadSHA != h.HeadSHA {
			return fmt.Errorf("%s: it moved from %s to %s while you read it: run `lode review show %d` again", title, h.HeadSHA, d.HeadSHA, r.ID)
		}
	}
	if err != nil {
		cli.Fprintf(w, "\n%s: not available here (%v). In %s run: git diff $(git merge-base origin/%s %s)..%s\n",
			title, err, where, cmp.Or(h.BaseRef, "HEAD"), h.HeadSHA, h.HeadSHA)
		return nil
	}
	cli.Fprintf(w, "\n%s:\n", title)
	fmt.Fprint(w, diff)
	return nil
}

// proposeGuide is `lode review set guide`: the author's proposal for the
// current round, with the change's diff attached so the server can check every
// skim against what the author edited (WL-RULE-1320). A document review has no
// diff.
func proposeGuide(cmd *cobra.Command, idArg, file, overview string) error {
	id, err := parseID(idArg, "review")
	if err != nil {
		return err
	}
	c, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	r, _, err := c.GetReview(cmd.Context(), id)
	if err != nil {
		return err
	}
	p := model.GuideProposal{Overview: overview, Files: []model.GuideFile{}}
	if file != "" {
		b, err := resolveBody("", file, cmd.InOrStdin())
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(b), &p.Files); err != nil {
			return fmt.Errorf("%s: want a JSON array of guide files: %w", file, err)
		}
	}
	if r.IsChange() {
		if p.Diff, err = checkoutDiff(cmd.Context(), r.BaseRef, ""); err != nil {
			return fmt.Errorf("the proposal carries the change's diff: %w", err)
		}
	}
	res, raw, err := c.PutReviewGuide(cmd.Context(), id, p)
	if err != nil {
		return err
	}
	if jsonOut(cmd) {
		printRaw(cmd, raw)
		return nil
	}
	cli.ReviewGuideRender(cmd.OutOrStdout(), res.Guide)
	cli.GuideRefusalsRender(cmd.OutOrStdout(), res.Refused)
	return nil
}

// materializeGuide writes the review's guide JSON into dir, outside the
// working tree, for crit to be pointed at (WL-REQ-1776) and returns its path.
// Without focused the skims are emptied (WL-RULE-1320), the same split as
// GET .../guide?focused=.
func materializeGuide(r model.Review, focused bool, dir string) (string, error) {
	if r.Guide == nil {
		return "", fmt.Errorf("review %d has no guide", r.ID)
	}
	g := *r.Guide
	g.Files = append([]model.GuideFile(nil), g.Files...)
	if !focused {
		for i := range g.Files {
			g.Files[i].Skims = nil
		}
	}
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("lode-review-%d-round-%d.json", r.ID, r.Round))
	return path, os.WriteFile(path, b, 0o644)
}
