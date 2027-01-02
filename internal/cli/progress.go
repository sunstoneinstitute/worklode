// progress.go is the client and table for a project's derived progress
// (WL-REQ-1335): what each spec says, and how much of it exists. The table
// prints the same model.ProjectProgress the cockpit's Progress page draws, so
// an agent reads what a person sees. It shows no completion percentage —
// WL-REQ-339 forbids one.
package cli

import (
	"cmp"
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
func (c *Client) ProjectProgress(ctx context.Context, id string, params model.ProjectProgressParams) (model.ProjectProgress, []byte, error) {
	return doJSON[model.ProjectProgress](ctx, c,
		http.MethodGet, withParams("/api/v1/projects/"+url.PathEscape(id)+"/progress", params), nil, "progress")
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
	fmt.Fprintf(w, "requirements: %s\n", progressStates(sp.Sections))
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
	progress.NoRequirements: "No requirements",
	progress.NoUserStory:    "No user story",
}

var progressGroupHelp = map[string]string{
	"active":    "work is claimable now",
	"planning":  "a human has to plan or accept",
	"no_record": "the record is missing, not the work",
	"built":     "nothing to do",

	progress.NoRequirements: "no requirement to count",
	progress.NoUserStory:    "requirements no user story asks for",
}

// ProgressTable prints one spec, or one user story when p was read by user
// story, per line under its WL-REQ-1335 group header: its reference and title, the count of its requirements in each state, and
// the act that moves it next, followed by its open tasks per stall reason
// (WL-REQ-1962). An empty group is omitted rather than printed
// as a heading with nothing under it.
func ProgressTable(w io.Writer, p model.ProjectProgress) {
	printed := false
	for _, g := range p.Groups {
		rows := len(g.Specs) + len(g.UserStories)
		if rows == 0 {
			continue
		}
		if printed {
			fmt.Fprintln(w)
		}
		printed = true
		label := progressGroupLabels[g.Key]
		if g.Key != progress.NoUserStory {
			label += fmt.Sprintf(" · %d", rows)
		}
		fmt.Fprintf(w, "%s  (%s)\n", label, progressGroupHelp[g.Key])
		tbl := newTable(
			column{header: "REF"},
			titleColumn("TITLE"),
			column{header: "STATES"},
			titleColumn("NEXT"),
		)
		add := func(ref, title string, sections []model.ProgressSection, act model.ProgressAct, counts []model.ProgressSlice) {
			next := act.Text
			if len(counts) > 0 {
				next += " · " + stallCounts(counts)
			}
			tbl.add(cmp.Or(ref, "-"), title, progressStates(sections), next)
		}
		for _, s := range g.Specs {
			add(s.Ref, s.Title, s.Sections, s.Next, s.Counts)
		}
		for _, us := range g.UserStories {
			add(us.Ref, us.Title, us.Sections, us.Next, us.Counts)
		}
		tbl.flush(w)
	}
	if !printed {
		noun := "specs"
		if n := len(p.Groups); n > 0 && p.Groups[n-1].Key == progress.NoUserStory {
			noun = "user stories or requirements"
		}
		fmt.Fprintf(w, "no %s in %s\n", noun, p.Project)
	}
}

// progressStates renders a spec's requirement counts by state, in the
// WL-REQ-1336 bar order, omitting a state the spec has none of.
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
