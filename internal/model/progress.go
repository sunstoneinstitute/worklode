package model

import "time"

// ProjectProgress is WL-REQ-1335 derived for one project: what each spec
// says, and how much of it exists. Nothing here is stored; a reader
// recomputes it per request.
type ProjectProgress struct {
	Project string          `json:"project"`
	Rally   *RallyBand      `json:"rally,omitempty"` // the active rally, if any (WL-REQ-1336)
	Draft   *RallyBand      `json:"draft,omitempty"` // the draft rally the footer offers, if any (WL-REQ-1784)
	Counts  ProgressCounts  `json:"counts"`
	Bar     []ProgressSlice `json:"bar"`    // requirements by state, in state order
	Groups  []ProgressGroup `json:"groups"` // WL-REQ-1335 order: active, planning, no_record, built
	// EventCursor is the newest event this answer is sure to include. A
	// reader who follows GET /api/v1/projects/{id}/progress/events from here
	// (?after=) misses nothing recorded since.
	EventCursor int64 `json:"event_cursor"`
}

// ProgressSummary is the part of ProjectProgress outside the spec rows
// (WL-REQ-1787): the rally band, the draft rally, the group sizes and the
// bar. The page refreshes it on every frame.
type ProgressSummary struct {
	Rally  *RallyBand      `json:"rally,omitempty"`
	Draft  *RallyBand      `json:"draft,omitempty"`
	Counts ProgressCounts  `json:"counts"`
	Bar    []ProgressSlice `json:"bar"`
}

