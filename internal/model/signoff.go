package model

import "time"

// DeliverableVersion is one exact version of a deliverable put up for
// sign-off. A version never changes; new content is a new version. Revision
// ("v3") is what an approval's subject_revision names.
type DeliverableVersion struct {
	Deliverable string `json:"deliverable"`
	N           int    `json:"n"`
	Revision    string `json:"revision"` // "v<n>"
	// Ref identifies the content: a full commit hash where the flow demands
	// a commit, otherwise a version name, document revision or fingerprint.
	Ref       string    `json:"ref"`
	URL       string    `json:"url"`
	Note      Markdown  `json:"note"` // what changed
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// BuiltOn is the version of each deliverable this one depends on, as it
	// stood when this version was submitted.
	BuiltOn []VersionRef `json:"built_on"`
}

// VersionRef names one version of one deliverable.
type VersionRef struct {
	Deliverable string `json:"deliverable"`
	Name        string `json:"name"`
	Revision    string `json:"revision"`
}

// DeliverableVersionListResponse is the response body of GET
// /api/v1/deliverables/{id}/versions, newest first.
type DeliverableVersionListResponse struct {
	Versions []DeliverableVersion `json:"versions"`
}

// SubmitVersionInput is the body of POST /api/v1/deliverables/{id}/versions.
type SubmitVersionInput struct {
	Ref  string   `json:"ref"`
	URL  string   `json:"url,omitempty"`
	Note Markdown `json:"note,omitempty"`
}

// PublishGate answers whether one version of a deliverable may be published
// (WL-REQ-1608). It is what CI and the CMS publish button read.
type PublishGate struct {
	Deliverable string `json:"deliverable"`
	Name        string `json:"name"`
	// Version is the version asked about, the newest when the caller named
	// none; "" when nothing was submitted.
	Version string `json:"version"`
	Allowed bool   `json:"allowed"`
	// Reasons say what is missing in plain words; empty when Allowed.
	Reasons []string `json:"reasons"`
	// SignOffs is every sign-off of this version, open ones included. Empty
	// means the flow requires none.
	SignOffs []Approval `json:"sign_offs"`
	// Impact is every open question whether an approval still holds after
	// something this deliverable was built on changed.
	Impact    []ImpactQuestion `json:"impact"`
	Published bool             `json:"published"`
}

// ImpactQuestion is one open impact review on a publish gate, with what the
// caller may do about it: write its note, or decide it once it has one.
type ImpactQuestion struct {
	Approval
	Decide    *ApprovalAct `json:"decide,omitempty"`
	WriteNote *ApprovalAct `json:"write_note,omitempty"`
}

// PublishGateParams is the query string of GET
// /api/v1/deliverables/{id}/publish-gate.
type PublishGateParams struct {
	// Version is a revision ("v3") or the exact ref; omitted for the newest.
	Version string `query:"version,omitempty"`
}
