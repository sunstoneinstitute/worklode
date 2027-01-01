// home.go serves GET /api/v1/home (WL-REQ-346): the project cards of the
// post-login page. getHome reads the store; assembleHomeFacts and homeCards
// are plain functions over what it read, so they are tested without a
// database. Home's other half, the Morning Brief, lives in morningbrief.go.
package api

import (
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// getHome handles GET /api/v1/home, the default post-login destination. Its
// mode is one of three, which are also the bounded label values of
// worklode_web_home_renders_total:
//
//   - "open": no actor (LODE_WEB_OPEN). Every project by last activity, and
//     never a role or a signal: an anonymous viewer has no relationship to
//     claim. Membership and awaiting approvals are not even read.
//   - "actor": a signed-in actor with at least one card (a project they are
//     on, or one with approvals awaiting them), and the Morning Brief.
//   - "empty": a signed-in actor on no project with nothing awaiting them.
//
// Groups come off the request subject, which carries the actor row's stored
// Keycloak claim (see authz.go's Subject.Groups).
//
// This handler writes nothing: opening Home does not advance the actor's
// review boundary, only POST /api/v1/home/reviewed does.
func (s *server) getHome(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sub := subjectFrom(r)

	projects, err := s.st.ListProjects(ctx)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	workFacts, err := s.st.ListProjectWorkFacts(ctx, "")
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	participants, err := s.st.ListParticipants(ctx, "")
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	in := homeInputs{
		Projects:     projects,
		Facts:        map[string][]store.ProjectWorkFact{},
		Participants: map[string][]string{},
		OpenMode:     sub.ActorID == "",
	}
	for _, f := range workFacts {
		in.Facts[f.Task.Project] = append(in.Facts[f.Task.Project], f)
	}
	// ListParticipants already orders lead first within each project, so
	// appending in row order gives the lead-first crew the cards want. A
	// nameless actor falls back to its id, so no card names nobody.
	for _, p := range participants {
		name := p.DisplayName
		if name == "" {
			name = p.ActorID
		}
		in.Participants[p.ProjectID] = append(in.Participants[p.ProjectID], name)
	}

	var waitingDocs []model.WaitingDocument
	if !in.OpenMode {
		mine, err := s.st.ProjectsForActor(ctx, sub.ActorID)
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		in.Membership = make(map[string]memberFacts, len(mine))
		for _, ap := range mine {
			in.Membership[ap.Project.ID] = memberFacts{IsLead: ap.IsLead}
		}

		awaiting, err := s.waitingOnCaller(r, model.ApprovalListParams{})
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		if waitingDocs, err = s.waitingDocuments(ctx, awaiting); err != nil {
			s.mapStoreErr(w, err)
			return
		}
		in.Awaiting, in.AwaitingOther = map[string]int{}, map[string]int{}
		for _, a := range awaiting {
			if a.Project == "" {
				continue // no card to count it on
			}
			in.Awaiting[a.Project]++
			if a.Doc == nil {
				in.AwaitingOther[a.Project]++
			}
		}
	}

	out := model.HomeResponse{Mode: homeModeActor, Cards: homeCards(in), WaitingDocuments: waitingDocs}
	switch {
	case in.OpenMode:
		out.Mode = homeModeOpen
	case len(out.Cards) == 0:
		out.Mode = homeModeEmpty
	default:
		if out.Brief, err = s.morningBrief(ctx, sub, in, workFacts, out.Cards); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	s.observeHomeRender(out.Mode)
	writeJSON(w, http.StatusOK, out)
}

// homeRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var homeRouteDocs = map[string]routeDoc{
	"GET /api/v1/home": {
		summary:   "Read the caller's Home: the documents waiting for their decision, their projects and the Morning Brief",
		responses: map[int]any{http.StatusOK: model.HomeResponse{}},
	},
}

// homeInputs is everything Home's card assembly reads, already fetched.
// Membership and Awaiting are ignored entirely in open mode — the maps may
// be empty, but the projection never trusts that; it only ever reads them
// when OpenMode is false.
type homeInputs struct {
	Projects   []store.Project                    // every project, in the order to preserve
	Facts      map[string][]store.ProjectWorkFact // by project id
	Membership map[string]memberFacts             // from ProjectsForActor, actor mode only
	Awaiting   map[string]int                     // from waitingOnCaller, actor mode only
	// AwaitingOther is Awaiting without the documents, which Home lists first
	// (WL-REQ-1998).
	AwaitingOther map[string]int
	Participants  map[string][]string // display names, lead first, by project id
	OpenMode      bool
}

// memberFacts is the viewer's relationship to one project.
type memberFacts struct{ IsLead bool }

// homeCardFacts is one project's assembled facts, before tiering, ordering,
// or display-string mapping.
type homeCardFacts struct {
	Project                       store.Project
	IsMember, IsLead              bool
	Awaiting                      int
	InProgress, InReview, Blocked int
	CrewNames                     []string
	LastActivity                  time.Time
}

// assembleHomeFacts projects homeInputs onto cards-to-be.
//
// Actor mode (OpenMode false): a project gets a card if the actor is a
// member of it (present in Membership) or has approvals awaiting them on it
// (Awaiting > 0) — a card can exist for a non-member, and then it carries no
// role. A project that is neither is left off entirely; an actor on no
// projects with nothing awaiting them gets a nil/empty slice, never a
// fabricated card.
//
// Open mode (OpenMode true): every project gets a card. Membership and
// Awaiting are never consulted — even if the caller populated them, the
// projection ignores them — so IsMember, IsLead, and Awaiting are always
// false/false/0.
//
// Counts and activity come only through bucketWorkFacts and lastActivity
// (the one reader for each fact family); CrewNames is copied verbatim from
// Participants. Output preserves the input Projects order; sorting into
// tiers is the next layer's job.
func assembleHomeFacts(in homeInputs) []homeCardFacts {
	var cards []homeCardFacts

	for _, p := range in.Projects {
		var mf memberFacts
		var isMember bool
		var awaiting int

		if !in.OpenMode {
			mf, isMember = in.Membership[p.ID]
			awaiting = in.Awaiting[p.ID]

			if !isMember && awaiting <= 0 {
				continue
			}
		}

		facts := in.Facts[p.ID]
		buckets := bucketWorkFacts(facts)

		cards = append(cards, homeCardFacts{
			Project:      p,
			IsMember:     isMember,
			IsLead:       isMember && mf.IsLead,
			Awaiting:     awaiting,
			InProgress:   len(buckets.InProgress),
			InReview:     len(buckets.InReview),
			Blocked:      len(buckets.Blocked),
			CrewNames:    in.Participants[p.ID],
			LastActivity: lastActivity(facts),
		})
	}

	return cards
}

// maxCrewNames is how many of a project's Crew a card names.
const maxCrewNames = 5

// homeTier ranks a card for actor-mode sort order: 1 = approvals awaiting
// the actor, 2 = the actor leads the project, 3 = the actor is on the
// project. Open mode has no tiers; callers must not call this when
// homeInputs.OpenMode is true.
func homeTier(f homeCardFacts) int {
	switch {
	case f.Awaiting > 0:
		return 1
	case f.IsLead:
		return 2
	default:
		return 3
	}
}

// homeSignal is the card's one-line "why this card is here"; "" in open mode,
// which never calls this.
func homeSignal(f homeCardFacts) string {
	switch {
	case f.Awaiting > 0:
		return approvalsAwaitingText(f.Awaiting)
	case f.IsLead:
		return "You lead this project"
	case f.IsMember:
		return "You are on this project"
	default:
		return ""
	}
}

// approvalsAwaitingText counts the approvals awaiting the reader, on a card
// and in the Morning Brief.
func approvalsAwaitingText(n int) string {
	if n == 1 {
		return "1 approval awaiting you"
	}
	return fmt.Sprintf("%d approvals awaiting you", n)
}

// homeCards derives role and signal from assembleHomeFacts's projection and
// sorts: actor mode by (tier ascending, last activity descending, project ID
// ascending); open mode by (last activity descending, project ID ascending)
// with no tiers and every Signal and Role left "". Never nil, so the
// response's list is never null.
func homeCards(in homeInputs) []model.HomeCard {
	facts := assembleHomeFacts(in)

	sort.SliceStable(facts, func(i, j int) bool {
		if !in.OpenMode {
			if ti, tj := homeTier(facts[i]), homeTier(facts[j]); ti != tj {
				return ti < tj
			}
		}
		if !facts[i].LastActivity.Equal(facts[j].LastActivity) {
			return facts[i].LastActivity.After(facts[j].LastActivity)
		}
		return facts[i].Project.ID < facts[j].Project.ID
	})

	cards := make([]model.HomeCard, len(facts))
	for i, f := range facts {
		c := model.HomeCard{
			Project:    f.Project.ID,
			Name:       f.Project.Name,
			Key:        f.Project.Key,
			InProgress: f.InProgress,
			InReview:   f.InReview,
			Blocked:    f.Blocked,
			Crew:       append([]string{}, f.CrewNames[:min(len(f.CrewNames), maxCrewNames)]...),
			CrewMore:   max(0, len(f.CrewNames)-maxCrewNames),
		}
		if !in.OpenMode {
			c.Signal = homeSignal(f)
			switch {
			case f.IsLead:
				c.Role = "Lead"
			case f.IsMember:
				c.Role = "Member"
			}
		}
		if !f.LastActivity.IsZero() {
			c.LastActivity = &f.LastActivity
		}
		cards[i] = c
	}
	return cards
}
