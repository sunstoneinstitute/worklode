package model

import "time"

// InboxResponse is the response body of GET /api/v1/inbox (WL-REQ-347): what
// is waiting on the signed-in actor, in WL-REQ-1769's order. Empty buckets
// are left out; nobody signed in gets none.
type InboxResponse struct {
	Buckets []InboxBucket `json:"buckets"`
}

// InboxBucket is one group of the inbox: its heading and its ranked items.
type InboxBucket struct {
	Label string      `json:"label"`
	Items []InboxItem `json:"items"`
}

// InboxItem is one thing waiting, with the page that shows it.
type InboxItem struct {
	Text string `json:"text"`
	Href string `json:"href"`
	// Ref names the pull request or task when Text is only its title
	Ref     string    `json:"ref,omitempty"`
	Project string    `json:"project"`
	Since   time.Time `json:"since"` // when it was opened or created
}

// InboxIndicator is the response body of GET /api/v1/inbox/indicator
// (WL-REQ-333): whether anything is waiting, never how much.
type InboxIndicator struct {
	HasItems bool `json:"has_items"`
}
