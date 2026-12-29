// taskblockers.go is the client and view for the transitive blocker tree:
// what is holding a task, what is holding those, down to the tasks nothing
// holds — the ones worth claiming.
package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// BlockerTree calls GET /api/v1/tasks/{id}/blockers.
func (c *Client) BlockerTree(ctx context.Context, id string) (model.BlockerTree, []byte, error) {
	return doJSON[model.BlockerTree](ctx, c,
		http.MethodGet, "/api/v1/tasks/"+url.PathEscape(id)+"/blockers", nil, "blocker tree")
}

// BlockerForest calls GET /api/v1/blockers?project=<id>: one tree per blocked
// or merge-held task in scope. An empty project spans every project.
func (c *Client) BlockerForest(ctx context.Context, project string) (model.BlockerForest, []byte, error) {
	return doJSON[model.BlockerForest](ctx, c,
		http.MethodGet, withParams("/api/v1/blockers", model.BlockersParams{Project: project}), nil, "blocker forest")
}

// BlockerForestRender prints one BlockerTreeRender block per tree, blank-line
// separated, or a single line when nothing in scope is blocked or held.
func BlockerForestRender(w io.Writer, f model.BlockerForest) {
	if len(f.Trees) == 0 {
		fmt.Fprintln(w, "nothing is blocked")
		return
	}
	for i, t := range f.Trees {
		if i > 0 {
			fmt.Fprintln(w)
		}
		BlockerTreeRender(w, t)
	}
}

// BlockerTreeRender prints the blockers as an indented tree, deepest chains
// intact, and the blocking plans under it. The server returns a flat slice
// with each node's Via and Depth, so the nesting is rebuilt here rather than
// asked for per level.
//
// A node the server marked Cycle is printed and not expanded: its blockers
// are the ones already above it on the same branch. A blocker joined by two
// edges has a line each and is expanded under the last. A deployDependsOn edge
// is marked as holding the merge, and when the root has no other edge the heading
// says so. Its plans, if any, are what block it (WL-REQ-1901).
func BlockerTreeRender(w io.Writer, t model.BlockerTree) {
	if len(t.Blockers) == 0 && len(t.BlockingPlans) == 0 {
		fmt.Fprintf(w, "nothing is blocking %s\n", t.Root)
		return
	}
	blocked := slices.ContainsFunc(t.Blockers, func(n model.BlockerNode) bool {
		return n.Via == t.Root && n.Kind != "deployDependsOn"
	})
	plansHeading := "and by plans:"
	switch {
	case len(t.Blockers) == 0:
	case blocked:
		fmt.Fprintf(w, "%s is blocked by:\n", t.Root)
	case len(t.BlockingPlans) > 0:
		fmt.Fprintf(w, "the merge of %s is held by:\n", t.Root)
		plansHeading = "and it is blocked by plans:"
	default:
		fmt.Fprintf(w, "%s is not blocked, but its merge is held by:\n", t.Root)
	}

	children := map[string][]model.BlockerNode{}
	for _, n := range t.Blockers {
		children[n.Via] = append(children[n.Via], n)
	}
	var walk func(via string, indent int)
	walk = func(via string, indent int) {
		nodes := children[via]
		for i, n := range nodes {
			mark := ""
			if n.Kind == "deployDependsOn" {
				mark = ", holds the merge"
			}
			if n.Cycle {
				mark += "  (cycle)"
			}
			fmt.Fprintf(w, "%s%s  %s  (%s)%s%s\n",
				strings.Repeat("  ", indent+1), n.ID, n.Title, n.State, edgeWords(n.Kind, n.Source), mark)
			if again := i+1 < len(nodes) && nodes[i+1].ID == n.ID; !again && !n.Cycle {
				walk(n.ID, indent+1)
			}
		}
	}
	walk(t.Root, 0)

	if len(t.BlockingPlans) > 0 {
		fmt.Fprintln(w, plansHeading)
		for _, p := range t.BlockingPlans {
			fmt.Fprintf(w, "  %s  %s  (%s)\n", cmp.Or(p.Ref, p.Slug), p.Title, p.Status)
		}
	}
}
