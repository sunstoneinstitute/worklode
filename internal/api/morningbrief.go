package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/eventbus"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/ui"
)

// morningBriefEventCap bounds one brief render.
// ponytail: flat cap, oldest-first; an actor away long enough to accrue
// more sees a truncation line and reviews forward in steps. Upgrade path:
// summarize-then-page, only if real briefs ever hit the cap.
const morningBriefEventCap = 2000

// briefEventsSince reads the events after the boundary that sub may read
// (WL-RULE-1918), in ascending id order, examining at most
// morningBriefEventCap of them. It leaves out wl:TaskTransitioned events: the
// event that caused the transition is already in the brief. through is the id of the last event examined,
// after when none was, so reviewing the brief moves the boundary past the
// events it withheld. truncated reports more events behind through.
func (s *server) briefEventsSince(ctx context.Context, sub Subject, after int64) (events []store.Event, through int64, truncated bool, err error) {
	events, _, through, err = s.visibleEventPage(ctx, sub, store.EventFilter{After: after, NotType: eventbus.TypeTaskTransitioned}, morningBriefEventCap, morningBriefEventCap)
	if err != nil {
		return nil, 0, false, err
	}
	if through == 0 {
		return events, after, false, nil
	}
	// One row is enough to say whether anything sits behind through.
	more, err := s.st.ListEvents(ctx, store.EventFilter{After: through, Limit: 1, NotType: eventbus.TypeTaskTransitioned})
	if err != nil {
		return nil, 0, false, err
	}
	return events, through, len(more) > 0, nil
}

// morningBriefTier is WL-REQ-346's ordering, from the spec's own numbered list.
// Tier 1 (decisions and exceptions needing the actor) is never assigned to
// an event: it is derived from open state in assembleMorningBrief, which is
// what makes it persist across cursor advances.
type morningBriefTier int

const (
	briefTierOutcome morningBriefTier = 2 // material outcomes and changes
	briefTierStopped morningBriefTier = 3 // runs that stopped or reached a bound
	briefTierRoutine morningBriefTier = 4 // routine successful work, collapsed
)

// morningBriefTierOf classifies one event type per the pinned table in the
// plan's Global Constraints. Unknown types are routine — the default that
// keeps a new producer from paging a human by accident.
func morningBriefTierOf(eventType string) morningBriefTier {
	switch eventType {
	case "task.stopped", "task.abandoned", "lease.expired":
		return briefTierStopped
	case "wl:DocumentSubmitted", "wl:DocumentAccepted", "task.done",
		"task.reopened", "deliverable.created", "approval.decided",
		"crew.member_added", "crew.member_removed", "issue.promoted":
		return briefTierOutcome
	default:
		return briefTierRoutine
	}
}

// morningBriefEventType is ev.Type, or for a move an automation made the type a
// person's same move is recorded as, so that both land in the same tier.
func morningBriefEventType(ev store.Event) string {
	if ev.Type != eventbus.TypeAutomationFired {
		return ev.Type
	}
	move := automatedMoveOf(ev.Payload)
	switch {
	case move.To == "merged":
		return "task.done"
	case move.To == "ready" && reopenableStates[move.From]:
		return "task.reopened"
	}
	return "task." + move.To
}

// automatedMove is the part of a wl:AutomationFired payload a reader is told.
type automatedMove struct{ Automation, From, To string }

func automatedMoveOf(payload []byte) automatedMove {
	var m map[string]any
	_ = json.Unmarshal(payload, &m)
	str := func(key string) string { v, _ := m[key].(string); return v }
	return automatedMove{Automation: str("wl:automationName"), From: str("wl:fromState"), To: str("wl:toState")}
}

