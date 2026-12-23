// progress.go is the client and table for a project's derived progress
// (WL-REQ-1335): what each spec says, and how much of it exists. The table
// prints the same model.ProjectProgress the cockpit's Progress page draws, so
// an agent reads what a person sees. It shows no completion percentage —
// WL-REQ-339 forbids one.
package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/progress"
)

// ProjectProgress calls GET /api/v1/projects/{id}/progress.
func (c *Client) ProjectProgress(ctx context.Context, id string) (model.ProjectProgress, []byte, error) {
	return doJSON[model.ProjectProgress](ctx, c,
		http.MethodGet, "/api/v1/projects/"+url.PathEscape(id)+"/progress", nil, "progress")
}

// SpecProgress calls GET /api/v1/docs/{id}/progress (WL-REQ-1963).
func (c *Client) SpecProgress(ctx context.Context, id int64) (model.SpecProgress, []byte, error) {
	return doJSON[model.SpecProgress](ctx, c, http.MethodGet, docPath(id, "/progress"), nil, "progress")
}

// SpecProgressRender prints one spec's progress (WL-REQ-1963): a header with
// its next act and reason counts, then one line per plan in blockedBy order
// with its tasks indented under it, each with its stall reason in words.
// Tasks the reader may not see are counted under their plan, never named.
func SpecProgressRender(w io.Writer, sp model.SpecProgress) {
	fmt.Fprintf(w, "%s  %s  %s\n", sp.Ref, sp.Title, sp.Status)
	fmt.Fprintf(w, "sections: %s\n", progressStates(sp.Sections))
	fmt.Fprintf(w, "next: %s\n", sp.Next.Text)
	if len(sp.Counts) > 0 {
		fmt.Fprintln(w, stallCounts(sp.Counts))
	}
	for _, p := range sp.Plans {
		fmt.Fprintln(w)
		line := fmt.Sprintf("%s  %s  %s", p.Ref, p.Title, reasonWords(p.State))
		if len(p.BlockedBy) > 0 {
			line += "  blocked by " + strings.Join(p.BlockedBy, ", ")
		}
		fmt.Fprintln(w, line)
		for _, t := range p.Tasks {
			line := fmt.Sprintf("  %s  %s  ", t.ID, t.Title)
			switch {
			case t.Stall == "":
				line += t.Class
			case t.BlockedBy != "":
				line += "blocked by " + t.BlockedBy
			default:
				line += reasonWords(t.Stall)
			}
			if t.PR != 0 {
				line += fmt.Sprintf("  PR #%d", t.PR)
			}
			fmt.Fprintln(w, line)
		}
		if hidden := p.Landed + p.Open - len(p.Tasks); hidden > 0 {
			fmt.Fprintf(w, "  %d more task(s) you may not read\n", hidden)
		}
	}
}

// stallCounts renders counts per stall reason as WL-REQ-1962 writes them:
// "2 your turn · 1 failing · 3 idle".
func stallCounts(counts []model.ProgressSlice) string {
	var parts []string
	for _, c := range counts {
		parts = append(parts, fmt.Sprintf("%d %s", c.Count, reasonWords(c.State)))
	}
	return strings.Join(parts, " · ")
}

// reasonWords renders a stall reason or plan state as words: your_turn is
// "your turn" (WL-REQ-1962).
func reasonWords(s string) string { return strings.ReplaceAll(s, "_", " ") }

// progressGroupLabels and progressGroupHelp are WL-REQ-1335's group names and the
// one line saying why the group ranks where it does — the same words the page
// prints above each group.
var progressGroupLabels = map[string]string{
	"active": "Active", "planning": "Needs planning",
	"no_record": "No execution record", "built": "Built",
}

var progressGroupHelp = map[string]string{
	"active":    "work is claimable now",
	"planning":  "a human has to plan or accept",
	"no_record": "the record is missing, not the work",
	"built":     "nothing to do",
}

// ProgressTable prints one spec per line under its WL-REQ-1335 group header: the
// spec's reference and title, the count of its sections in each state, and
// the act that moves it next, followed by its open tasks per stall reason
// (WL-REQ-1962). An empty group is omitted rather than printed
// as a heading with nothing under it.
func ProgressTable(w io.Writer, p model.ProjectProgress) {
	printed := false
	for _, g := range p.Groups {
		if len(g.Specs) == 0 {
			continue
		}
		if printed {
			fmt.Fprintln(w)
		}
		printed = true
		fmt.Fprintf(w, "%s · %d  (%s)\n", progressGroupLabels[g.Key], len(g.Specs), progressGroupHelp[g.Key])
		tbl := newTable(
			column{header: "REF"},
			titleColumn("TITLE"),
			column{header: "STATES"},
			titleColumn("NEXT"),
		)
		for _, s := range g.Specs {
			next := s.Next.Text
			if len(s.Counts) > 0 {
				next += " · " + stallCounts(s.Counts)
			}
			tbl.add(s.Ref, s.Title, progressStates(s.Sections), next)
		}
		tbl.flush(w)
	}
	if !printed {
		fmt.Fprintf(w, "no specs in %s\n", p.Project)
	}
}

// progressStates renders a spec's section counts by state, in the WL-REQ-1336 bar
// order, omitting a state the spec has none of. Sections in "bound" are not
// owed (WL-REQ-1335) and so are not counted — the same rule the page's strip draws
// by.
func progressStates(sections []model.ProgressSection) string {
	counts := make(map[string]int, len(progress.BarOrder))
	for _, sec := range sections {
		counts[sec.State]++
	}
	var parts []string
	for _, state := range progress.BarOrder {
		if n := counts[state]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", reasonWords(state), n))
		}
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " · ")
}
