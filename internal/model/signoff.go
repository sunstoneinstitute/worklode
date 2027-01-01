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
	Ref string `json:"ref"`
	// URL is the https address where people can open the version.
	URL  string   `json:"url"`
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
	// Stage is the first stage in which a version may be submitted, "" when
	// the review flow names none.
	Stage string `json:"stage"`
	// NeedsCommit is true when a sign-off binds to a commit, so a version is
	// named by its full commit hash.
	NeedsCommit bool `json:"needs_commit"`
	// SubmitBlocked says which deliverables this one is built on have no
	// version yet, or none that is signed off, which is why nobody can submit
	// its first version; "" when nothing is missing.
	SubmitBlocked string `json:"submit_blocked"`
	// Changes is why approvals of this version are in question or were opened
	// again, oldest answer first and open questions last.
	Changes []UpstreamChange `json:"changes"`
	// FlowRoles are the roles the project's review flow asks for sign-offs, so
	// that somebody who asks for one more can name one of them.
	FlowRoles []string `json:"flow_roles"`
	// AddSignOff says whether the caller may ask for one more sign-off by
	// hand; nil where the flow leaves the deliverable alone, so that nothing
	// waits for one.
	AddSignOff *ApprovalAct `json:"add_sign_off,omitempty"`
	// Withdrawn is every sign-off of the deliverable that was asked for by
	// hand and withdrawn, newest first.
	Withdrawn []WithdrawnSignOff `json:"withdrawn"`
}

// ImpactQuestion is one open impact review on a publish gate, with what the
// caller may do about it: write its note, or decide it once it has one.
type ImpactQuestion struct {
	Approval
	Decide    *ApprovalAct `json:"decide,omitempty"`
	WriteNote *ApprovalAct `json:"write_note,omitempty"`
	// NoteSHA256 is AwaitingApproval's.
	NoteSHA256 string `json:"note_sha256,omitempty"`
}

// UpstreamChange is a new version of something a deliverable is built on, and
// what became of the approvals it put in question (WL-REQ-124).
type UpstreamChange struct {
	// Approval is the id of the question the change asked.
	Approval int64 `json:"approval"`
	VersionRef
	Note        Markdown  `json:"note"` // what its submitter says changed
	SubmittedBy string    `json:"submitted_by"`
	SubmittedAt time.Time `json:"submitted_at"`
	// AnsweredBy said that the approvals no longer hold, and Answer is their
	// reason. All three are empty while the question is open.
	AnsweredBy string     `json:"answered_by"`
	AnsweredAt *time.Time `json:"answered_at"`
	Answer     string     `json:"answer"`
	// Reopened is every sign-off that answer opened again.
	Reopened []ReopenedSignOff `json:"reopened"`
}

// ReopenedSignOff is one sign-off that was given and is asked for again.
type ReopenedSignOff struct {
	Approval   int64  `json:"approval"`
	ApprovedBy string `json:"approved_by"` // who had given it
}

// PublishGateParams is the query string of GET
// /api/v1/deliverables/{id}/publish-gate.
type PublishGateParams struct {
	// Version is a revision ("v3") or the exact ref; omitted for the newest.
	Version string `query:"version,omitempty"`
}
