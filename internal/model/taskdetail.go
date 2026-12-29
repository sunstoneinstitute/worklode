package model

// TaskEdgeOut and TaskEdgeIn are the two halves of a TaskDetail's edge list.
// Source is who wrote the edge: manual, plan or derived (WL-REQ-1901).
type TaskEdgeOut struct {
	To     string `json:"to"`
	Type   string `json:"type"`
	Source string `json:"source"`
}

type TaskEdgeIn struct {
	From   string `json:"from"`
	Type   string `json:"type"`
	Source string `json:"source"`
}

// TaskParent is the one-hop-up projection of a task's parent: enough to
// render a breadcrumb without a second request.
type TaskParent struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	State string `json:"state"`
}

// TaskProgress is the derived child roll-up, closed of total direct
// children. Computed on read, never stored.
type TaskProgress struct {
	Closed int `json:"closed"`
	Total  int `json:"total"`
}

// TaskHierarchy is the spec-004 hierarchy block on a task detail. Parent is
// null for a root task; Progress is zeroed for a task with no children.
type TaskHierarchy struct {
	Parent   *TaskParent  `json:"parent"`
	Progress TaskProgress `json:"progress"`
}

// TaskTreeNode is one container, its derived progress, and its direct
// children — the unit `lode task tree` renders. Children carries every live
// child whatever its state, so Progress and the listed children always count
// the same set.
type TaskTreeNode struct {
	Parent   Task         `json:"parent"`
	Progress TaskProgress `json:"progress"`
	Children []Task       `json:"children"`
}

// TaskTreeResponse is the wire form of GET /api/v1/tasks?tree=true: the whole
// hierarchy in one response, so a client never fetches children per parent.
type TaskTreeResponse struct {
	Nodes []TaskTreeNode `json:"nodes"`
}

// TaskDetail is the wire form of GET /api/v1/tasks/{id}: a Task plus its
// blocked status, edges, hierarchy, and (when active) lease. AgentSessions is
// populated only alongside Lease — the sessions recorded against it — so a
// `lode task show` never needs a second request to explain who is holding a
// task and what they're running.
type TaskDetail struct {
	Task
	InlineRefs
	BlocksBody
	Blocked bool `json:"blocked"`
	Edges   struct {
		Out []TaskEdgeOut `json:"out"`
		In  []TaskEdgeIn  `json:"in"`
	} `json:"edges"`
	// DeployWarnings names the tasks this one was deployed ahead of, against its
	// deployDependsOn edges (WL-REQ-1901), omitted when none.
	DeployWarnings []DeployWarning `json:"deploy_warnings,omitempty"`
	Lease          *Lease          `json:"lease,omitempty"`
	AgentSessions  []AgentSession  `json:"agent_sessions,omitempty"`
	Hierarchy      TaskHierarchy   `json:"hierarchy"`
	// Reviewers is the task's reviewer roster in assignment order
	// (WL-REQ-1322), omitted when empty.
	Reviewers []string `json:"reviewers,omitempty"`
	// Review is the task's open change review, omitted when none.
	Review *Review `json:"review,omitempty"`
	// Blobs are the task's images and attachments (WL-REQ-228). Attached
	// blobs appear nowhere in the body markdown, so a reader that only
	// renders Body would never learn they exist.
	Blobs []TaskBlob `json:"blobs,omitempty"`
	// Decisions are the questions posed on the task, in authored order
	// (WL-REQ-176). Any kind may carry them.
	Decisions []Decision `json:"decisions,omitempty"`
	// GovernedBy is the task's governing rules (S2), omitted when none.
	GovernedBy []TaskGovernance `json:"governed_by,omitempty"`
	// Generated is the live documents the task wrote (WL-REQ-177), each with
	// the review tasks minted for it, so a design task links to its plan and
	// to whoever is reviewing it (WL-927).
	Generated []TaskGeneratedDoc `json:"generated,omitempty"`
	// FieldAccess names the fields the caller may not change (WL-REQ-1890).
	FieldAccess FieldAccess `json:"field_access,omitempty"`
}

// DeployWarning says a task is deployed in Environment while the task ID, which
// has to be deployed there first, is not (WL-REQ-1901).
type DeployWarning struct {
	Environment string `json:"environment"`
	ID          string `json:"id"`
	Title       string `json:"title"`
	State       string `json:"state"`
}

// TaskGeneratedDoc is one document a task wrote (docs.generated_by_task) and
// the review tasks doc-lifecycle minted about it (tasks.about_doc,
// kind review, WL-RULE-179). Reviews is always an array.
type TaskGeneratedDoc struct {
	DocRef
	Reviews []Task `json:"reviews"`
}

// TaskListDetail is one row of GET /api/v1/tasks?detail=true: the base task
// plus the two field groups a list consumer cannot cheaply reconstruct. It is
// not TaskDetail: hierarchy is derivable from the childOf edges below, and
// lease is per-task ephemeral state that a cached list would misreport. Both
// stay on GET /api/v1/tasks/{id}.
type TaskListDetail struct {
	Task
	Blocked bool `json:"blocked"`
	Edges   struct {
		Out []TaskEdgeOut `json:"out"`
		In  []TaskEdgeIn  `json:"in"`
	} `json:"edges"`
}

// TaskListDetailResponse is the response body of GET
// /api/v1/tasks?detail=true.
type TaskListDetailResponse struct {
	Tasks []TaskListDetail `json:"tasks"`
}

// DecomposeResponse is the wire form of POST /api/v1/tasks/{id}/decompose:
// the parent, keeping its id and kind, and the children it now tracks.
type DecomposeResponse struct {
	Parent   Task   `json:"parent"`
	Children []Task `json:"children"`
}
