package model

// RefRenameInput is the body of POST /api/v1/refs/rename (WL-REQ-1945): the
// old ref and either the new ref or the key of the project to move to. Kind,
// when set, is the kind the caller expects From to name ("doc", "rule",
// "task", "milestone", "deliverable"), so `lode task rename WL-SPEC-9 …` is
// refused rather than renaming a spec.
type RefRenameInput struct {
	From    string   `json:"from"`
	To      string   `json:"to,omitempty"`
	Project string   `json:"project,omitempty"`
	Kind    NodeKind `json:"kind,omitempty"`
	DryRun  bool     `json:"dry_run,omitempty"`
}

// RefRename is one ref a rename gave a node: a spec moved to another project
// carries its arranged rules, so one request can rename several nodes.
type RefRename struct {
	Kind NodeKind `json:"kind"`
	From string   `json:"from"`
	To   string   `json:"to"`
}

// RefRewrite is one stored field a rename rewrote (WL-REQ-1947): the node or
// row that holds it, the field, and how many citations changed.
type RefRewrite struct {
	Where     string `json:"where"`
	Field     string `json:"field"`
	Citations int    `json:"citations"`
}

// RefRenameResult reports a rename: every ref it moved, the first being the
// one asked for, and every field it rewrote. DryRun echoes the request; a
// dry run wrote nothing.
type RefRenameResult struct {
	Renames  []RefRename  `json:"renames"`
	Rewrites []RefRewrite `json:"rewrites"`
	DryRun   bool         `json:"dry_run,omitempty"`
}
