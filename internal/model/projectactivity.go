package model

import "time"

// ProjectActivityParams is the query string of GET
// /api/v1/projects/{id}/activity.
type ProjectActivityParams struct {
	// Kind narrows to one of ProjectActivityResponse.Kinds; "" is every kind.
	Kind string `query:"kind,omitempty"`
	// Before is an exclusive upper event id: the previous page's next_before.
	Before int64 `query:"before,omitempty"`
	// Limit bounds the page, 1 to 200; nil means 50.
	Limit *int `query:"limit,omitempty"`
}

// ProjectActivityResponse is one page of a project's recorded events, newest
// first, each worded for a person.
type ProjectActivityResponse struct {
	Entries []ProjectActivityEntry `json:"entries"`
	// Kinds are the values the kind filter takes, in the order a menu lists
	// them.
	Kinds []ProjectActivityKind `json:"kinds"`
	// NextBefore continues the list as before. A page can be short, or empty,
	// and still carry it: one request examines a bounded number of events. It
	// is absent when the oldest event was reached.
	NextBefore int64 `json:"next_before,omitempty"`
}

// ProjectActivityKind is one value of the activity list's kind filter.
type ProjectActivityKind struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ProjectActivityEntry is one recorded event as a sentence.
type ProjectActivityEntry struct {
	ID   int64     `json:"id"`
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	// Actor is the name of who did it, "" when the log does not say or a
	// system reported it. Sentence already names them.
	Actor    string         `json:"actor,omitempty"`
	Sentence []SentencePart `json:"sentence"`
	// Changes are the recorded state and field changes the sentence does not
	// spell out, such as "State changed from in review to merged".
	Changes []string `json:"changes,omitempty"`
	// Note is the reason or message the person left with the act.
	Note string `json:"note,omitempty"`
}

// SentencePart is a run of a sentence: plain text, or a link when URL is set.
type SentencePart struct {
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
}
