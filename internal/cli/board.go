package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Board makes the reads the SPA project page (/projects/{id}) makes — the
// project summary, the task list with the page's default state filter, and
// the crew roster that names their actors — and returns them together, so
// `lode board` lists the same tasks in the same order as the page.
func (c *Client) Board(ctx context.Context, project string) (model.Board, error) {
	summary, _, err := c.ProjectSummary(ctx, project)
	if err != nil {
		return model.Board{}, err
	}
	tasks, _, err := c.ListTasks(ctx, model.TaskListParams{Project: project, States: model.OpenTaskStates})
	if err != nil {
		return model.Board{}, err
	}
	crew, _, err := c.ListInstanceCrew(ctx)
	if err != nil {
		return model.Board{}, err
	}
	return model.Board{Project: project, Summary: summary, Tasks: tasks.Tasks, Crew: crew}, nil
}

// BoardRender prints the project page as text: the summary card (past due,
// awaiting review, each crew member's workload), then the task table in the
// server's order, which is the page's order until someone sorts a column.
func BoardRender(w io.Writer, b model.Board) {
	names := make(map[string]string, len(b.Crew))
	for _, m := range b.Crew {
		if m.DisplayName != "" {
			names[m.Actor] = m.DisplayName
		}
	}
	name := func(actor string) string {
		if actor == "" {
			return "-"
		}
		if n, ok := names[actor]; ok {
			return n
		}
		return actorName(actor)
	}

	fmt.Fprintf(w, "== %s ==\n", b.Project)
	summaryItems(w, "PAST DUE", b.Summary.PastDue)
	summaryItems(w, "AWAITING REVIEW", b.Summary.AwaitingReview)

	if len(b.Summary.Workloads) > 0 {
		fmt.Fprintf(w, "\nCREW\n")
		tbl := newTable(
			holderColumn("NAME"),
			column{header: "AVAILABILITY"},
			column{header: "DONE"},
			column{header: "PAST DUE"},
			column{header: "UPCOMING"},
			column{header: "AWAITING REVIEW"},
		)
		for _, wl := range b.Summary.Workloads {
			tbl.add(name(wl.Actor), wl.Availability, fmt.Sprintf("%d/%d", wl.Done, wl.Total),
				itemIDs(wl.PastDue), itemIDs(wl.Upcoming), itemIDs(wl.AwaitingReview))
		}
		tbl.flush(w)
	}

	fmt.Fprintf(w, "\nTASKS\n")
	if len(b.Tasks) == 0 {
		fmt.Fprintln(w, "(none)")
		return
	}
	tbl := newTable(
		column{header: "ID"},
		titleColumn("TITLE"),
		holderColumn("ASSIGNEE"),
		column{header: "DUE"},
		column{header: "STATE"},
		column{header: "PRIORITY"},
	)
	for _, t := range b.Tasks {
		tbl.add(t.ID, string(t.Title), name(t.Assignee), dash(t.Due), t.State, t.Priority)
	}
	tbl.flush(w)
}

// summaryItems prints one of the summary card's lists, or nothing when it is
// empty.
func summaryItems(w io.Writer, label string, items []model.SummaryItem) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", label)
	tbl := newTable(column{header: "ID"}, titleColumn("LABEL"), column{header: "DUE"})
	for _, it := range items {
		tbl.add(it.ID, it.Label, dash(it.Due))
	}
	tbl.flush(w)
}

func itemIDs(items []model.SummaryItem) string {
	if len(items) == 0 {
		return "-"
	}
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	return strings.Join(ids, ", ")
}

// actorName shortens an actor id for a table cell when the crew roster has no
// display name for it. Ids are Keycloak preferred_username values, so in a
// realm that logs users in by email they arrive as "stig@sunstoneinstitute.ai"
// and the domain is noise. Anything that is not email-shaped is left alone.
func actorName(actorID string) string {
	if local, _, ok := strings.Cut(actorID, "@"); ok && local != "" {
		return local
	}
	return actorID
}
