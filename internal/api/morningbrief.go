// morningbrief.go assembles the Morning Brief GET /api/v1/home carries
// (WL-REQ-1768) and serves POST /api/v1/home/reviewed, the one act that moves
// its boundary.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// morningBrief reads and assembles the signed-in actor's brief: what needs
// them, then what happened since their last review, with routine work
// collapsed to a count. in and facts are what getHome already read; cards
// fixes the order of the projects. It writes nothing.
func (s *server) morningBrief(ctx context.Context, sub Subject, in homeInputs, facts []store.ProjectWorkFact, cards []model.HomeCard) (*model.MorningBrief, error) {
	boundary, err := s.st.ActorEventCursor(ctx, sub.ActorID)
	if err != nil {
		return nil, err
	}
	events, through, truncated, err := s.briefEventsSince(ctx, sub, boundary)
	if err != nil {
		return nil, err
	}

	projectIDs := make([]string, len(in.Projects))
	keyToProject := make(map[string]string, len(in.Projects))
	projectsByID := make(map[string]store.Project, len(in.Projects))
	for i, p := range in.Projects {
		projectIDs[i] = p.ID
		keyToProject[p.Key] = p.ID
		projectsByID[p.ID] = p
	}
	repos, err := s.st.ListReposForProjects(ctx, projectIDs)
	if err != nil {
		return nil, err
	}
	repoToProject := make(map[string]string, len(repos))
	for pid, rs := range repos {
		for _, rm := range rs {
			repoToProject[rm.Repo] = pid
		}
	}

	assigned := map[string][]store.OwnedWork{}
	for id := range in.Membership { // bounded by the actor's project count
		work, err := s.st.OpenWorkOwnedBy(ctx, id, sub.ActorID)
		if err != nil {
			return nil, err
		}
		if len(work) > 0 {
			assigned[id] = work
		}
	}

	order := make([]string, len(cards))
	for i, c := range cards {
		order[i] = c.Project
	}
	tasks := make(map[string]model.Task, len(facts))
	for _, f := range facts {
		tasks[f.Task.ID] = f.Task
	}

	brief := assembleMorningBrief(morningBriefInputs{
		Events:        events,
		Truncated:     truncated,
		Through:       through,
		Boundary:      boundary,
		Order:         order,
		Projects:      projectsByID,
		Tasks:         tasks,
		Awaiting:      in.Awaiting,
		Assigned:      assigned,
		KeyToProject:  keyToProject,
		RepoToProject: repoToProject,
	})

	outcome := morningBriefRenderRendered
	switch {
	case brief == nil || len(brief.Groups) == 0:
		outcome = morningBriefRenderEmpty
	case truncated:
		outcome = morningBriefRenderTruncated
	}
	s.observeMorningBriefRender(outcome)
	return brief, nil
}

// morningBriefEventCap bounds one brief render.
// ponytail: flat cap, oldest-first; an actor away long enough to accrue
// more sees a truncation line and reviews forward in steps. Upgrade path:
// summarize-then-page, only if real briefs ever hit the cap.
const morningBriefEventCap = 2000

