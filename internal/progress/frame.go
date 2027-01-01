// frame.go answers, for one backbone event, whether the Progress page has to
// refresh on it and what kind of thing the frame is about (WL-REQ-1339).
// Which entity the event names is event attribution's answer
// (store.AttributeEvents, WL-REQ-1916). Pure: the event type, nothing else.
package progress

import "strings"

// touchKinds maps an event type's family — the segment before its first dot,
// which is how every producer in the backbone names its events — to the kind
// of thing a frame about it is. Families rather than whole types because the
// task family alone has two dozen members (task.created, task.done,
// task.deployed_prod, ...) and a member added later must refresh the page
// rather than be silently dropped.
//
// A family absent here touches nothing this page shows: crew, project,
// milestone, approval_flow, deliverable, runtime, catalog, inbox,
// secrets_materialized, and the GitHub issues, pull_request_review, release
// and registry_package deliveries.
var touchKinds = map[string]string{
	// internal/api: lifecycle, assign, tasks, hierarchy, checklist,
	// softdelete, deleted, progress, docwatch; internal/store: instructions,
	// decisions.
	"task": "task",
	// internal/store: leases, agent_sessions, decisions.
	"lease":         "task",
	"agent_session": "task",
	"decision":      "task",
	// issue.promoted, issue.linked, issue.dismissed: the retired GitHub issue
	// inbox (WL-1533) wrote these; the event log still holds them.
	"issue": "task",
	// internal/api/docs.go via recordDocEvent, plus the two typed events
	// internal/eventbus emits (WL-RULE-179), which carry no dot.
	"doc":                  "doc",
	"wl:DocumentSubmitted": "doc",
	"wl:DocumentAccepted":  "doc",
	// internal/api/rules.go; internal/store: rules, rulestandalone. A rule's
	// kind decides whether its section owes a plan.
	"rule": "rule",
	// internal/api/approvals.go, docwatch.go. Who an approval waits for is part
	// of where its task stands.
	"approval": "approval",
	// internal/api/progress.go.
	"rally": "rally",
	// internal/hooks: the GitHub and Flux deliveries the page reacts to.
	"pull_request":      "pr",
	"merge_group":       "pr",
	"workflow_run":      "ci",
	"check_run":         "ci",
	"check_suite":       "ci",
	"push":              "deploy",
	"deployment_status": "deploy",
	"flux":              "deploy",
	// internal/api/merges.go: the same facts as a push, from somebody's clone.
	"merge": "deploy",
}

// FrameKind returns the kind of thing a frame about an event of this type is,
// or "" when the page shows nothing about it. eventType is events.type.
func FrameKind(eventType string) string {
	family, _, _ := strings.Cut(eventType, ".")
	return touchKinds[family]
}
