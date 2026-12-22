package model

// JumpParams is the query of GET /api/v1/jump.
type JumpParams struct {
	Q string `query:"q,omitempty"`
}

// JumpEntry is one completion in the jump box (WL-REQ-1246).
type JumpEntry struct {
	Ref   string `json:"ref"`
	State string `json:"state,omitempty"` // a task's state, a document's or rule's status
	Title string `json:"title"`
	// Fill is the text choosing the entry puts in the input. Empty when
	// choosing it navigates to /<ref>.
	Fill string `json:"fill,omitempty"`
}

// JumpResponse is GET /api/v1/jump's body.
type JumpResponse struct {
	Entries []JumpEntry `json:"entries"`
}
