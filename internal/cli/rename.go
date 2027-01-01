package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

// RenameRef calls POST /api/v1/refs/rename (WL-REQ-1945).
func (c *Client) RenameRef(ctx context.Context, in model.RefRenameInput) (model.RefRenameResult, []byte, error) {
	return doJSON[model.RefRenameResult](ctx, c, http.MethodPost, "/api/v1/refs/rename", in, "rename ref")
}

// FileRewrite is one tracked file whose citations a rename rewrote
// (WL-REQ-1948).
type FileRewrite struct {
	Path      string
	Citations int
}

// PRRewrite is one open pull request whose title or body a rename rewrote.
type PRRewrite struct {
	Repo      string
	Number    int
	Citations int
	Error     string
}

// BranchRewrite reports a rewrite of one branch's commit messages.
type BranchRewrite struct {
	Branch    string
	Commits   int    // commits whose message cited a renamed ref
	OldHead   string // the branch head before the rewrite
	NewHead   string // after; "" on a dry run
	Pushed    bool
	PushError string
}

// RefRenameRender prints what a rename did in the backbone and outside it:
// each ref it moved, each field it rewrote, and each file, pull request and
// branch the client rewrote (WL-REQ-1948). Nil slices and a nil branch are
// steps that did not run.
func RefRenameRender(w io.Writer, res model.RefRenameResult, files []FileRewrite,
	prs []PRRewrite, branch *BranchRewrite) {
	verb := "Renamed"
	if res.DryRun {
		verb = "Would rename"
	}
	for _, r := range res.Renames {
		fmt.Fprintf(w, "%s %s %s → %s\n", verb, r.Kind, r.From, r.To)
	}
	total := 0
	for _, rw := range res.Rewrites {
		total += rw.Citations
	}
	fmt.Fprintf(w, "Backbone: %d citations in %d fields\n", total, len(res.Rewrites))
	for _, rw := range res.Rewrites {
		fmt.Fprintf(w, "  %s %s  %d\n", rw.Where, rw.Field, rw.Citations)
	}
	if files != nil {
		fmt.Fprintf(w, "Files: %d\n", len(files))
		for _, f := range files {
			fmt.Fprintf(w, "  %s  %d\n", f.Path, f.Citations)
		}
	}
	if prs != nil {
		fmt.Fprintf(w, "Open pull requests: %d\n", len(prs))
		for _, p := range prs {
			fmt.Fprintf(w, "  %s#%d  %d", p.Repo, p.Number, p.Citations)
			if p.Error != "" {
				fmt.Fprintf(w, "  ERROR: %s", p.Error)
			}
			fmt.Fprintln(w)
		}
	}
	if branch != nil {
		fmt.Fprintf(w, "Branch %s: %d commit messages", branch.Branch, branch.Commits)
		switch {
		case branch.Commits == 0 || branch.NewHead == "":
		case branch.Pushed:
			fmt.Fprintf(w, ", %.12s → %.12s, pushed", branch.OldHead, branch.NewHead)
		default:
			fmt.Fprintf(w, ", %.12s → %.12s, NOT pushed: %s", branch.OldHead, branch.NewHead, branch.PushError)
		}
		fmt.Fprintln(w)
	}
}

var fullRef = regexp.MustCompile(`^([A-Z][A-Z0-9]{1,9})-(?:([A-Z]+)-)?([0-9]+)$`)

// RenamedNotice prints a one-line notice when asked, a full ref, resolved
// to a node now known by another ref: the old ref of a renamed node
// (WL-RULE-1946). Every rule infix names the same rule, so REQ against
// RULE alone is no rename.
func RenamedNotice(w io.Writer, asked, current string) {
	a, c := fullRef.FindStringSubmatch(asked), fullRef.FindStringSubmatch(current)
	if a == nil || c == nil || asked == current || (a[2] == "") != (c[2] == "") {
		return
	}
	rule := func(infix string) bool { t, _ := refkind.Lookup(infix); return t == refkind.Rule }
	if a[1] == c[1] && a[3] == c[3] && rule(a[2]) && rule(c[2]) {
		return
	}
	fmt.Fprintf(w, "%s was renamed to %s.\n", asked, current)
}
