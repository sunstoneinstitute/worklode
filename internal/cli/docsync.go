package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// DocsBehind calls GET /api/v1/projects/{id}/docs/sync: the project's specs that
// show a rule at an older version than its newest accepted one.
func (c *Client) DocsBehind(ctx context.Context, project string) (model.DocSync, []byte, error) {
	return doJSON[model.DocSync](ctx, c, http.MethodGet, docSyncPath(project), nil, "doc sync")
}

// SyncDocs calls POST /api/v1/projects/{id}/docs/sync: move those specs.
func (c *Client) SyncDocs(ctx context.Context, project string) (model.DocSync, []byte, error) {
	return doJSON[model.DocSync](ctx, c, http.MethodPost, docSyncPath(project), nil, "doc sync")
}

func docSyncPath(project string) string {
	return "/api/v1/projects/" + url.PathEscape(project) + "/docs/sync"
}

// DocSyncRender prints `lode doc sync`: one row per rule that a spec shows at an
// older version, or after --apply one row per spec that moved.
func DocSyncRender(w io.Writer, d model.DocSync) {
	n := len(d.Specs)
	specs := fmt.Sprintf("%d specs", n)
	if n == 1 {
		specs = "1 spec"
	}
	switch {
	case d.Closed:
		fmt.Fprintf(w, "Project %s is closed. Its specs keep the text they had.\n", d.Project)
	case n == 0:
		fmt.Fprintf(w, "Nothing to move: every spec of %s shows the newest accepted text of its rules.\n", d.Project)
	case d.Applied:
		fmt.Fprintf(w, "Moved %s of %s to the newest accepted text of the rules. A draft gets no new version.\n", specs, d.Project)
		tbl := newTable(column{header: "SPEC"}, column{header: "STATUS"}, column{header: "OLD"}, column{header: "NEW"}, column{header: "RULES"})
		for _, sp := range d.Specs {
			rules := make([]string, len(sp.Rules))
			for i, r := range sp.Rules {
				rules[i] = fmt.Sprintf("%s v%d", r.Rule, r.Accepted)
			}
			tbl.add(sp.Ref, sp.Status, strconv.Itoa(sp.Version), strconv.Itoa(sp.NewVersion), strings.Join(rules, ", "))
		}
		tbl.flush(w)
	default:
		fmt.Fprintf(w, "Older rule text than the newest accepted one in %s of %s. Nothing has moved yet: --apply does it.\n", specs, d.Project)
		tbl := newTable(column{header: "SPEC"}, column{header: "STATUS"}, column{header: "SECTION"}, column{header: "RULE"},
			column{header: "RULE STATUS"}, column{header: "SHOWN"}, column{header: "ACCEPTED"})
		for _, sp := range d.Specs {
			for _, r := range sp.Rules {
				tbl.add(sp.Ref, sp.Status, dash(r.Section), r.Rule, r.Status, strconv.Itoa(r.Shown), strconv.Itoa(r.Accepted))
			}
		}
		tbl.flush(w)
	}
}
