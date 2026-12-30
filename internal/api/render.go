// render.go maps internal/model values (model.CockpitProjection,
// timeline entries, ...) into the presentation view
// types internal/ui's templ components render. This is the one-way seam that
// keeps the dependency pointing api -> ui: ui never sees an api type, api
// never imports ui's templates' internals. The web page handlers in web.go
// build a ui view through these funcs and call ui.<Page>(view).Render.
package api

import (
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/ui"
)

// approvalRows maps queue rows for whichever page renders them: the Reviews
// queue, or one document's own review panel.
func approvalRows(rows []store.AwaitingApproval, now time.Time) []ui.ApprovalRow {
	out := make([]ui.ApprovalRow, 0, len(rows))
	for _, a := range rows {
		row := ui.ApprovalRow{
			ID:          a.ID,
			Kind:        a.EntityKind,
			EntityID:    a.EntityID,
			Title:       a.Title,
			URL:         a.URL,
			Lane:        a.Lane,
			TaskID:      a.Task,
			ProjectID:   a.Project,
			ProjectName: a.ProjectName,
			Age:         ui.FmtAge(a.CreatedAt, now),
			Decidable:   a.SubjectRevision != "",
		}
		if row.Decidable && a.Decide != nil && !a.Decide.Allowed && a.Decide.Reason != errSignInToAct {
			row.Decidable, row.Refusal = false, a.Decide.Reason
		}
		if a.EntityKind != "pr" {
			row.Revision = a.SubjectRevision
		}
		if a.RequiredActorName != nil {
			row.RequiredActorName = *a.RequiredActorName
		}
		out = append(out, row)
	}
	return out
}

// placeholderGlobalView builds the honest placeholder for a global
// destination (no project sidebar).
func placeholderGlobalView(destination, heading, message string) ui.PlaceholderView {
	return ui.PlaceholderView{
		Page:    ui.PageProps{Title: "worklode: " + heading, ActiveGlobal: destination},
		Heading: heading,
		Message: message,
	}
}

// placeholderProjectView builds the honest placeholder for a not-yet-built
// project section, carrying the project identity and active section so the
// page renders the same sidebar as the overview page.
func placeholderProjectView(c *model.CockpitProjection, heading, message, section string) ui.PlaceholderView {
	proj := cockpitProject(c.Project)
	return ui.PlaceholderView{
		Page:          ui.PageProps{Title: "worklode: " + c.Project.Name + ": " + heading},
		Heading:       heading,
		Message:       message,
		Project:       &proj,
		CanonicalURL:  c.CanonicalURL,
		ActiveSection: section,
	}
}

// docWebRef is a document's direct cockpit reference: the cross-corpus
// shorthand, which every kind now carries (WL-REQ-122).
func docWebRef(d model.Doc, projectKey string) string {
	return projectKey + "-" + strings.ToUpper(d.Kind) + "-" + strconv.Itoa(d.Number)
}

// cockpitProject maps the project identity shown in the project sidebar.
func cockpitProject(p model.CockpitProject) ui.CockpitProject {
	return ui.CockpitProject{ID: p.ID, Name: p.Name, Key: p.Key}
}