// morningBriefProject attributes one event to a project: payload "project",
// else the "<KEY>-" prefix of payload "task" via keyToProject, else the
// payload's repository.full_name via repoToProject. "" means unattributed —
// the caller drops the event from the brief.
func morningBriefProject(ev store.Event, keyToProject, repoToProject map[string]string) string {
	var payload map[string]any
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return ""
	}

	if project, ok := payload["project"].(string); ok && project != "" {
		return project
	}

	if taskID, ok := payload["task"].(string); ok {
		if i := strings.IndexByte(taskID, '-'); i >= 0 {
			if project, ok := keyToProject[taskID[:i]]; ok {
				return project
			}
		}
	}

	if repository, ok := payload["repository"].(map[string]any); ok {
		if fullName, ok := repository["full_name"].(string); ok {
			if project, ok := repoToProject[fullName]; ok {
				return project
			}
		}
	}

	return ""
}

// morningBriefInputs is everything the brief derivation reads, already
// fetched. Events are ascending by id, all above Boundary, and only those the
// actor may read. Through is the last event id the fetch examined, at or
// above the last of Events; Truncated means more events follow it. Order is
// the project-id display order (the Home cards' order); Awaiting and Assigned
// are the tier-1 open state, keyed by project id, and are independent of
// Events.
type morningBriefInputs struct {
	Events        []store.Event
	Truncated     bool
	Through       int64
	Boundary      int64 // the stored cursor (0 = never reviewed)
	Order         []string
	Projects      map[string]store.Project // by id, for Name and FocusNote
	Awaiting      map[string]int           // ApprovalsAwaiting counts
	Assigned      map[string][]store.OwnedWork
	KeyToProject  map[string]string
	RepoToProject map[string]string
}

// assembleMorningBrief derives the brief. nil when there is nothing at all:
// no tier-1 state anywhere and no events past the boundary — the section
// then does not render. Groups appear in Order; a project with neither
// tier-1 state nor attributed events gets no group. Within a group: tier 1
// from Awaiting/Assigned, tiers 2 and 3 from events in id order, tier 4 as
// a count. Cutoff is the highest event id examined, shown or withheld
// (Boundary when none was); CanReview is Cutoff > Boundary.
func assembleMorningBrief(in morningBriefInputs) *ui.MorningBriefView {
	hasState := false
	for _, n := range in.Awaiting {
		if n > 0 {
			hasState = true
			break
		}
	}
	if !hasState {
		for _, work := range in.Assigned {
			if len(work) > 0 {
				hasState = true
				break
			}
		}
	}
	cutoff := max(in.Boundary, in.Through)
	if n := len(in.Events); n > 0 {
		cutoff = max(cutoff, in.Events[n-1].ID)
	}
	if !hasState && cutoff == in.Boundary {
		return nil
	}

	inOrder := make(map[string]bool, len(in.Order))
	for _, pid := range in.Order {
		inOrder[pid] = true
	}

	groups := make(map[string]*ui.MorningBriefGroup, len(in.Order))
	group := func(pid string) *ui.MorningBriefGroup {
		g, ok := groups[pid]
		if !ok {
			proj := in.Projects[pid]
			g = &ui.MorningBriefGroup{ProjectID: pid, Name: proj.Name, FocusNote: proj.FocusNote}
			groups[pid] = g
		}
		return g
	}

	for _, pid := range in.Order {
		if n := in.Awaiting[pid]; n > 0 {
			group(pid).NeedsYou = append(group(pid).NeedsYou, ui.MorningBriefItem{
				Text: morningBriefAwaitingText(n),
				Href: "/reviews",
			})
		}
		for _, w := range in.Assigned[pid] {
			group(pid).NeedsYou = append(group(pid).NeedsYou, ui.MorningBriefItem{
				Text: "Assigned to you: " + w.ID + " " + w.Title,
				Href: "/tasks/" + w.ID,
			})
		}
	}

	for _, ev := range in.Events {
		pid := morningBriefProject(ev, in.KeyToProject, in.RepoToProject)
		if pid == "" || !inOrder[pid] {
			continue
		}
		g := group(pid)
		switch morningBriefTierOf(morningBriefEventType(ev)) {
		case briefTierOutcome:
			text, href := morningBriefItemText(ev)
			g.Outcomes = append(g.Outcomes, ui.MorningBriefItem{Text: text, Href: href})
		case briefTierStopped:
			text, href := morningBriefItemText(ev)
			g.Stopped = append(g.Stopped, ui.MorningBriefItem{Text: text, Href: href})
		default:
			g.Routine++
		}
	}

	view := &ui.MorningBriefView{
		Cutoff:    cutoff,
		CanReview: cutoff > in.Boundary,
		Truncated: in.Truncated,
		Shown:     len(in.Events),
	}
	for _, pid := range in.Order {
		g, ok := groups[pid]
		if !ok {
			continue
		}
		if len(g.NeedsYou) == 0 && len(g.Outcomes) == 0 && len(g.Stopped) == 0 && g.Routine == 0 {
			continue
		}
		view.Groups = append(view.Groups, *g)
	}
	return view
}

