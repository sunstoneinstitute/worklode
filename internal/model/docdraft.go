package model

// The rule drafts a spec arranges, as its page shows and accepts them
// (WL-REQ-1924, WL-REQ-1925).

// DocDrafts is the rules of a spec that have a newer draft than the version
// the spec shows, and whether the caller may accept some of them.
type DocDrafts struct {
	Rules []DocDraft `json:"rules"`
	// Accept covers the drafts marked Mine.
	Accept DocAct `json:"accept"`
}

// DocDraft is one such rule. Heading is the draft's own, Anchor and Number its
// place in the spec, and Path the rule's page.
type DocDraft struct {
	Rule    string `json:"rule"`
	Path    string `json:"path"`
	Anchor  string `json:"anchor"`
	Number  string `json:"number,omitempty"`
	Heading string `json:"heading"`
	Version int    `json:"version"`
	// SHA256 is the draft's text in hex. A draft is rewritten in place, so its
	// version number alone does not say that the text is still the same.
	SHA256  string   `json:"sha256"`
	Authors []string `json:"authors,omitempty"`
	// Owner is the actor who may accept the draft, "" when nobody may. Mine
	// says that is the caller.
	Owner string `json:"owner,omitempty"`
	Mine  bool   `json:"mine"`
}

// AcceptDocRulesInput is the body of POST /api/v1/docs/{id}/rules/accept: the
// drafts to accept as one act, each as the caller read it.
type AcceptDocRulesInput struct {
	Rules []AcceptDocRule `json:"rules"`
}

// AcceptDocRule is one draft to accept: the rule's ref, the draft version read,
// and its SHA256 when the caller has it. Substantive is as in AcceptRuleInput.
type AcceptDocRule struct {
	Rule        string `json:"rule"`
	Version     int    `json:"version"`
	SHA256      string `json:"sha256,omitempty"`
	Substantive bool   `json:"substantive,omitempty"`
}

// AcceptedDocRules is what the act changed: the rules, and each accepted spec
// that arranges one of them with its new version.
type AcceptedDocRules struct {
	Rules []string        `json:"rules"`
	Specs []DocVersionRef `json:"specs,omitempty"`
}

// DocVersionRef is a document by its ref, at one version.
type DocVersionRef struct {
	Ref     string `json:"ref"`
	Version int    `json:"version"`
}

// DocDraftsChanged is the 409 of POST /api/v1/docs/{id}/rules/accept: nothing
// was accepted, because the newest text of Rules is not what the caller read.
type DocDraftsChanged struct {
	Error string   `json:"error"`
	Rules []string `json:"rules"`
}
