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
