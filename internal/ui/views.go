package ui

// views.go defines the presentation view types the templ components render,
// plus the small presentation helpers (chip-variant mapping, pluralization)
// they call. These types are ui's own vocabulary: internal/api maps
// internal/model values (model.CockpitProjection, ...)
// into them in render.go, so the dependency only ever points api -> ui. View
// types may embed internal/model types (ui may import model) but never
// reference api's DTOs (WL-RULE-1349).

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// PageProps carries the fields the Page shell needs on every page: the
// document title and which primary-nav destination to mark aria-current.
// ActiveGlobal drives the top bar's navigation marking: one of "ideas",
// "intake", "projects", "tasks", "knowledge" — WL-REQ-331's five
// destinations. It is left empty on project-scoped pages, whose project-local
// nav carries the current-page marker instead, and on pages that name no
// destination: Reviews and Deliveries, which kept their routes when they left
// the list. No page ever sets aria-current="page" twice, or on both navs.
type PageProps struct {
	Title        string
	ActiveGlobal string
}

// --- board (Work) ------------------------------------------------------------

// --- run board ------------------------------------------------------

// --- reviews (WL-REQ-344) -------------------------------------------------

// ApprovalRow is one awaiting-approval queue row: the entity it governs (a
// pull request, a document), the task and project it belongs to, who it is
// awaiting (when known), and how long it has waited. ID is the approvals row
// id the decide form posts to.
//
// Everything below Title/URL is optional and rendered only when set: a
// document hangs off its project with no task in between, and a row whose
// kind nothing correlates has neither. Kind, Revision and Age are
// pre-formatted for display (see FmtAge).
//
// Lane is the flow requirement this row answers (WL-REQ-344), "" for a row that
// answers no named lane. Two lanes of one revision are two rows, and the lane
// is what tells them apart on the page.
//
// Decidable is false for a row the store would refuse to decide: its approval
// names no revision, or this reader may not decide it and Refusal says why.
// The page renders that instead of the form.
type ApprovalRow struct {
	ID                int64
	Kind              string // the entity kind: "pr", "doc", "deliverable", "task"
	EntityID          string
	Title, URL        string
	Revision          string // the version under review, when the kind has one
	Lane              string
	TaskID, ProjectID string
	ProjectName       string
	RequiredActorName string
	Age               string
	Decidable         bool
	Refusal           string
	// ReturnURL is the page deciding this row should come back to, for a row
	// rendered somewhere other than the Reviews queue. Empty on the queue
	// itself, which is where the act redirects by default; it must be a path
	// on this site, and the handler refuses anything else.
	ReturnURL string
}

// --- placeholder ------------------------------------------------------------

// PlaceholderView is an honest "not built yet" page for a global or
// project-scoped destination whose governing spec section is not implemented.
// Project is nil for a global destination (Intake, Deliveries) and set for a
// project section (Crew, Deliverables, Reviews, Decisions, Documents,
// Activity), which renders the same project-local navigation and header as
// the project overview page.
type PlaceholderView struct {
	Page          PageProps
	Heading       string
	Message       string
	Project       *CockpitProject
	CanonicalURL  string
	ActiveSection string
}

// --- project cockpit --------------------------------------------------------

// CockpitProject is the project identity shown in the project-scoped sidebar.
type CockpitProject struct {
	ID   string
	Name string
	Key  string

	// HasSpecs says whether the project has at least one spec. The sidebar's
	// Progress entry is conditional on it (WL-REQ-1341, extending WL-REQ-332):
	// a project with no spec has no Progress page to link to.
	HasSpecs bool
}

// publishAction is `lode task publish` as a two-step button. Any signed-in
// viewer may press it: the route's permTaskWrite guard is the only gate.
func publishAction(project, body, label, confirm, viewer string) ProgressAction {
	a := ProgressAction{
		Route: "/projects/" + project + "/tasks/publish", Body: body,
		Label: label, Confirm: confirm,
	}
	if viewer == "" {
		a.Reason = "sign in to publish"
	}
	return a
}

// docStatusChip returns the .chip variant class for a document status, one
// distinct class per status in ns.DesignDocStatuses.
func docStatusChip(status string) string {
	switch status {
	case "accepted":
		return "ok"
	case "stale":
		return "warn"
	case "superseded":
		return "plain"
	case "withdrawn":
		return "crit"
	case "executed":
		return "declared"
	default:
		return "info"
	}
}

// --- presentation helpers ---------------------------------------------------

// stateChip returns the .chip variant class for a task state.
func stateChip(state string) string {
	switch state {
	case "blocked":
		return "crit"
	case "in_progress":
		return "info"
	case "in_review":
		return "warn"
	case "ready":
		return "ok"
	default:
		return "plain"
	}
}

// stateLabel returns the human display text for a task state.
func stateLabel(state string) string {
	switch state {
	case "in_progress":
		return "In progress"
	case "in_review":
		return "In review"
	case "ready":
		return "Ready"
	case "blocked":
		return "Blocked"
	case "completed":
		return "Completed"
	default:
		return state
	}
}

// Initials returns up to two uppercase initials for a display name. An empty
// name yields "" (a blank avatar), never a
// fabricated placeholder.
func Initials(name string) string {
	out := make([]rune, 0, 2)
	for _, field := range strings.Fields(name) {
		// Fields never yields an empty string, so there is always a first rune.
		r, _ := utf8.DecodeRuneInString(field)
		out = append(out, unicode.ToUpper(r))
		if len(out) == 2 {
			break
		}
	}
	return string(out)
}

// pluralSuffix returns "s" unless n == 1 — the inbox-count pluralization.
func pluralSuffix(n int) string {
	if n != 1 {
		return "s"
	}
	return ""
}

// --- CLI login (WL-REQ-58) ----------------------------------------------

// CLICodeView is the manual-`lode login` page: the one-time code the user
// carries back to their terminal. It holds no project data and no session —
// the page is rendered mid-login, before either exists — and deliberately
// never carries the wl_ token itself, only the short-lived code that redeems
// for one.
type CLICodeView struct {
	Title   string
	ActorID string
	Code    string
	// ExpiresIn is pre-formatted for prose ("5 minutes"), like every other
	// human-facing duration ui renders.
	ExpiresIn string
}

// --- page acts (WL-REQ-1337) -----------------------------------------------

// ProgressAction is one WL-REQ-1337 action button: the absolute path act.js
// posts to, the JSON body it sends, and the sentence the confirmation step
// shows. A non-empty Reason renders the button disabled with that reason as
// its hover text, because a hidden button reads as a missing feature.
type ProgressAction struct {
	Route   string
	Body    string
	Label   string
	Confirm string
	Reason  string
}

// ConsentView is the MCP consent page (WL-REQ-1838): who is signing in, where
// the token goes, and the pending consent's id that Allow or Deny posts back.
type ConsentView struct {
	Title       string
	ActorID     string
	Destination string
	ConsentID   string
	Action      string
}
