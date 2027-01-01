package model

// ApprovalFlow is one named, versioned review flow (WL-REQ-118). Flows live in
// instance configuration; a project stores the effective snapshot, so a later
// configuration edit cannot silently change an open review.
type ApprovalFlow struct {
	Name         string                `json:"name"`
	Rev          string                `json:"rev"`
	Match        map[string]string     `json:"match,omitempty"` // project label selector
	Requirements []ApprovalRequirement `json:"requirements"`
	// SelfReview names the entity kinds whose author may decide their own
	// approval (WL-REQ-124).
	SelfReview []string `json:"self_review,omitempty"`
	// Milestones is what a project promoted under this flow starts with
	// (WL-REQ-1603), in order.
	Milestones []FlowMilestone `json:"milestones,omitempty"`
}

// FlowMilestone is one milestone a promoted project starts with.
type FlowMilestone struct {
	Title        string            `json:"title"`
	Deliverables []FlowDeliverable `json:"deliverables"`
}

// FlowDeliverable is one deliverable a promoted project starts with.
type FlowDeliverable struct {
	Name string `json:"name"`
	// Stage is the first stage in which a version may be submitted.
	Stage string `json:"stage"`
	// BuiltOn names the deliverables this one builds on. Each needs a
	// version first, and a new version of one asks whether this one's
	// approvals still hold.
	BuiltOn []string `json:"built_on,omitempty"`
}

// ApprovalRequirement is one review lane a flow demands.
type ApprovalRequirement struct {
	Lane       string `json:"lane"`               // unique within the flow
	EntityKind string `json:"entity_kind"`        // doc | deliverable | task
	Target     string `json:"target,omitempty"`   // exact entity name, case-insensitive; empty = every entity of the kind
	Role       string `json:"role"`               // Keycloak group that may decide
	Revision   string `json:"revision,omitempty"` // "commit" when a version must be a full commit hash
}

// ApprovalFlowSnapshot is what projects.approval_flow stores: the flow the
// project was stamped with plus its reviewer template (lane -> actor id).
type ApprovalFlowSnapshot struct {
	Flow      ApprovalFlow      `json:"flow"`
	Reviewers map[string]string `json:"reviewers,omitempty"`
}

// ApplyApprovalFlowInput is the request body of POST
// /api/v1/projects/{id}/approval-flow: the name of the flow to stamp, and an
// optional reviewer template naming the actor who owes a lane.
type ApplyApprovalFlowInput struct {
	Name      string            `json:"name"`
	Reviewers map[string]string `json:"reviewers,omitempty"`
}

// ApplyApprovalFlowResponse is what the apply returns: the project as it now
// stands, and how many approval rows the backfill actually inserted (zero on
// a re-apply, which is idempotent).
type ApplyApprovalFlowResponse struct {
	Project      Project `json:"project"`
	Materialized int     `json:"materialized"`
}
