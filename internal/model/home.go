package model

import "time"

// HomeResponse is the response body of GET /api/v1/home (WL-REQ-346). Mode is
// "actor" (a signed-in actor with at least one card), "empty" (a signed-in
// actor on no project with nothing awaiting them) or "open" (nobody signed
// in: every project, no role and no signal).
type HomeResponse struct {
	Mode  string     `json:"mode"`
	Cards []HomeCard `json:"cards"`
	// WaitingDocuments wait for the caller's decision (WL-REQ-1998), absent when
	// none does. The brief does not repeat them.
	WaitingDocuments []WaitingDocument `json:"waiting_documents,omitempty"`
	// Brief is the Morning Brief (WL-REQ-1768), absent when there is nothing
	// to report and outside mode "actor".
	Brief *MorningBrief `json:"brief,omitempty"`
}

// HomeCard is one project on Home, in the order the page shows them.
type HomeCard struct {
	Project string `json:"project"`
	Name    string `json:"name"`
	Key     string `json:"key"`
	Role    string `json:"role"`   // "Lead", "Member" or "" (no role here)
	Signal  string `json:"signal"` // why the card is here, "" in mode "open"

	InProgress int `json:"in_progress"`
	InReview   int `json:"in_review"`
	Blocked    int `json:"blocked"`

	Crew     []string `json:"crew"`      // display names, lead first, at most five
	CrewMore int      `json:"crew_more"` // how many more the project has

	LastActivity *time.Time `json:"last_activity,omitempty"` // absent with no tasks yet
}

// MorningBrief is the brief a person reads on Home (WL-REQ-1768), not a
// task's Brief. Cutoff is the newest event it covers, the value
// "Reviewed through now" sends back; CanReview is false when that would move
// nothing. CutoffAt is when that event was recorded: what came after it is in
// the next brief. It is absent when CanReview is false.
type MorningBrief struct {
	Cutoff    int64               `json:"cutoff"`
	CutoffAt  *time.Time          `json:"cutoff_at,omitempty"`
	CanReview bool                `json:"can_review"`
	Truncated bool                `json:"truncated"` // more events follow Cutoff
	Shown     int                 `json:"shown"`     // events read, for the truncation line
	Groups    []MorningBriefGroup `json:"groups"`
}

// MorningBriefGroup is one project's part of the brief, in WL-REQ-1768's order.
type MorningBriefGroup struct {
	Project   string             `json:"project"`
	Name      string             `json:"name"`
	FocusNote string             `json:"focus_note"`
	NeedsYou  []MorningBriefItem `json:"needs_you"` // decisions and exceptions, from open state
	Outcomes  []MorningBriefKind `json:"outcomes"`
	Stopped   []MorningBriefKind `json:"stopped"`
	Routine   int                `json:"routine"` // routine work, a count only
}

// MorningBriefKind is everything of one kind that happened in the project
// since the boundary, one line on the page however often it repeated. Entries,
// never empty and oldest first, say who did what in the words the project's
// Activity page uses. Label counts them ("9 added to the crew"); a single entry
// needs none.
type MorningBriefKind struct {
	Label   string                 `json:"label,omitempty"`
	Entries []ProjectActivityEntry `json:"entries"`
}

// MorningBriefItem is one thing that needs the person. Href "" is a line with
// no page.
type MorningBriefItem struct {
	Text string `json:"text"`
	Href string `json:"href"`
}

// BriefReviewedInput is the request body of POST /api/v1/home/reviewed:
// the Cutoff of the brief the person read.
type BriefReviewedInput struct {
	Cutoff int64 `json:"cutoff"`
}
