package model

// DeliveryDeclared is the state filter for a deliverable nothing has reported
// on: a declaration is all it carries (WL-RULE-121).
const DeliveryDeclared = "declared"

// DeliveryListParams is the query string of GET /api/v1/deliverables. State is
// DeliveryDeclared or one of ArtifactStates.
type DeliveryListParams struct {
	Project string `query:"project,omitempty"`
	State   string `query:"state,omitempty"`
}

// DeliveryListResponse is the response body of GET /api/v1/deliverables: every
// project's deliverables, by project and then in declaration order. States are
// the values the state filter takes.
type DeliveryListResponse struct {
	Deliveries []Delivery `json:"deliveries"`
	States     []string   `json:"states"`
}

// Delivery is one deliverable read across projects: what was reported about
// it, where the newest report says it is, and what its review waits for.
type Delivery struct {
	Deliverable
	ProjectName    string `json:"project_name"`
	MilestoneTitle string `json:"milestone_title,omitempty"`

	// ReportedURL and ReportedVersion come from the report ReportedState
	// does. ReportedURL is empty unless it is a web address.
	ReportedURL     string `json:"reported_url,omitempty"`
	ReportedVersion string `json:"reported_version,omitempty"`

	Review DeliverableReview `json:"review"`
}

// DeliverableReview is a deliverable's review state (WL-REQ-1913), derived on
// read from the approvals of its newest revision. It is a different fact from
// the reported state, and a reader shows both.
type DeliverableReview struct {
	// State is rejected, changes_requested, awaiting, approved or none; Label
	// is how it reads.
	State    string `json:"state"`
	Label    string `json:"label"`
	Approved int    `json:"approved"`
	Total    int    `json:"total"`
	// WaitingFor names the people and roles whose approval is still awaited.
	WaitingFor []string `json:"waiting_for,omitempty"`
}
