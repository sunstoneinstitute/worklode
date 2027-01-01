package progress

import "testing"

// TestFrameKind is one row per event type the backbone records today, found
// by grepping the recordEvent/RecordEvent call sites in internal/api,
// internal/store and internal/hooks. The want column is the kind a Progress
// frame about that event gets; "" means the page shows nothing about it.
// Which entity each event names is store.AttributeEvents' test.
func TestFrameKind(t *testing.T) {
	t.Parallel()

	cases := []struct {
		typ, want, whereIt string
	}{
		// --- task family -------------------------------------------------
		{"task.created", "task", "api/tasks.go (task merged by AttributeEventToTask)"},
		{"task.created", "task", "api/progress.go mintPlanningTask; doc is an IRI, not an id"},
		{"task.updated", "task", "api/docwatch.go suppression note"},
		{"task.done", "task", "api/lifecycle.go finishTask"},
		{"task.deployed_dev", "task", "api/lifecycle.go setStateEventType"},
		{"task.deployed_prod", "task", "api/lifecycle.go setStateEventType"},
		{"task.released", "task", "api/lifecycle.go setStateEventType"},
		{"task.abandoned", "task", "api/lifecycle.go abandonTask"},
		{"task.reopened", "task", "api/lifecycle.go reopenTask"},
		{"task.assigned", "task", "api/assign.go"},
		{"task.unassigned", "task", "api/assign.go"},
		{"task.started", "task", "api/assign.go"},
		{"task.stopped", "task", "api/assign.go"},
		{"task.deleted", "task", "api/softdelete.go"},
		{"task.undeleted", "task", "api/softdelete.go"},
		{"task.transition", "task", "api/progress.go rally confirm, via recordTaskEvent"},
		{"task.decomposed", "task", "api/hierarchy.go, via recordTaskEvent"},
		{"task.checklist_set", "task", "api/checklist.go, via recordTaskEvent"},
		{"task.skills_set", "task", "api/tasks.go, via recordTaskEvent"},
		{"task.instructed", "task", "store/instructions.go"},
		{"task.decided", "task", "store/decisions.go"},
		// The two edge events name their endpoints, never a "task": the kind
		// alone is what the page gets, which still refreshes the summary.
		{"task.edge_added", "task", "api/tasks.go addEdge"},
		{"task.edge_removed", "task", "api/tasks.go removeEdge"},
		// --- lease, session, decision, issue -----------------------------
		{"lease.claimed", "task", "store/leases.go"},
		{"lease.renewed", "task", "store/leases.go"},
		{"lease.released", "task", "store/leases.go"},
		{"lease.rebound", "task", "store/leases.go"},
		{"lease.expired", "task", "store/leases.go sweep"},
		{"agent_session.started", "task", "store/agent_sessions.go"},
		{"agent_session.ended", "task", "store/agent_sessions.go"},
		{"decision.posed", "task", "store/decisions.go"},
		{"decision.edited", "task", "store/decisions.go"},
		{"issue.promoted", "task", "retired inbox (task merged by AttributeEventToTask)"},
		{"issue.linked", "task", "retired inbox, via recordTaskEvent"},
		{"issue.dismissed", "task", "retired inbox: names an issue, no task"},
		// --- documents ----------------------------------------------------
		// doc.created goes in with id 0 — the row does not exist until apply
		// runs — and store.MergeEventPayload writes the real id back inside
		// the same transaction, so what the log holds is this (WL-768).
		{"doc.created", "doc", "api/docs.go createDoc (doc merged by MergeEventPayload)"},
		{"doc.updated", "doc", "api/docs.go"},
		{"doc.patched", "doc", "api/docs.go, watcher.TypeDocPatched"},
		{"doc.revised", "doc", "api/docs.go"},
		{"doc.note_added", "doc", "api/docs.go"},
		{"doc.edges_rebuilt", "doc", "api/docs.go"},
		{"doc.owner_changed", "doc", "api/docs.go"},
		{"doc.revision_updated", "doc", "api/docs.go"},
		{"doc.revision_discarded", "doc", "api/docs.go"},
		{"doc.revision_accepted", "doc", "api/docs.go"},
		{"doc.approval_requested", "doc", "api/approvals.go"},
		{"doc.reviewers_changed", "doc", "api/approvals.go"},
		{"doc.deleted", "doc", "api/softdelete.go"},
		{"doc.undeleted", "doc", "api/softdelete.go"},
		{"doc.synced", "doc", "store/docsync.go: names the project and its specs"},
		// The two typed events name their subject by IRI and nothing else
		// (WL-RULE-179), so the touch carries the IRI for the reader to resolve.
		{"wl:DocumentSubmitted", "doc", "eventbus.Emit from api/docs.go submitDoc"},
		{"wl:DocumentAccepted", "doc", "eventbus.Emit from api/docs.go acceptRevision"},
		// --- rally ---------------------------------------------------------
		{"rally.assembled", "rally", "api/progress.go (task merged by AttributeEventToTask)"},
		// --- webhook deliveries --------------------------------------------
		// The payload is GitHub's own body; "task" is merged in by the
		// applier once it has resolved the correlation.
		{"pull_request.opened", "pr", "hooks/github.go applyPullRequest"},
		{"pull_request.closed", "pr", "hooks/github.go applyPullRequest"},
		{"merge_group.checks_requested", "pr", "hooks/github.go applyMergeGroup"},
		{"workflow_run.completed", "ci", "hooks/github.go applyWorkflowRun"},
		// The three deploy events transition a set of tasks, so their payload
		// names none; the kind is the whole signal.
		{"push", "deploy", "hooks/push.go applyPush"},
		{"deployment_status.created", "deploy", "hooks/deployment.go applyDeploymentStatus"},
		{"flux.Kustomization.ReconciliationSucceeded", "deploy", "hooks/flux.go"},
		{"merge.local", "deploy", "api/merges.go"},
		// --- rules and approvals ---------------------------------------------
		{"rule.updated", "rule", "api/rules.go patchRule"},
		{"rule.accepted", "rule", "store/rulestandalone.go"},
		{"approval.required", "approval", "api/approvals.go (task or doc merged by AttributeEventToApproval)"},
		{"approval.decided", "approval", "api/approvals.go, likewise"},
		// --- everything else resolves to nothing ---------------------------
		{"test.event", "", "not a type the page shows"},
		{"crew.member_added", "", "api/crew.go"},
		{"crew.member_removed", "", "api/crew.go"},
		{"project.focus_set", "", "store/projects.go"},
		{"milestone.created", "", "api/milestones.go: id is the milestone"},
		{"approval_flow.applied", "", "api/approvalflows.go"},
		{"inbox.imported", "", "retired inbox import"},
		{"secrets_materialized", "", "api/secrets.go"},
		{"deliverable.created", "", "api/deliverables.go"},
		{"deliverable.updated", "", "api/deliverables.go"},
		{"runtime.crash_loop", "", "api/runtime.go"},
		{"catalog.published", "", "hooks/catalog.go"},
		{"issues.opened", "", "hooks/github.go: no longer applied"},
		{"pull_request_review.submitted", "", "hooks/github.go applyReview: resolves no task"},
		{"release.published", "", "hooks/github.go applyRelease"},
		{"registry_package.published", "", "hooks/github.go"},
	}

	for _, c := range cases {
		if got := FrameKind(c.typ); got != c.want {
			t.Errorf("FrameKind(%q) = %q, want %q (%s)", c.typ, got, c.want, c.whereIt)
		}
	}
}
