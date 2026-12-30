package model

import (
	"bytes"
	"encoding/json"
)

// DoneMerge and DoneManual are the two reserved done references (WL-RULE-130):
// checks with no deliverable behind them. The set is closed. Every other done
// reference is the id of a deliverable, such as COW-DEL-3.
const (
	DoneMerge  = "merge"
	DoneManual = "manual"
)

// DoneRefsEdit is an edit to a task's done declaration (WL-REQ-1614). On the
// wire it is null to inherit the project's default, [] to declare nothing, or
// the list that replaces the declaration; an absent key leaves it alone. A
// *[]string cannot carry that, because encoding/json decodes null and an absent
// key alike, so a field of this type is a plain value tagged omitzero.
type DoneRefsEdit struct {
	// Set says the key was present: the declaration is to be written.
	Set bool
	// Refs is the new declaration. Nil inherits; empty declares nothing.
	Refs []string
}

// MarshalJSON writes the list, or null for one that inherits.
func (e DoneRefsEdit) MarshalJSON() ([]byte, error) { return json.Marshal(e.Refs) }

// UnmarshalJSON runs only for a key that is present, null included.
func (e *DoneRefsEdit) UnmarshalJSON(b []byte) error {
	e.Set, e.Refs = true, nil
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	e.Refs = []string{}
	return json.Unmarshal(b, &e.Refs)
}

// BriefDeliverable is one resolved done reference in a Brief (WL-REQ-134).
type BriefDeliverable struct {
	Ref  string `json:"ref"`
	Kind string `json:"kind"` // deliverable | merge | manual
	// The rest is set for a deliverable only. Name is empty when the
	// deliverable was deleted after the declaration named it.
	Name        string   `json:"name,omitempty"`
	Description Markdown `json:"description,omitempty"`
	URL         string   `json:"url,omitempty"`
	// ReportedState is the state last reported for the deliverable, "" when
	// nothing has been, and ReportedProvenance says whether that was observed or
	// a person's claim (Deliverable.ReportedProvenance).
	ReportedState      string `json:"reported_state,omitempty"`
	ReportedProvenance string `json:"reported_provenance,omitempty"`
}