// morningBriefAwaitingText spells the tier-1 approvals-awaiting item, using
// the exact singular/plural wording pinned by the Global Constraints (see
// homeSignal in home.go for the same spelling on the Home card).
func morningBriefAwaitingText(n int) string {
	if n == 1 {
		return "1 approval awaiting you"
	}
	return fmt.Sprintf("%d approvals awaiting you", n)
}

// morningBriefItemText renders one event as a brief line: a `task` payload
// key yields "<type>: <task id>" linking to the task; approval.decided
// links to Reviews; anything else is the bare type label with no link.
// Deliberately dumb — the acceptance bar is legibility, not payload
// archaeology.
func morningBriefItemText(ev store.Event) (text, href string) {
	var payload map[string]any
	if err := json.Unmarshal(ev.Payload, &payload); err == nil {
		if taskID, ok := payload["task"].(string); ok && taskID != "" {
			text := morningBriefEventType(ev) + ": " + taskID
			if ev.Type == eventbus.TypeAutomationFired {
				text += fmt.Sprintf(" (by the automation %q)", automatedMoveOf(ev.Payload).Automation)
			}
			return text, "/tasks/" + taskID
		}
	}
	if ev.Type == "approval.decided" {
		return ev.Type, "/reviews"
	}
	return ev.Type, ""
}

// reviewedThroughNow advances the actor's Morning Brief boundary to the
// cutoff the page displayed (WL-REQ-346's explicit "Reviewed through now" —
// the one way the boundary ever moves). Forward-only via the store's
// GREATEST upsert; clamped to the event-log horizon so a forged form value
// cannot mark unseen events reviewed.
func (s *server) reviewedThroughNow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.sameOriginForm(r) {
		s.observeBriefReview(briefReviewInvalid)
		webErr(w, http.StatusForbidden, "cross-origin form submissions are not accepted")
		return
	}
	if !parseWebForm(w, r) {
		s.observeBriefReview(briefReviewInvalid)
		return
	}

	cutoff, err := strconv.ParseInt(r.PostFormValue("cutoff"), 10, 64)
	if err != nil || cutoff <= 0 {
		s.observeBriefReview(briefReviewInvalid)
		webErr(w, http.StatusUnprocessableEntity, "cutoff must be a positive event id")
		return
	}

	horizon, err := s.st.EventLogHorizonID(ctx)
	if err != nil {
		s.webStoreErr(w, err)
		return
	}
	if cutoff > horizon {
		s.observeBriefReview(briefReviewInvalid)
		webErr(w, http.StatusUnprocessableEntity, "cutoff is beyond what has been recorded")
		return
	}

	sub := subjectFrom(r)
	advanced, err := s.st.AdvanceActorEventCursor(ctx, sub.ActorID, cutoff)
	if err != nil {
		s.webStoreErr(w, err)
		return
	}
	if advanced {
		s.observeBriefReview(briefReviewAdvanced)
	} else {
		s.observeBriefReview(briefReviewNoop)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
