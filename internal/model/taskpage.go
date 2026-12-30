package model

import "time"

// TaskPage is GET /api/v1/tasks/{id}/page: a task's detail plus everything
// else its page in the web app shows (WL-REQ-1755), in one consistent answer.
// The words a row shows are the server's, so every reader derives them once.
type TaskPage struct {
	TaskDetail
	// Path is the task's page (WL-RULE-1306). EditPath is its edit form, ""
	// for a task whose id does not carry its project's key.
	Path     string `json:"path"`
	EditPath string `json:"edit_path,omitempty"`
	// TextSHA256 is the hash of the title and the body, which publishing the
	// task sends back (TaskPublishInput).
	TextSHA256 string `json:"text_sha256"`
	// DisplayState is the state to show: "blocked" for a ready task that
	// something holds, else the stored state (DisplayState).
	DisplayState string `json:"display_state"`
	// MilestoneTitle names the milestone the task is attached to.
	MilestoneTitle string `json:"milestone_title,omitempty"`
	// Plan is the plan the task came from, About the document it is about.
	Plan  *DocRef `json:"plan,omitempty"`
	About *DocRef `json:"about,omitempty"`
	// InformedByType is the type of the event Task.InformedBy names.
	InformedByType string `json:"informed_by_type,omitempty"`
	// PullRequests are all of the task's, open ones first.
	PullRequests []TaskPullRequest `json:"pull_requests"`
	// Prerequisites is the open work still holding the task, omitted when
	// nothing does.
	Prerequisites *TaskPrerequisites `json:"prerequisites,omitempty"`
	// Relations are the task's edges to other tasks as a person reads them,
	// one entry per relation in display order, those with no task included.
	Relations []TaskRelation `json:"relations"`
	// Timeline is oldest first.
	Timeline []TimelineRow `json:"timeline"`
	// Cost is the task's accounted usage, its children's included. Omitted
	// when no session has been recorded.
	Cost *TaskCost `json:"cost,omitempty"`
	// HasActivity says the page shows the Activity card (WL-REQ-1237): the task
	// has rows to read or a running session, or ClickHouse could not say.
	HasActivity bool `json:"has_activity"`
}

// TaskRelation is one way a task is joined to others, named from the task's
// side: "Blocked by" lists what the task waits for. Key is a stable name for
// the relation (blocked_by, blocks, parent, children, ...).
type TaskRelation struct {
	Key   string     `json:"key"`
	Label string     `json:"label"`
	Tasks []TaskLink `json:"tasks"`
}

// TaskLink is a task named by another: enough to say what the id stands for.
// State is the display state. Kinds are the dependency kinds of a blocking
// pair ("build", "spec"), which can be joined by several.
type TaskLink struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	State   string   `json:"state"`
	Deleted bool     `json:"deleted,omitempty"`
	Kinds   []string `json:"kinds,omitempty"`
}

// TaskPullRequest is one pull request linked to a task. Label is
// "#<number>", prefixed with the repo's name when the task has pull requests
// in more than one repo. CI is the roll-up of the head commit's runs
// (running | failed | passed), "" when none is recorded; it and Queued are
// set only on an open pull request.
type TaskPullRequest struct {
	Label    string     `json:"label"`
	Repo     string     `json:"repo"`
	Number   int64      `json:"number"`
	Title    string     `json:"title"`
	URL      string     `json:"url,omitempty"`
	State    string     `json:"state"`
	CI       string     `json:"ci,omitempty"`
	Queued   bool       `json:"queued,omitempty"`
	MergedAt *time.Time `json:"merged_at,omitempty"`
}

// TimelineRow is one row of a task's timeline as a person reads it: a type
// label and a one-line summary of the TimelineEntry behind it.
type TimelineRow struct {
	At      time.Time `json:"at"`
	Type    string    `json:"type"`
	Label   string    `json:"label"`
	Summary string    `json:"summary"`
	// Detail is the whole summary, set only when Summary was cut short.
	Detail string `json:"detail,omitempty"`
	// URL is the entry's own page at its source, http or https only.
	URL string `json:"url,omitempty"`
}

// TaskPrerequisites is every open task a task transitively depends on: the
// task at the top and each level below the one that needs it, plus the plans
// ordered before its own plan (WL-REQ-1755). It is derived from BlockerTree.
type TaskPrerequisites struct {
	// Remaining counts distinct open prerequisite tasks; Direct counts the
	// ones the task depends on with no task in between.
	Remaining int `json:"remaining"`
	Direct    int `json:"direct"`
	// Candidates is the dependency frontier: unmerged prerequisites with no open
	// prerequisite that blocks them. A plan gate or a lease can still hold one,
	// so a reader never calls them claimable.
	Candidates []string `json:"candidates,omitempty"`
	// MergeHeldBy names the tasks the target has an unsatisfied deployDependsOn
	// edge to. They hold its merge and never block it (WL-REQ-1901).
	MergeHeldBy []string `json:"merge_held_by,omitempty"`
	// Cycle names the tasks on a dependsOn loop. Empty when acyclic.
	Cycle []string `json:"cycle,omitempty"`
	Plans []DocRef `json:"plans,omitempty"`
	// Levels and Below describe everything under the target, as a node's
	// fields do for that node.
	Levels int `json:"levels"`
	Below  int `json:"below"`
	// Tree is the target's direct prerequisites. Each task is drawn in full
	// once, at its shallowest position; every later occurrence is a Ref.
	// Hidden counts tasks left out of the tree once the card cap is reached;
	// List still carries every one of them.
	Tree   []PrerequisiteNode `json:"tree,omitempty"`
	Hidden int                `json:"hidden,omitempty"`
	// List is every prerequisite, nearest first, with full titles: the
	// accessible equivalent of the tree.
	List []PrerequisiteNode `json:"list,omitempty"`
}

// PrerequisiteNode is one task in the tree. A full node carries Levels (how
// many levels sit beneath it), Below (how many distinct open tasks those
// levels hold) and its Children, the next level down. A Ref is a later
// occurrence of a task drawn in full elsewhere: it points at that card and
// has no children. Cycle marks a Ref whose edge closes a loop, and a listed
// task that sits on one. NeededBy is the tasks that depend on it directly, each
// with its edge's kinds. Kinds is those of the edge that puts the node here
// ("build, spec"), empty when only plan ordering does.
type PrerequisiteNode struct {
	ID       string             `json:"id"`
	Title    string             `json:"title,omitempty"`
	State    string             `json:"state,omitempty"`
	Kinds    string             `json:"kinds,omitempty"`
	Ref      bool               `json:"ref,omitempty"`
	Cycle    bool               `json:"cycle,omitempty"`
	Levels   int                `json:"levels,omitempty"`
	Below    int                `json:"below,omitempty"`
	Children []PrerequisiteNode `json:"children,omitempty"`
	NeededBy []string           `json:"needed_by,omitempty"`
}
