// inbox.go serves the cross-project inbox (WL-REQ-347): what is
// waiting on the signed-in actor, in the six buckets WL-REQ-1769 fixes the order of.
// The derivation is pure — everything it reads is fetched by the caller and
// handed in — so the bucket rules and the WL-REQ-1769 ordering are testable without
// a database.
//
// Unrelated to inbox_mirror.go, which is WL-SPEC-80's GitHub issue and
// pull-request triage import. They share a word and nothing else.
package api

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// getInbox handles GET /api/v1/inbox (WL-REQ-347): what is waiting on the
// signed-in actor across every project they belong to. With no actor
// (LODE_WEB_OPEN) it answers no buckets without reading anything.
func (s *server) getInbox(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actorID := actorIDFrom(r)
	if actorID == "" {
		s.observeInboxRender(inboxRenderEmpty)
		writeJSON(w, http.StatusOK, model.InboxResponse{Buckets: []model.InboxBucket{}})
		return
	}

	actor, err := s.st.GetActor(ctx, actorID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	mine, err := s.st.ProjectsForActor(ctx, actorID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	projects, err := s.st.ListProjects(ctx)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	reviews, err := s.st.ListInboxReviews(ctx)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	changes, err := s.st.ListInboxChangeReviews(ctx, actorID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	facts, err := s.st.ListProjectWorkFacts(ctx, "")
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	sentBack, err := s.st.ListIdeasSentBack(ctx)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	keys := make(map[string]string, len(projects))
	for _, p := range projects {
		keys[p.ID] = p.Key
	}
	membership := make(map[string]bool, len(mine))
	led := make(map[string]bool, len(mine))
	for _, ap := range mine {
		membership[ap.Project.ID] = true
		if ap.IsLead {
			led[ap.Project.ID] = true
		}
	}

	buckets := assembleInbox(inboxInputs{
		ActorID: actorID, ActorLogin: actor.GitHubUsername, Groups: actor.Groups, SentBack: sentBack,
		Reviews: reviews, Changes: changes, Facts: facts, Membership: membership, Led: led, Keys: keys,
		Now: s.st.Now(),
	})
	outcome := inboxRenderRendered
	if len(buckets) == 0 {
		outcome = inboxRenderEmpty
	}
	s.observeInboxRender(outcome)
	writeJSON(w, http.StatusOK, model.InboxResponse{Buckets: buckets})
}

// getInboxIndicator handles GET /api/v1/inbox/indicator, what the header's
// bell reads on every page (WL-REQ-333): an existence check that stops at the
// first item, never the ranked inbox query.
func (s *server) getInboxIndicator(w http.ResponseWriter, r *http.Request) {
	var out model.InboxIndicator
	if actorID := actorIDFrom(r); actorID != "" {
		has, err := s.st.HasInboxItems(r.Context(), actorID)
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		out.HasItems = has
	}
	writeJSON(w, http.StatusOK, out)
}

// inboxRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var inboxRouteDocs = map[string]routeDoc{
	"GET /api/v1/inbox": {
		summary:   "List what is waiting on the caller, ranked",
		responses: map[int]any{http.StatusOK: model.InboxResponse{}},
	},
	"GET /api/v1/inbox/indicator": {
		summary:   "Say whether anything is waiting on the caller",
		responses: map[int]any{http.StatusOK: model.InboxIndicator{}},
	},
}

// inboxInputs is everything the inbox derivation reads, already fetched.
// Reviews are every open pr-kind approval org-wide with its project, PR
// title/URL, and author login; Facts are the all-projects work facts — fed
// whole so det-v1 resolves blocked-by chains across project boundaries
// (WL-REQ-1769) — and Membership/Led come from ProjectsForActor.
type inboxInputs struct {
	ActorID    string
	ActorLogin string // the actor's GitHub login, "" when none stored
	Reviews    []store.InboxReview
	Changes    []store.InboxChangeReview // open change reviews assigned to or owned by the actor
	Facts      []store.ProjectWorkFact
	Groups     []string             // the actor's login groups
	SentBack   []store.IdeaSentBack // ideas that wait for the role that sent them back
	Membership map[string]bool      // project id -> member
	Led        map[string]bool      // project id -> is_lead
	Keys       map[string]string    // project id -> key, for a task's canonical URL
	Now        time.Time
}

// activeTaskStates are the states WL-REQ-347 calls in-progress work. It matches
// store.HasInboxItems' state filter, which answers WL-REQ-333's indicator over the
// same six buckets.
var activeTaskStates = map[string]bool{"ready": true, "in_progress": true, "in_review": true}

// assembleInbox derives WL-REQ-347's six buckets in order. Work buckets rank by
// rankConcernRoots over the full facts slice, filtered to membership
// afterwards — never before (WL-REQ-1769). Only buckets that hold something are
// returned: an empty, non-nil slice when nothing waits.
func assembleInbox(in inboxInputs) []model.InboxBucket {
	reviews := slices.Clone(in.Reviews)
	slices.SortFunc(reviews, func(a, b store.InboxReview) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ApprovalID, b.ApprovalID)
	})

	type dated struct {
		at   time.Time
		item model.InboxItem
	}
	var assignedD, ownedD []dated
	var unassignedLed []model.InboxItem
	for _, r := range reviews {
		item := reviewItem(r)
		switch {
		case r.RequiredActor != nil && *r.RequiredActor == in.ActorID:
			assignedD = append(assignedD, dated{r.CreatedAt, item})
		case r.RequiredActor == nil && in.Led[r.Project]:
			unassignedLed = append(unassignedLed, item)
		case authored(r.AuthorLogin, in.ActorLogin) && r.RequiredActor != nil:
			// WL-REQ-347: owned means the actor's own pull request with somebody
			// else deciding. The first case already took a review required
			// of the actor themselves.
			ownedD = append(ownedD, dated{r.CreatedAt, item})
		}
	}
	// Change reviews join the same buckets, oldest open first (WL-REQ-1778).
	hrefs := make(map[string]string, len(in.Facts))
	for _, f := range in.Facts {
		hrefs[f.Task.ID] = taskHref(&f.Task, in.Keys[f.Task.Project])
	}
	for _, c := range in.Changes {
		href := cmp.Or(hrefs[c.Task], "/tasks/"+c.Task)
		d := dated{c.OpenedAt, model.InboxItem{Text: c.Title, Href: href, Ref: c.Task, Project: c.Project, Since: c.OpenedAt}}
		if c.Assigned {
			assignedD = append(assignedD, d)
		} else {
			ownedD = append(ownedD, d)
		}
	}
	items := func(ds []dated) []model.InboxItem {
		slices.SortStableFunc(ds, func(a, b dated) int { return a.at.Compare(b.at) })
		var out []model.InboxItem
		for _, d := range ds {
			out = append(out, d.item)
		}
		return out
	}
	assignedReviews, ownedReviews := items(assignedD), items(ownedD)

	pos := concernPositions(in.Facts, in.Membership, in.Now)
	// An idea that was sent back waits for the role that did so, and not for the
	// person who adopted it (WL-REQ-1609).
	sentBack := make(map[string]store.IdeaSentBack, len(in.SentBack))
	for _, i := range in.SentBack {
		sentBack[i.Task] = i
		hrefs[i.Task] = "/ideas/" + i.Idea + "/intake"
	}
	var assignedWork, ownedWork, nearWork []store.ProjectWorkFact
	for _, f := range in.Facts {
		if !activeTaskStates[f.Task.State] {
			continue
		}
		idea, back := sentBack[f.Task.ID]
		switch {
		case back && slices.Contains(in.Groups, idea.Role), !back && f.Task.Assignee == in.ActorID:
			assignedWork = append(assignedWork, f)
		case f.Task.CreatedBy == in.ActorID:
			ownedWork = append(ownedWork, f)
		case in.Membership[f.Task.Project]:
			nearWork = append(nearWork, f)
		}
	}

	buckets := []model.InboxBucket{}
	add := func(label string, items []model.InboxItem) {
		if len(items) > 0 {
			buckets = append(buckets, model.InboxBucket{Label: label, Items: items})
		}
	}
	add("Reviews assigned to you", assignedReviews)
	add("Unassigned reviews in projects you lead", unassignedLed)
	add("Reviews you own", ownedReviews)
	add("Work assigned to you", workItems(assignedWork, pos, hrefs))
	add("Work you own", workItems(ownedWork, pos, hrefs))
	add("Other in-progress work", workItems(nearWork, pos, hrefs))
	return buckets
}

