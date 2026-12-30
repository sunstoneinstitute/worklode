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