// briefEventsSince reads the events after the boundary that sub may read
// (WL-RULE-1918), in ascending id order, examining at most
// morningBriefEventCap of them. through is the id of the last event examined,
// after when none was, so reviewing the brief moves the boundary past the
// events it withheld. truncated reports more events behind through.
func (s *server) briefEventsSince(ctx context.Context, sub Subject, after int64) (events []store.Event, through int64, truncated bool, err error) {
	events, _, through, err = s.visibleEventPage(ctx, sub, store.EventFilter{After: after}, morningBriefEventCap, morningBriefEventCap)
	if err != nil {
		return nil, 0, false, err
	}
	if through == 0 {
		return events, after, false, nil
	}
	// One row is enough to say whether anything sits behind through.
	more, err := s.st.ListEvents(ctx, store.EventFilter{After: through, Limit: 1})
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

// briefEvents names the event types the brief lists one by one, each with its
// tier and the words a person reads. Every other type is routine — the
// default that keeps a new producer from paging a human by accident.
var briefEvents = map[string]struct {
	tier  morningBriefTier
	label string
}{
	"task.stopped":   {briefTierStopped, "Task stopped"},
	"task.abandoned": {briefTierStopped, "Task abandoned"},
	"lease.expired":  {briefTierStopped, "Lease expired"},

	"wl:DocumentSubmitted": {briefTierOutcome, "Document submitted for review"},
	"wl:DocumentAccepted":  {briefTierOutcome, "Document accepted"},
	"task.done":            {briefTierOutcome, "Task done"},
	"task.reopened":        {briefTierOutcome, "Task reopened"},
	"deliverable.created":  {briefTierOutcome, "Deliverable added"},
	"approval.decided":     {briefTierOutcome, "Approval decided"},
	"crew.member_added":    {briefTierOutcome, "Crew member added"},
	"crew.member_removed":  {briefTierOutcome, "Crew member removed"},
	"issue.promoted":       {briefTierOutcome, "Issue made into a task"},
}

// morningBriefTierOf classifies one event type.
func morningBriefTierOf(eventType string) morningBriefTier {
	if e, ok := briefEvents[eventType]; ok {
		return e.tier
	}
	return briefTierRoutine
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
	Projects      map[string]store.Project // by id, for Name, Key and FocusNote
	Tasks         map[string]model.Task    // every live task by id, to name and link one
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
func assembleMorningBrief(in morningBriefInputs) *model.MorningBrief {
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

	groups := make(map[string]*model.MorningBriefGroup, len(in.Order))
	group := func(pid string) *model.MorningBriefGroup {
		g, ok := groups[pid]
		if !ok {
			proj := in.Projects[pid]
			g = &model.MorningBriefGroup{
				Project: pid, Name: proj.Name, FocusNote: proj.FocusNote,
				NeedsYou: []model.MorningBriefItem{}, Outcomes: []model.MorningBriefItem{}, Stopped: []model.MorningBriefItem{},
			}
			groups[pid] = g
		}
		return g
	}

	for _, pid := range in.Order {
		if n := in.Awaiting[pid]; n > 0 {
			group(pid).NeedsYou = append(group(pid).NeedsYou, model.MorningBriefItem{
				Text: approvalsAwaitingText(n),
				Href: "/reviews",
			})
		}
		for _, w := range in.Assigned[pid] {
			href := in.taskHref(w.ID)
			if w.Kind == "review" {
				href = pullRequestURL(w.ID)
			}
			group(pid).NeedsYou = append(group(pid).NeedsYou, model.MorningBriefItem{
				Text: strings.TrimSpace("Assigned to you: " + w.ID + " " + w.Title),
				Href: href,
			})
		}
	}

	for _, ev := range in.Events {
		pid := morningBriefProject(ev, in.KeyToProject, in.RepoToProject)
		if pid == "" || !inOrder[pid] {
			continue
		}
		g := group(pid)
		switch morningBriefTierOf(ev.Type) {
		case briefTierOutcome:
			g.Outcomes = append(g.Outcomes, in.eventItem(ev))
		case briefTierStopped:
			g.Stopped = append(g.Stopped, in.eventItem(ev))
		default:
			g.Routine++
		}
	}

	view := &model.MorningBrief{
		Cutoff:    cutoff,
		CanReview: cutoff > in.Boundary,
		Truncated: in.Truncated,
		Shown:     len(in.Events),
		Groups:    []model.MorningBriefGroup{},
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

// taskHref is the page of task id: its canonical URL, or /tasks/{id} for a
// task no longer listed, which the server resolves or answers 404
// (WL-RULE-1306).
func (in morningBriefInputs) taskHref(id string) string {
	t, ok := in.Tasks[id]
	if !ok {
		return "/tasks/" + id
	}
	return taskHref(&t, in.Projects[t.Project].Key)
}

// eventItem is one event as a brief line: what happened, and the task it
// happened to when the payload names one. approval.decided links to Reviews;
// anything else has no page. Deliberately dumb — the acceptance bar is
// legibility, not payload archaeology.
func (in morningBriefInputs) eventItem(ev store.Event) model.MorningBriefItem {
	it := model.MorningBriefItem{Text: briefEvents[ev.Type].label}
	var payload map[string]any
	if err := json.Unmarshal(ev.Payload, &payload); err == nil {
		if id, ok := payload["task"].(string); ok && id != "" {
			it.Text = strings.TrimSpace(it.Text + ": " + id + " " + string(in.Tasks[id].Title))
			it.Href = in.taskHref(id)
			return it
		}
	}
	if ev.Type == "approval.decided" {
		it.Href = "/reviews"
	}
	return it
}

// reviewedThroughNow handles POST /api/v1/home/reviewed: it advances the
// actor's Morning Brief boundary to the cutoff the page displayed
// (WL-REQ-1768's explicit "Reviewed through now", the one way the boundary
// ever moves). The route is session-only (WL-REQ-1771). Forward-only via the
// store's GREATEST upsert; clamped to the event-log horizon so a forged value
// cannot mark unseen events reviewed.
func (s *server) reviewedThroughNow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var in model.BriefReviewedInput
	if err := readJSON(w, r, &in); err != nil {
		s.observeBriefReview(briefReviewInvalid)
		writeBodyErr(w, err)
		return
	}
	if in.Cutoff <= 0 {
		s.observeBriefReview(briefReviewInvalid)
		writeErr(w, http.StatusUnprocessableEntity, "cutoff must be a positive event id")
		return
	}

	horizon, err := s.st.EventLogHorizonID(ctx)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if in.Cutoff > horizon {
		s.observeBriefReview(briefReviewInvalid)
		writeErr(w, http.StatusUnprocessableEntity, "cutoff is beyond what has been recorded")
		return
	}

	advanced, err := s.st.AdvanceActorEventCursor(ctx, actorIDFrom(r), in.Cutoff)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if advanced {
		s.observeBriefReview(briefReviewAdvanced)
	} else {
		s.observeBriefReview(briefReviewNoop)
	}
	w.WriteHeader(http.StatusNoContent)
}

// morningbriefRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var morningbriefRouteDocs = map[string]routeDoc{
	"POST /api/v1/home/reviewed": {
		summary:   "Mark the caller's Morning Brief reviewed up to the cutoff they read",
		request:   model.BriefReviewedInput{},
		responses: map[int]any{http.StatusNoContent: nil},
	},
}