// authored reports whether a pull request's GitHub login is the actor's.
// Empty never matches empty: an actor with no stored login owns nothing, and
// a pull request with no recorded author is owned by nobody (WL-REQ-347).
func authored(prAuthor, actorLogin string) bool {
	return prAuthor != "" && actorLogin != "" && strings.EqualFold(prAuthor, actorLogin)
}

// concernPositions maps each ready-and-blocked task to the position of the
// root-cause concern holding it, per WL-REQ-1769: det-v1 scores the whole
// all-projects fact set, and only then are concerns dropped when nothing they
// hold sits in a project the actor belongs to. A task held by two roots takes
// the better position. Tasks no concern holds are absent.
func concernPositions(facts []store.ProjectWorkFact, membership map[string]bool, now time.Time) map[string]int {
	out := map[string]int{}
	rank := 0
	roots, _ := rankConcernRoots(facts, now)
	for _, r := range roots {
		member := false
		for _, h := range r.root.held {
			if membership[h.Task.Project] {
				member = true
				break
			}
		}
		if !member {
			continue
		}
		for id := range r.root.held {
			if _, seen := out[id]; !seen {
				out[id] = rank
			}
		}
		rank++
	}
	return out
}

// workItems is a work bucket in WL-REQ-1769's order: by the position of the
// root-cause concern holding the task, then the tasks no concern holds — a
// deterministic tail by priority rank then id, since det-v1 only ranks
// blocked roots.
func workItems(facts []store.ProjectWorkFact, pos map[string]int, hrefs map[string]string) []model.InboxItem {
	slices.SortFunc(facts, func(a, b store.ProjectWorkFact) int {
		pa, hasA := pos[a.Task.ID]
		pb, hasB := pos[b.Task.ID]
		if hasA != hasB {
			if hasA {
				return -1
			}
			return 1
		}
		if hasA {
			if c := cmp.Compare(pa, pb); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(priorityRank(a.Task.Priority), priorityRank(b.Task.Priority)); c != 0 {
			return c
		}
		return cmp.Compare(a.Task.ID, b.Task.ID)
	})
	out := make([]model.InboxItem, 0, len(facts))
	for _, f := range facts {
		out = append(out, model.InboxItem{
			Text:    f.Task.ID + " " + string(f.Task.Title),
			Href:    hrefs[f.Task.ID],
			Project: f.Task.Project,
			Since:   f.Task.CreatedAt,
		})
	}
	return out
}

func reviewItem(r store.InboxReview) model.InboxItem {
	item := model.InboxItem{
		Text:    cmp.Or(r.Title, r.EntityID),
		Href:    cmp.Or(r.URL, pullRequestURL(r.EntityID)),
		Project: r.Project,
		Since:   r.CreatedAt,
	}
	if r.Title != "" {
		item.Ref = r.EntityID
	}
	return item
}