// ProgressOffer is one act the Progress page offers on a spec, a plan or the
// draft rally (WL-REQ-1783): accept, plan, rally, review, confirm or discard.
// Reason says why the reader may not take it, "" when they may. The page draws
// a refused act disabled with its reason, never hidden (WL-REQ-1337).
type ProgressOffer struct {
	Act    string `json:"act"`
	Reason string `json:"reason,omitempty"`
	// Link is where the reader sees to Reason: in few words what is in the
	// way, and its page. Nil when there is no such page.
	Link *SentencePart `json:"link,omitempty"`
	// Version and SHA256 are on an accept the reader may take: the document's
	// version and the hash of the text the accept puts into force, which the page
	// sends back as AcceptDocInput (WL-REQ-1925).
	Version int    `json:"version,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

// RallyBand is one rally reduced to what a fixed-height bar can show. The
// active rally fills WL-REQ-1336's band, where Landed is the number that moves;
// the draft rally fills WL-REQ-1784's footer, where Specs is — "Rally: N tasks
// from M specs". Each reads the field the other leaves at zero.
type RallyBand struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Members int    `json:"members"`
	Landed  int    `json:"landed"`
	// Specs is how many specs the members come from: the distinct specs of
	// their plans, plus the specs they are directly about. Zero on the band.
	Specs int `json:"specs,omitempty"`
	// Acts are Confirm and Discard, on the draft rally only (WL-REQ-1784).
	Acts []ProgressOffer `json:"acts,omitempty"`
}

type ProgressCounts struct {
	Active   int `json:"active"`
	Planning int `json:"planning"`
	NoRecord int `json:"no_record"`
	Built    int `json:"built"`
}

type ProgressSlice struct {
	State string `json:"state"`
	Count int    `json:"count"`
}

// ProjectProgressParams is the query string of GET /api/v1/projects/{id}/progress.
type ProjectProgressParams struct {
	// By is what the rows are: "spec", the default, or "userstory"
	// (WL-REQ-1844).
	By string `query:"by,omitempty"`
}

// ProgressBySpec and ProgressByUserStory are the values of
// ProjectProgressParams.By.
const (
	ProgressBySpec      = "spec"
	ProgressByUserStory = "userstory"
)

// ProgressGroup is the rows in one group: Specs, or UserStories when the read
// was by user story.
type ProgressGroup struct {
	Key         string              `json:"key"` // active | planning | no_record | built, then no_requirements by spec and no_user_story by user story
	Specs       []ProgressSpec      `json:"specs"`
	UserStories []ProgressUserStory `json:"user_stories,omitempty"`
}

// ProgressUserStory is one user story's row (WL-REQ-1844), read like a spec's.
type ProgressUserStory struct {
	// Ref is the user story's own. The row for the requirements that no user
	// story has carries none.
	Ref      string            `json:"ref,omitempty"`
	Title    string            `json:"title"`
	Group    string            `json:"group"`
	Next     ProgressAct       `json:"next"`
	Sections []ProgressSection `json:"sections"` // its requirements, by number
	Plans    []ProgressPlan    `json:"plans"`
	Counts   []ProgressSlice   `json:"counts"` // as ProgressSpec.Counts
	URL      string            `json:"url,omitempty"`
}

type ProgressSpec struct {
	Doc     int64     `json:"doc"`
	Ref     string    `json:"ref"`
	Title   string    `json:"title"`
	Updated time.Time `json:"updated_at"`
	// Status and Owner are the document's own, not derived: WL-REQ-1783's
	// Accept button is offered on a draft spec and enabled only for its
	// owner.
	Status string `json:"status"`
	Owner  string `json:"owner,omitempty"`
	// PlanningTask is the open design task about this spec (WL-RULE-179's
	// planning task), when one exists. The row shows it as a link instead of
	// WL-REQ-1783's Plan button, which mints exactly that task.
	PlanningTask string            `json:"planning_task,omitempty"`
	Group        string            `json:"group"`
	Next         ProgressAct       `json:"next"`
	Sections     []ProgressSection `json:"sections"`
	// UnplannedSections is how many sections a spec has that arranges no rule
	// yet: with no requirement to list, this is what Plan is offered for.
	UnplannedSections int            `json:"unplanned_sections,omitempty"`
	Plans             []ProgressPlan `json:"plans"`
	// Counts are the open tasks of the covering plans per stall reason, in
	// WL-REQ-1962's order. Unlike SpecProgress.Counts, it holds tasks only.
	Counts []ProgressSlice `json:"counts"`
	// URL is the spec's own page.
	URL string `json:"url,omitempty"`
	// Acts are the row's acts for the reader, in the order the row draws them.
	Acts []ProgressOffer `json:"acts,omitempty"`
}

// SpecProgress is one spec's progress for the subject reading it
// (WL-REQ-1963): GET /api/v1/docs/{id}/progress and `lode doc progress <spec>`.
// Plans come in blockedBy order and tasks in plan order. Tasks the subject
// may not read are left out of Plans but kept in every count (WL-RULE-1918).
type SpecProgress struct {
	Doc      int64             `json:"doc"`
	Ref      string            `json:"ref"`
	Title    string            `json:"title"`
	Status   string            `json:"status"`
	Next     ProgressAct       `json:"next"`
	Sections []ProgressSection `json:"sections"`
	Plans    []ProgressPlan    `json:"plans"`
	// Counts are the open tasks per stall reason, plus the spec's accept and
	// unplanned items, in WL-REQ-1962's order. A reason with none is left out.
	Counts []ProgressSlice `json:"counts"`
}

// ProgressAct is WL-REQ-1335's next act: Kind names the state that decides it
// and Text is the rendered line, plans never shortened.
type ProgressAct struct {
	Kind  string   `json:"kind"`
	Text  string   `json:"text"`
	Plans []string `json:"plans,omitempty"`
}

// ProgressSection is one requirement and how far its plans are, at the section
// that arranges it. A section that arranges anything else is not listed.
type ProgressSection struct {
	Anchor  string   `json:"anchor"` // "" on a user story's row
	Heading string   `json:"heading"`
	Rule    string   `json:"rule,omitempty"` // the requirement's ref
	URL     string   `json:"url,omitempty"`  // the requirement's own page
	Depth   int      `json:"depth"`
	State   string   `json:"state"` // built | in_progress | not_started | no_record | draft | unplanned
	Plans   []string `json:"plans"` // refs of covering plans
}

type ProgressPlan struct {
	Doc      int64    `json:"doc"`
	Ref      string   `json:"ref"`
	Title    string   `json:"title"`
	Status   string   `json:"status"` // draft | accepted | superseded
	Owner    string   `json:"owner,omitempty"`
	State    string   `json:"state"` // draft | built | in_progress | not_started | no_record
	Requires []string `json:"requires"`
	// BlockedBy are the refs of the unfinished plans this plan is blockedBy
	// (WL-REQ-1962).
	BlockedBy []string       `json:"blocked_by,omitempty"`
	Tasks     []ProgressTask `json:"tasks"`
	Landed    int            `json:"landed"`
	Open      int            `json:"open"` // active plus unstarted
	// URL is the plan's own page, Acts the line's acts for the reader.
	URL  string          `json:"url,omitempty"`
	Acts []ProgressOffer `json:"acts,omitempty"`
}

type ProgressTask struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	State    string `json:"state"`
	Class    string `json:"class"`    // landed | active | unstarted (WL-REQ-1335)
	Position string `json:"position"` // WL-REQ-1782's ladder, one line
	// Stall is the task's stall reason for the reading subject (WL-REQ-1962),
	// "" when landed.
	Stall string `json:"stall,omitempty"`
	// BlockedBy is the open task blocking it, set only when Stall is blocked.
	BlockedBy string `json:"blocked_by,omitempty"`
	// Turn says what awaits the subject when Stall is your_turn: approval or
	// decision, approval when both do (WL-REQ-1935, WL-REQ-1964).
	Turn string `json:"turn,omitempty"`
	// LeaseHolder is the actor holding a live lease on the task, "" when
	// none (WL-REQ-1934).
	LeaseHolder string `json:"lease_holder,omitempty"`
	// PR is the number of the task's open pull request, 0 when it has none.
	PR int64 `json:"pr,omitempty"`
	// PRURL is that pull request's URL, "" when it has none (WL-REQ-1964).
	PRURL string `json:"pr_url,omitempty"`
	// Merge is the open pull request WL-REQ-1785's button acts on, nil when
	// the task has none.
	Merge *ProgressMerge `json:"merge,omitempty"`
}

// ProgressMerge is what the Progress page needs to offer WL-REQ-1785's act on a
// task's open pull request: which PR it is, whether its base branch runs a
// merge queue (WL-REQ-1340, so the button says "Queue for merge" rather than
// "Merge"), and the reason the act cannot be taken now. An empty Reason
// means the button is live.
type ProgressMerge struct {
	Repo   string `json:"repo"`
	Number int64  `json:"number"`
	Queue  bool   `json:"queue"`
	Reason string `json:"reason,omitempty"`
}

// ProgressAcceptInput is the body POST /api/v1/projects/{id}/progress/accept takes
// (WL-REQ-1783): the document to accept, and the version and text the page
// showed it at. The acting actor is the session's, never the body's
// (WL-REQ-1338 rule 6), and the write gate refuses a body that names one.
type ProgressAcceptInput struct {
	Doc int64 `json:"doc"`
	AcceptDocInput
}

// ProgressAcceptResponse is the reply to POST /api/v1/projects/{id}/progress/accept
// (WL-REQ-1783): the document that was accepted, the status it now
// carries, and how many tasks the acceptance minted (WL-REQ-172 — zero for a
// spec or ADR). The page applies none of it; it re-reads the row from the
// backbone (WL-REQ-1337).
type ProgressAcceptResponse struct {
	Doc    int64  `json:"doc"`
	Status string `json:"status"`
	Minted int    `json:"minted"`
}

// ProgressPlanInput is the body POST /api/v1/projects/{id}/progress/plan takes
// (WL-REQ-1783): the spec to mint a planning task for. Like every other
// act on this page, the acting actor is the session's (WL-REQ-1338 rule 6).
type ProgressPlanInput struct {
	Doc int64 `json:"doc"`
}

// ProgressPlanResponse is the reply to POST /api/v1/projects/{id}/progress/plan: the
// planning task about the spec. Existing is true when an open one was already
// there and nothing was minted — repeating the request returns the same task
// rather than a second one (WL-REQ-1338 rule 7).
type ProgressPlanResponse struct {
	Task     string `json:"task"`
	Existing bool   `json:"existing"`
}

// ProgressRallyAddInput is the body POST /api/v1/projects/{id}/progress/rally/add
// takes (WL-REQ-1783): the spec whose remaining work joins the draft
// rally. The acting actor is the session's (WL-REQ-1338 rule 6).
type ProgressRallyAddInput struct {
	Doc int64 `json:"doc"`
}

// ProgressRallyAddResponse is the reply to one add: the draft rally, how many
// members this call was the first to add, and what the footer now says.
// Added is 0 with a 200 when the spec had nothing outstanding (WL-REQ-1784).
type ProgressRallyAddResponse struct {
	Rally   string `json:"rally"`
	Added   int    `json:"added"`
	Members int    `json:"members"`
	Specs   int    `json:"specs"`
}

// ProgressRallyResponse is the reply to Confirm Rally and to Discard: the
// rally that moved and the state it now holds ("ready" or "abandoned").
type ProgressRallyResponse struct {
	Rally string `json:"rally"`
	State string `json:"state"`
}

// ProgressRallyConflict is the 409 Confirm Rally answers when the project
// already has an active rally: the reason the footer shows, and the rally
// that holds the slot, so the page can name it without a second read.
type ProgressRallyConflict struct {
	Error  string `json:"error"`
	Active string `json:"active"`
}

// ProgressMergeInput is the body POST /api/v1/projects/{id}/progress/merge takes
// (WL-REQ-1783): the task whose pull request to act on, and the PR
// itself. Both are named so the route can refuse a page whose facts have
// gone stale — a PR that no longer carries the task is a 409, not a merge.
// The acting actor is the session's (WL-REQ-1338 rule 6).
type ProgressMergeInput struct {
	Task string     `json:"task"`
	PR   ProgressPR `json:"pr"`
}

// ProgressPR names one pull request by repository and number.
type ProgressPR struct {
	Repo   string `json:"repo"`
	Number int64  `json:"number"`
}

// ProgressMergeResponse is the reply to one merge act: which operation the
// branch's rules called for ("enqueue" or "merge"), and whether the PR is
// now in a merge queue. The page applies neither — the position line changes
// on the stream event that follows (WL-REQ-1785).
type ProgressMergeResponse struct {
	Op     string `json:"op"`
	Queued bool   `json:"queued"`
}

// ProgressEventsParams is the query string of
// GET /api/v1/projects/{id}/progress/events.
type ProgressEventsParams struct {
	// After is the exclusive cursor to follow from: absent means the current
	// head. A reader passes ProjectProgress.EventCursor. The browser's
	// Last-Event-ID on a reconnect wins over it.
	After int64 `query:"after,omitempty"`
}

// ProgressEventFrame is the data: payload of GET /api/v1/projects/{id}/progress/events
// (WL-REQ-1339): what one backbone event moved, reduced to the fields
// the page redraws on. Event is the event's own type, e.g. "task.transition";
// Task is empty when the touch is about a plan or spec rather than a task, in
// which case Plan or Specs carries the touch instead. No field is omitted:
// the page reads a fixed shape, so an absent task is "" and an absent rally
// is null, never a missing key.
type ProgressEventFrame struct {
	Event string     `json:"event"`
	Task  string     `json:"task"`
	State string     `json:"state"`
	Plan  int64      `json:"plan"`
	Specs []int64    `json:"specs"`
	Rally *RallyBand `json:"rally"`
	At    time.Time  `json:"at"`
}
