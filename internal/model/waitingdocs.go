package model

import "time"

// WaitingDocument is one document that waits for the caller's decision
// (WL-REQ-1998), as Home and the project Overview list it. URL opens the
// Review part of the document's page.
type WaitingDocument struct {
	Ref         string `json:"ref"`
	Title       string `json:"title"`
	Kind        string `json:"kind"` // "spec" or "plan"
	URL         string `json:"url"`
	Project     string `json:"project"`
	ProjectName string `json:"project_name"`
	// SubmittedBy is who submitted the version under review, nil when no
	// submission of it is on record. SubmittedAt is then when its approval was
	// asked for.
	SubmittedBy *ActorSummary `json:"submitted_by,omitempty"`
	SubmittedAt time.Time     `json:"submitted_at"`
	// NeedsReviewer is true when the caller wrote the document and the project's
	// review flow does not let people decide on their own work.
	NeedsReviewer bool `json:"needs_reviewer"`
}
