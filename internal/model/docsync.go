package model

// DocSync is the response body of GET and POST /api/v1/projects/{id}/docs/sync:
// the specs of one project that show a rule at an older version than its newest
// accepted one. Applied says that the call moved them. Nothing is listed or moved
// in a Closed project, whose specs keep the text they had.
type DocSync struct {
	Project string        `json:"project"`
	Closed  bool          `json:"closed"`
	Applied bool          `json:"applied"`
	Specs   []DocSyncSpec `json:"specs"`
}

// DocSyncSpec is one such spec, Rules in document order. Version is the one it
// had. NewVersion is set once it has moved: the next one for an accepted spec, and
// Version again for a draft, which shows the newer text without a new version.
type DocSyncSpec struct {
	Doc        int64         `json:"doc"`
	Ref        string        `json:"ref"`
	Status     string        `json:"status"`
	Version    int           `json:"version"`
	NewVersion int           `json:"new_version,omitempty"`
	Rules      []DocSyncRule `json:"rules"`
}

// DocSyncRule is one rule the spec shows at version Shown while Accepted is its
// newest accepted version.
type DocSyncRule struct {
	Section  string `json:"section,omitempty"`
	Rule     string `json:"rule"`
	Status   string `json:"status"`
	Shown    int    `json:"shown"`
	Accepted int    `json:"accepted"`
}
