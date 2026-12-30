package api

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/derive"
	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/overview"
	"github.com/sunstoneinstitute/worklode/internal/skillsync"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// initMetrics creates and registers the server-owned instruments (HTTP
// middleware and skill sync) on reg.
func (s *server) initMetrics(reg prometheus.Registerer) {
	s.requests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "HTTP requests served, by method, route pattern, and status code.",
	}, []string{"method", "route", "code"})
	s.durations = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "HTTP request duration, by method and route pattern.",
		Buckets: prometheus.DefBuckets,
	}, []string{"method", "route"})
	s.syncRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_skill_sync_runs_total",
		Help: "Skill sync passes by result.",
	}, []string{"result"})
	s.syncDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "worklode_skill_sync_duration_seconds",
		Help:    "Skill sync pass duration.",
		Buckets: []float64{0.1, 0.5, 1, 5, 15, 60, 300},
	})
	s.syncItems = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_skill_sync_items_total",
		Help: "Skills touched by sync passes, by action.",
	}, []string{"action"})
	s.assignments = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_task_assignments_total",
		Help: "Task assignment actions, by action (assign, unassign, start, stop).",
	}, []string{"action"})
	s.crewChanges = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_crew_changes_total",
		Help: "Project Crew membership changes, by surface (api), action (" + strings.Join(crewChangeActions, ", ") + "), and outcome (ok, rejected, error). Labels are bounded: the project, the actor and the role label are deliberately not among them.",
	}, []string{"surface", "action", "outcome"})
	s.milestoneChanges = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_milestone_changes_total",
		Help: "Milestone changes (WL-REQ-120), by action (" + strings.Join(milestoneChangeActions, ", ") +
			") and outcome (" + strings.Join(milestoneChangeOutcomes, ", ") +
			"). Labels are bounded: the project, the milestone and the actor are deliberately not among them.",
	}, []string{"action", "outcome"})
	s.referenceWrites = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_reference_writes_total",
		Help: "Reference (entity_edges, WL-REQ-1604) write attempts, by rel (" +
			strings.Join(referenceRels, ", ") +
			") and outcome (ok, error). Labels are bounded: the from and to ids are deliberately not among them.",
	}, []string{"rel", "outcome"})
	s.repoMappings = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_repo_mapping_changes_total",
		Help: "Project/repo mapping changes, by action (add, edit, remove) and outcome (ok, rejected, error). Labels are bounded: the repo and the project are deliberately not among them.",
	}, []string{"action", "outcome"})
	s.cockpitProjections = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_cockpit_projection_requests_total",
		Help: "Project cockpit projection assembly attempts, by surface (api) and outcome (ok, not_found, error).",
	}, []string{"surface", "outcome"})
	s.cockpitRootCauseCalls = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "worklode_cockpit_rootcauses_calls",
		Help: "rootCauses invocations per project cockpit assembly (cockpit_rank.go, det-v1, WL-840). " +
			"Linear in the blocker graph's distinct node count; a spike flags a project whose graph is " +
			"getting expensive to rank.",
		Buckets: []float64{10, 50, 100, 500, 2000, 10000, 50000},
	})
	s.navigations = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_web_navigation_requests_total",
		Help: "Requests for a sign-in step (auth) or a document, rule or term address (knowledge), by destination and outcome (ok, not_found, rejected, error). worklode_web_spa_requests_total counts every page.",
	}, []string{"destination", "outcome"})
	s.homeRenders = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_web_home_renders_total",
		Help: "Home reads (GET /api/v1/home), by mode (" + strings.Join(homeRenderModes, ", ") +
			"). A rising \"empty\" share means people are landing on a Home with nothing on it, and a stuck \"open\" share on an instance that has a login provider means requests are arriving unauthenticated. Bounded by construction: no project or task id is a label here.",
	}, []string{"mode"})
	s.spaRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_web_spa_requests_total",
		Help: "Requests the SPA handler answered on the public host (WL-REQ-1304), by outcome (" +
			strings.Join(spaOutcomes, ", ") + "). Bounded by construction: no path is a label.",
	}, []string{"outcome"})
	s.inboxRenders = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_web_inbox_renders_total",
		Help: "Cross-project inbox reads (GET /api/v1/inbox, WL-REQ-347), by outcome (" +
			strings.Join(inboxRenderOutcomes, ", ") +
			"). A rising \"empty\" share means people are landing on an inbox with nothing waiting on them. Bounded by construction: no actor or task id is a label here.",
	}, []string{"outcome"})
	s.refsDerived = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_refs_derived_total",
		Help: "Nodes processed by lode doc, task and rule derive (WL-REQ-1861), by kind (" +
			strings.Join(refsDeriveKinds, ", ") + ") and outcome (" + strings.Join(refsDeriveOutcomes, ", ") +
			"). Dry runs and diffs are not counted.",
	}, []string{"kind", "outcome"})
	s.refsNormalized = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_refs_normalized_total",
		Help: "Nodes whose text derive rewrote into plain reference form (WL-REQ-1861), by kind.",
	}, []string{"kind"})
	s.refRenames = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_ref_renames_total",
		Help: "Refs renamed by lode <kind> rename (WL-REQ-1945), by kind (" +
			strings.Join(refRenameKinds, ", ") + ") and outcome (" + strings.Join(refRenameOutcomes, ", ") +
			"). Dry runs are not counted.",
	}, []string{"kind", "outcome"})
	s.authzDecisions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_authz_decisions_total",
		Help: "Authorization decisions, by permission and outcome (allow, deny). A deny rate above zero on a permission nobody should be attempting is the signal worth alerting on.",
	}, []string{"permission", "outcome"})
	s.apiSessionRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_api_session_requests_total",
		Help: "GET and POST /api/v1 requests through apiGuard, by outcome (" +
			strings.Join(apiSessionRequestOutcomes, ", ") +
			"). allowed/unauthenticated/forbidden cover both the bearer-token and " +
			"session paths; session_required is a sessionOnly route refusing a " +
			"bearer token or the open subject (WL-REQ-1771); the refused_* " +
			"outcomes are a non-bearer state-changing request failing the " +
			"origin, page-header or content-type check (WL-REQ-1770), or, for " +
			"refused_actor, any session request from a page that was loaded for " +
			"another actor.",
	}, []string{"outcome"})
	s.approvalDecisions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_approval_decisions_total",
		Help: "Decisions submitted to POST /approvals/{id}/decide and POST /api/v1/approvals/{id}/decide (WL-REQ-1608), by decision (" +
			strings.Join(approvalDecisionKinds, ", ") + ") and outcome (" +
			strings.Join(approvalDecisionOutcomes, ", ") +
			"). Labels are bounded: the approval, the decider and the required role are deliberately not among them. The session refusal in front of the route is counted by worklode_authz_decisions_total, not here.",
	}, []string{"decision", "outcome"})
	s.approvalActs = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_approval_acts_total",
		Help: "Acts on an approval that are not decisions (WL-REQ-124), by act (" +
			strings.Join(approvalActKinds, ", ") + ") and outcome (" +
			strings.Join(approvalActOutcomes, ", ") +
			"). They are the dependent owner's note on an open impact review, and withdrawing a sign-off that was asked for by hand. Labels are bounded: the approval and the actor are deliberately not among them. The decision that follows a note is counted by worklode_approval_decisions_total.",
	}, []string{"act", "outcome"})
	s.approvalRequirements = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_approval_requirements_total",
		Help: "Approval rows materialized from a project's review flow (WL-REQ-1607), by origin (" +
			strings.Join(approvalRequirementOrigins, ", ") +
			"). One per inserted row, so a re-materialization that inserts nothing adds nothing. " +
			"Labels are bounded: the project, the entity and the lane are deliberately not among them.",
	}, []string{"origin"})
	s.approvalFlowApplies = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_approval_flow_applied_total",
		Help: "Approval flows applied to a project (POST /api/v1/projects/{id}/approval-flow, WL-REQ-1607), by outcome (" +
			strings.Join(approvalFlowApplyOutcomes, ", ") +
			"). Labels are bounded: the project and the flow name are deliberately not among them.",
	}, []string{"outcome"})
	s.taskTokens = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_task_tokens_total",
		Help: "Task-scoped token mints (POST /tasks/{id}/tokens, WL-REQ-48), by outcome (" +
			strings.Join(taskTokenOutcomes, ", ") + ").",
	}, []string{"outcome"})
	s.progressWrites = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_progress_writes_total",
		Help: "Writes of the web app's Progress page (WL-REQ-1338) and its Publish button on a task or a plan, by route (" +
			strings.Join(progressWriteRoutes, ", ") + ") and outcome (" +
			strings.Join(progressWriteOutcomes, ", ") +
			"). \"refused\" is the act declined before anything changed — a body naming its own actor, an actor without standing — and \"conflict\" is the backbone refusing the document's state, so steady refused traffic on a route people use means a stale page, not an attack. Labels are bounded: the project, the document and the actor are deliberately not among them.",
	}, []string{"route", "outcome"})
	s.progressFragmentRenders = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_progress_fragment_renders_total",
		Help: "Progress page fragment requests (WL-REQ-1787), by fragment (" +
			strings.Join(progressFragments, ", ") + ") and outcome (" +
			strings.Join(progressFragmentOutcomes, ", ") +
			"). \"not_found\" on the spec fragment is a doc id that is not a live spec of this project; on the summary fragment it is a project with no spec, same as the full page. Labels are bounded: the project and the document are deliberately not among them.",
	}, []string{"fragment", "outcome"})
	s.localMerges = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_local_merge_reports_total",
		Help: "Tasks named in a local merge report, by result (advanced, duplicate, unknown_task). Steady 'duplicate' traffic is what a healthy webhook-plus-clone pair looks like; its absence means a reporter has stopped.",
	}, []string{"result"})
	s.listExpansions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_list_expansions_total",
		Help: "List endpoint requests that asked for an expansion, by endpoint (tasks, docs) and expansion (detail, body, tree).",
	}, []string{"endpoint", "expansion"})
	s.blobUploads = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_blob_uploads_total",
		Help: "Blob uploads (POST /api/v1/blobs), by outcome (" +
			strings.Join(blobUploadOutcomes, ", ") +
			"). A rising 'deduplicated' share is healthy — it is the same screenshot being pasted twice, costing one query and no object write.",
	}, []string{"outcome"})
	s.blobServes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_blob_serves_total",
		Help: "Blob fetches (GET /blob/{hash}), by outcome (" +
			strings.Join(blobServeOutcomes, ", ") +
			"). Sustained 'not_found' means task bodies reference blobs the index has lost, which renders as broken images.",
	}, []string{"outcome"})
	s.posterExtractions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_video_poster_extractions_total",
		Help: "First-frame poster extractions attempted for uploaded videos, by outcome (" +
			strings.Join(posterExtractionOutcomes, ", ") +
			"). A solid line of 'unavailable' means this image shipped without ffmpeg and every embedded video renders as a black rectangle.",
	}, []string{"outcome"})
	s.taskBlobRefs = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_task_blob_refs_total",
		Help: "Explicit task blob references changed by the attach/detach endpoints, by action (" +
			strings.Join(taskBlobRefActions, ", ") +
			"). Only the declared half of the reference graph: embedded references follow the task body and are not counted here.",
	}, []string{"action"})
	s.blobGCRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_blob_gc_runs_total",
		Help: "GC sweeps (POST /api/v1/blobs/gc), by mode (" +
			strings.Join(blobGCModes, ", ") +
			") and outcome (" + strings.Join(blobGCOutcomes, ", ") +
			"). A dry_run rate near zero means operators are applying sweeps without previewing them first.",
	}, []string{"mode", "outcome"})
	s.blobGCObjects = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_blob_gc_objects_total",
		Help: "Blobs and objects a GC sweep found or acted on, by action (" +
			strings.Join(blobGCObjectActions, ", ") +
			"). A steady 'orphan' rate outside the upload path's expected partial-failure rate means something else is leaving objects with no index row.",
	}, []string{"action"})
	s.kindAliasUses = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_task_kind_alias_uses_total",
		Help: "Requests naming a deprecated task kind that was normalised to its current name, by alias and surface (" +
			strings.Join(kindAliasSurfaces, ", ") +
			"). Pre-initialised, so a flat zero means no request has used a retired spelling.",
	}, []string{"alias", "surface"})
	s.deletes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_deletes_total",
		Help: "Tombstone operations on tasks and design documents (WL-REQ-117), by entity (" +
			strings.Join(deleteEntities, ", ") + "), op (" +
			strings.Join(deleteOps, ", ") + ") and outcome (" +
			strings.Join(deleteOutcomes, ", ") + ").",
	}, []string{"entity", "op", "outcome"})
	// A distinct counter, not left to http_requests_total, because a seek is
	// the one admin-triggered write on this surface: it is the only way an
	// operator moves a subscriber's offsets backwards (WL-REQ-182), and how
	// often that happens is worth alerting on independently of request
	// volume. The GET reads beside it (listEvents, listEventSubscribers) are
	// ordinary reads with no derived outcome, so the generic HTTP middleware
	// (http_requests_total/http_request_duration_seconds) is judged
	// sufficient for them — see the eventbus package's
	// worklode_event_subscriber_lag and worklode_events_processed_total for
	// the domain-level visibility into the log itself.
	s.eventSubscriberSeeks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_event_subscriber_seeks_total",
		Help: "Admin seeks of a subscriber's offsets (POST /api/v1/event-subscribers/{name}/seek), by subscriber.",
	}, []string{"subscriber"})
	// The fan-out streams' instruments (WL-REQ-111), labelled by stream.
	// http_requests_total cannot stand in for them: a follow is one request
	// that lasts hours, so it is counted once at the end and its duration
	// lands in http_request_duration_seconds only when the client hangs up.
	// How many follows are open, how much they push, and why they end are
	// the questions an operator actually asks.
	s.eventStreamsActive = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "worklode_event_streams_active",
		Help: "Open event log follows on the fan-out, by stream (" + strings.Join(eventStreams, ", ") + ").",
	}, []string{"stream"})
	s.eventStreamEventsSent = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_event_stream_events_sent_total",
		Help: "Event frames pushed to event log followers, summed across all open streams, by stream.",
	}, []string{"stream"})
	s.eventStreamClosed = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_event_stream_closed_total",
		Help: "Event log follows ended, by stream and reason (" + strings.Join(streamCloseReasons, ", ") + ").",
	}, []string{"stream", "reason"})
	s.eventStreamRejected = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_event_stream_rejected_total",
		Help: "Event log follow requests refused over the per-actor stream limit, by stream.",
	}, []string{"stream"})
	for _, stream := range eventStreams {
		s.eventStreamsActive.WithLabelValues(stream)
		s.eventStreamEventsSent.WithLabelValues(stream)
		s.eventStreamRejected.WithLabelValues(stream)
		for _, reason := range streamCloseReasons {
			s.eventStreamClosed.WithLabelValues(stream, reason)
		}
	}
	// The Progress page's own follow (WL-REQ-1339), the same two-instrument shape as
	// the log stream above, for the same reason: how many page follows
	// are open, and how much they are pushing, are the two operational
	// questions, and http_requests_total answers neither for a request that
	// lasts as long as the page stays open.
	s.progressStreamsActive = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "worklode_progress_streams_active",
		Help: "Open Progress page follows (GET /api/v1/projects/{id}/progress/events, WL-REQ-1339).",
	})
	s.progressStreamFramesSent = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "worklode_progress_stream_frames_sent_total",
		Help: "Frames pushed to Progress page followers, summed across all open streams.",
	})
	// WL-REQ-111's withheld counter: what visibility (WL-RULE-1918) keeps
	// from each follow's subject. Neither sent counter shows it, because a
	// withheld event moves the cursor and sends nothing.
	s.eventStreamEventsWithheld = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_event_stream_events_withheld_total",
		Help: "Events event log visibility (WL-RULE-1918) kept from a stream's subject, by stream (" + strings.Join(eventStreams, ", ") + ").",
	}, []string{"stream"})
	for _, stream := range eventStreams {
		s.eventStreamEventsWithheld.WithLabelValues(stream)
	}
	// The task page's Activity follow (WL-REQ-1237), the same two
	// instruments again: a follow lasts as long as the page is open, so
	// http_requests_total says nothing about how many are running or how
	// much they are pushing.
	s.activityStreamsActive = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "worklode_activity_streams_active",
		Help: "Open task Activity follows (GET /api/v1/tasks/{id}/activity/events).",
	})
	s.activityStreamFramesSent = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "worklode_activity_stream_frames_sent_total",
		Help: "Activity rows pushed to task page followers, summed across all open streams.",
	})
	// WL-SPEC-82's two families. http_requests_total cannot answer either
	// question: a 503 from a graph-less instance and a 500 from a broken
	// SPARQL endpoint are both "not 200", and one POST /api/v1/derive runs
	// two derivers whose outcomes differ independently of its status code.
	s.costReads = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_cost_reads_total",
		Help: "Reads of what agent work costs (WL-1858), by read (" + strings.Join(costReadKinds, ", ") +
			") and outcome (ok, not_found, error).",
	}, []string{"read", "outcome"})
	s.overviewReads = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_overview_reads_total",
		Help: "Architecture overview reads, by read (" +
			strings.Join(overviewReadKinds, ", ") + ") and outcome (" +
			strings.Join(overviewReadOutcomes, ", ") +
			"). Sustained no_graph means the instance is serving the surface with LODE_GRAPHSERVER_URL unset, so drift and gaps are answering nothing.",
	}, []string{"read", "outcome"})
	s.deriveRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_derive_runs_total",
		Help: "Server-side deriver runs (POST /api/v1/derive), by source (" +
			strings.Join(deriveSources, ", ") + ") and outcome (" +
			strings.Join(deriveOutcomes, ", ") +
			"). One observation per deriver, not per request. A steady 'skipped' share is healthy — it is the content hash matching, costing no write; 'refused_empty' is the guard against a broken input replacing a graph with nothing.",
	}, []string{"source", "outcome"})
	s.morningBriefRenders = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_web_morning_brief_renders_total",
		Help: "Morning Briefs assembled for GET /api/v1/home, by outcome (" +
			strings.Join(morningBriefRenderOutcomes, ", ") +
			"). Bounded by construction: no project or task id is a label here.",
	}, []string{"outcome"})
	s.briefReviews = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_web_brief_reviews_total",
		Help: "Morning Brief review-advance attempts, by outcome (" +
			strings.Join(briefReviewOutcomes, ", ") + ").",
	}, []string{"outcome"})
	// The horizon's position is a scrape-time fact, not something a handler
	// increments, so it is a collector rather than a gauge. It lives here
	// because this is where it gets registered: eventbus.NewMetrics, which
	// owns the per-subscriber lag gauge, has no caller yet.
	if s.st != nil {
		reg.MustRegister(&eventHorizonCollector{horizonID: s.st.EventLogHorizonID})
		reg.MustRegister(&dbStatsCollector{stats: s.st.Stats})
	}
	// githubCalls counts the GitHub API calls worklode makes itself: the
	// branch-rules refresh and the merge status on their own schedule, the calls a Progress page
	// merge act makes, the reads of a change review, and what the review gate reads, posts and
	// lands. op is a fixed set of call sites (branch_rules, pr_node_id, enqueue_pr, dequeue_pr,
	// merge_method, merge_pr, auto_merge_pr, commit_status, review_diff, review_blob, review_files,
	// review_status, review_pull, review_pulls_at, review_queue_base, review_queue_entry,
	// review_sync, review_queue), never a repo or a URL, so the cardinality is bounded by the code.
	s.githubCalls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_github_calls_total",
		Help: "GitHub API calls worklode makes itself, by operation.",
	}, []string{"op"})
	s.mergeStatusPosts = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_merge_status_posts_total",
		Help: "Merge statuses posted to GitHub (WL-REQ-1901), by outcome (" + strings.Join(mergeStatusOutcomes, ", ") + ").",
	}, []string{"outcome"})
	for _, o := range mergeStatusOutcomes {
		s.mergeStatusPosts.WithLabelValues(o)
	}
	s.probeReports = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_probe_reports_total",
		Help: "POST /api/v1/artifact-reports attempts (WL-RULE-121), by state (" +
			strings.Join(hooks.CatalogStates, ", ") +
			", or \"invalid\" for a payload that failed validation) and result (" +
			strings.Join(probeReportResults, ", ") + ").",
	}, []string{"state", "result"})
	s.deliveryLists = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_delivery_lists_total",
		Help: "Reads of every project's deliverables (the Deliveries page), by filter (" +
			strings.Join(deliveryListFilters, ", ") + ") and outcome (" + strings.Join(deliveryListOutcomes, ", ") +
			"). \"none\" is one unfiltered look at the page.",
	}, []string{"filter", "outcome"})
	for _, filter := range deliveryListFilters {
		for _, outcome := range deliveryListOutcomes {
			s.deliveryLists.WithLabelValues(filter, outcome)
		}
	}
	s.projectActivityReads = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_project_activity_reads_total",
		Help: "Project activity pages served, by kind filter (" + strings.Join(projectActivityKindLabels(), ", ") +
			") and outcome (" + strings.Join(projectActivityOutcomes, ", ") +
			"). A high empty share means projects are quiet beside the rest of the log, so readers page through events that are not theirs.",
	}, []string{"kind", "outcome"})
	for _, kind := range projectActivityKindLabels() {
		for _, outcome := range projectActivityOutcomes {
			s.projectActivityReads.WithLabelValues(kind, outcome)
		}
	}
	s.deliverableReports = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_deliverable_reports_total",
		Help: "Deliverable states filed by a person (WL-RULE-121), by source (" +
			strings.Join(deliverableReportSources, ", ") + ") and outcome (" +
			strings.Join(deliverableReportOutcomes, ", ") +
			"). These are claims, not observations: read them against worklode_probe_reports_total, which counts the states emitters and the prober report. Labels are bounded: the deliverable, the state and the reporter are deliberately not among them.",
	}, []string{"source", "outcome"})
	s.deliverableVersions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_deliverable_versions_total",
		Help: "Deliverable versions put up for sign-off (WL-REQ-124), by outcome (" +
			strings.Join(deliverableVersionOutcomes, ", ") +
			"). \"refused\" is the process saying not yet: the wrong stage, something it is built on has no version or is not signed off, or the same version again.",
	}, []string{"outcome"})
	s.publishGates = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_publish_gate_total",
		Help: "Answers of the publish gate to CI, the CMS and people (WL-REQ-1608), by outcome (" +
			strings.Join(publishGateOutcomes, ", ") + ").",
	}, []string{"outcome"})
	s.projectDocumentWrites = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_project_documents_writes_total",
		Help: "Successful documents register writes (WL-REQ-1798), by op (" +
			strings.Join(projectDocumentWriteOps, ", ") + ").",
	}, []string{"op"})
	s.jumpCompletions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_jump_completions_total",
		Help: "Jump box completion requests (GET /api/v1/jump, WL-REQ-1246), by stage (" +
			strings.Join(store.JumpStages, ", ") + ") and outcome (" + strings.Join(jumpOutcomes, ", ") +
			"). Labels are bounded: the project, the actor and the typed text are deliberately not among them.",
	}, []string{"stage", "outcome"})
	s.ideaWrites = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_ideas_writes_total",
		Help: "Successful ideas writes (WL-REQ-1799, WL-REQ-1800), by op (" +
			strings.Join(ideaWriteOps, ", ") + ").",
	}, []string{"op"})
	s.intakeFlow = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_intake_flow_total",
		Help: "Steps ideas took from intake to a project (WL-REQ-1609), by action (" +
			strings.Join(intakeActions, ", ") + ").",
	}, []string{"action"})
	s.planBudgetChecks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worklode_plan_budget_checks_total",
		Help: "createDoc/updateDocBody's plan token budget check (S6, S19), by outcome (" +
			strings.Join(planBudgetCheckOutcomes, ", ") +
			"). Only plan bodies are checked; a spec or ADR write never contributes a data point. A rising 'refused' share means projects need to split plans sooner, or need a per-project plan_tokens_hard override.",
	}, []string{"outcome"})

	// The task-body render cache owns its own instruments (WL-222), so it is
	// built here rather than in NewServer: this is where the registerer is.
	s.mdcache = mdrender.NewCache(reg)
	reg.MustRegister(s.requests, s.durations, s.syncRuns, s.syncDuration, s.syncItems, s.assignments,
		s.cockpitProjections, s.cockpitRootCauseCalls, s.navigations, s.homeRenders, s.spaRequests, s.inboxRenders, s.progressWrites, s.progressFragmentRenders, s.taskTokens, s.authzDecisions, s.apiSessionRequests, s.refsDerived, s.refsNormalized, s.refRenames,
		s.approvalDecisions, s.approvalActs, s.approvalRequirements, s.approvalFlowApplies,
		s.crewChanges,
		s.milestoneChanges,
		s.referenceWrites,
		s.repoMappings,
		s.localMerges,
		s.eventSubscriberSeeks, s.eventStreamsActive, s.eventStreamEventsSent,
		s.eventStreamClosed, s.eventStreamRejected,
		s.progressStreamsActive, s.progressStreamFramesSent, s.eventStreamEventsWithheld,
		s.activityStreamsActive, s.activityStreamFramesSent, s.listExpansions,
		s.blobUploads, s.blobServes, s.posterExtractions, s.taskBlobRefs,
		s.blobGCRuns, s.blobGCObjects,
		s.kindAliasUses, s.deletes,
		s.overviewReads, s.costReads, s.deriveRuns,
		s.morningBriefRenders, s.briefReviews,
		s.githubCalls, s.mergeStatusPosts, s.probeReports, s.deliverableReports, s.projectActivityReads, s.deliveryLists, s.planBudgetChecks,
		s.deliverableVersions, s.publishGates,
		s.projectDocumentWrites, s.ideaWrites, s.intakeFlow, s.jumpCompletions)
	s.stageTransitions = newOutcomeCounter(reg, "worklode_stage_transitions_total",
		"Attempts to enter a stage of an investigation (WL-REQ-1602).", stageActOutcomes)
	s.projectCloses = newOutcomeCounter(reg, "worklode_project_closes_total",
		"Attempts to close an investigation (WL-REQ-1602).", stageActOutcomes)

	// Pre-initialise so alert expressions see 0, not no-data (as serve.go does
	// for the sweeper). listExpansions is deliberately left out: an absent
	// series is how "no client has ever asked for an expansion" reads, and a
	// test asserts the series is absent before the first expanded request.
	s.syncRuns.WithLabelValues("ok")
	s.syncRuns.WithLabelValues("error")
	for _, action := range []string{"assign", "unassign", "start", "stop"} {
		s.assignments.WithLabelValues(action)
	}
	for _, result := range []string{
		store.LocalMergeAdvanced, store.LocalMergeDuplicate, store.LocalMergeUnknownTask,
	} {
		s.localMerges.WithLabelValues(result)
	}
	for _, outcome := range []string{"ok", "not_found", "error"} {
		s.cockpitProjections.WithLabelValues("api", outcome)
	}
	// Every declared permission, so a permission that is never exercised
	// reads as a flat zero rather than as no-data — the difference between
	// "nobody tried" and "we are not measuring".
	for perm := range grants {
		for _, outcome := range []string{"allow", "deny"} {
			s.authzDecisions.WithLabelValues(string(perm), outcome)
		}
	}
	for _, outcome := range apiSessionRequestOutcomes {
		s.apiSessionRequests.WithLabelValues(outcome)
	}
	for _, kind := range refRenameKinds {
		for _, outcome := range refRenameOutcomes {
			s.refRenames.WithLabelValues(kind, outcome)
		}
	}
	for _, kind := range refsDeriveKinds {
		s.refsNormalized.WithLabelValues(kind)
		for _, outcome := range refsDeriveOutcomes {
			s.refsDerived.WithLabelValues(kind, outcome)
		}
	}
	for _, surface := range []string{"api"} {
		for _, action := range crewChangeActions {
			for _, outcome := range crewChangeOutcomes {
				s.crewChanges.WithLabelValues(surface, action, outcome)
			}
		}
	}
	for _, action := range milestoneChangeActions {
		for _, outcome := range milestoneChangeOutcomes {
			s.milestoneChanges.WithLabelValues(action, outcome)
		}
	}
	for _, rel := range referenceRels {
		for _, outcome := range []string{"ok", "error"} {
			s.referenceWrites.WithLabelValues(rel, outcome)
		}
	}
	for _, action := range repoMappingActions {
		for _, outcome := range repoMappingOutcomes {
			s.repoMappings.WithLabelValues(action, outcome)
		}
	}
	// All three Home modes, so "nobody has hit the empty state" reads as a
	// flat zero rather than as no-data.
	for _, mode := range homeRenderModes {
		s.homeRenders.WithLabelValues(mode)
	}
	// Both run board outcomes, so an instance with no live work anywhere
	// reads as a flat zero rather than as no-data.
	for _, outcome := range spaOutcomes {
		s.spaRequests.WithLabelValues(outcome)
	}
	// Both inbox outcomes, so an instance where nobody has anything waiting
	// on them reads as a flat zero rather than as no-data.
	for _, outcome := range inboxRenderOutcomes {
		s.inboxRenders.WithLabelValues(outcome)
	}
	// Every route/outcome pair, so a route nobody has exercised reads as a
	// flat zero rather than as no-data — the difference that matters for
	// "refused" is between none refused and none counted.
	for _, route := range progressWriteRoutes {
		for _, outcome := range progressWriteOutcomes {
			s.progressWrites.WithLabelValues(route, outcome)
		}
	}
	// Every fragment/outcome pair, so a fragment nobody has hit yet reads as
	// a flat zero rather than as no-data.
	for _, fragment := range progressFragments {
		for _, outcome := range progressFragmentOutcomes {
			s.progressFragmentRenders.WithLabelValues(fragment, outcome)
		}
	}
	for _, outcome := range taskTokenOutcomes {
		s.taskTokens.WithLabelValues(outcome)
	}
	// Every decision/outcome pair, so an instance where nobody has decided an
	// approval reads as a flat zero rather than as no-data — the difference
	// between "no decision was refused" and "refusals are not being counted".
	for _, decision := range approvalDecisionKinds {
		for _, outcome := range approvalDecisionOutcomes {
			s.approvalDecisions.WithLabelValues(decision, outcome)
		}
	}
	// Every act/outcome pair, for the same reason.
	for _, act := range approvalActKinds {
		for _, outcome := range approvalActOutcomes {
			s.approvalActs.WithLabelValues(act, outcome)
		}
	}
	// Both origins, so a project with no flow stamped reads as a flat zero
	// rather than as no-data.
	for _, origin := range approvalRequirementOrigins {
		s.approvalRequirements.WithLabelValues(origin)
	}
	// Every outcome, so an instance where nobody has applied a flow reads as a
	// flat zero rather than as no-data.
	for _, outcome := range approvalFlowApplyOutcomes {
		s.approvalFlowApplies.WithLabelValues(outcome)
	}
	// Both blob families in full, so an instance with no bucket configured
	// reads as a flat zero across every outcome rather than as no-data.
	for _, outcome := range blobUploadOutcomes {
		s.blobUploads.WithLabelValues(outcome)
	}
	for _, outcome := range blobServeOutcomes {
		s.blobServes.WithLabelValues(outcome)
	}
	for _, outcome := range posterExtractionOutcomes {
		s.posterExtractions.WithLabelValues(outcome)
	}
	for _, action := range taskBlobRefActions {
		s.taskBlobRefs.WithLabelValues(action)
	}
	for _, mode := range blobGCModes {
		for _, outcome := range blobGCOutcomes {
			s.blobGCRuns.WithLabelValues(mode, outcome)
		}
	}
	for _, action := range blobGCObjectActions {
		s.blobGCObjects.WithLabelValues(action)
	}
	// Every reachable entity/op/outcome combination, so an instance where
	// nobody has deleted anything reads as a flat zero rather than as no-data
	// — the difference between "no delete was refused" and "refusals are not
	// being counted". Undelete asks for no justification on either instance
	// (WL-REQ-117), so justification_required is unreachable there and would be a
	// permanently flat series claiming to mean something.
	for _, entity := range deleteEntities {
		for _, op := range deleteOps {
			for _, outcome := range deleteOutcomes {
				if op == opUndelete && outcome == deleteJustificationRequired {
					continue
				}
				s.deletes.WithLabelValues(entity, op, outcome)
			}
		}
	}
	for _, read := range costReadKinds {
		for _, outcome := range []string{"ok", "not_found", "error"} {
			s.costReads.WithLabelValues(read, outcome)
		}
	}
	// Every reachable read/outcome pair, so an instance nobody has asked for
	// an overview on reads as a flat zero rather than as no-data. no_graph is
	// not minted for the critical path: it is computed from the backbone and
	// cannot return ErrNoGraph, so the series would be permanently flat while
	// claiming to mean something.
	for _, read := range overviewReadKinds {
		for _, outcome := range overviewReadOutcomes {
			if outcome == overviewNoGraph && read == readCriticalPath {
				continue
			}
			s.overviewReads.WithLabelValues(read, outcome)
		}
	}
	// Both derivers in full, so an instance where nobody has run them reads
	// as a flat zero across every outcome rather than as no-data.
	for _, source := range deriveSources {
		for _, outcome := range deriveOutcomes {
			s.deriveRuns.WithLabelValues(source, outcome)
		}
	}
	// Every alias on every surface, because the whole point of this counter is
	// to prove nothing still sends the deprecated spelling before the alias is
	// dropped, and an absent series cannot prove that.
	for alias := range ns.DeprecatedTaskKinds {
		for _, surface := range kindAliasSurfaces {
			s.kindAliasUses.WithLabelValues(alias, surface)
		}
	}
	// All three brief render outcomes and all three review outcomes, so a
	// side nobody has hit yet reads as a flat zero rather than as no-data.
	for _, outcome := range morningBriefRenderOutcomes {
		s.morningBriefRenders.WithLabelValues(outcome)
	}
	for _, outcome := range briefReviewOutcomes {
		s.briefReviews.WithLabelValues(outcome)
	}
	// Every state (plus "invalid") and every result, so a state nobody has
	// reported yet reads as a flat zero rather than as no-data.
	for _, state := range append(append([]string{}, hooks.CatalogStates...), "invalid") {
		for _, result := range probeReportResults {
			s.probeReports.WithLabelValues(state, result)
		}
	}
	// Both surfaces in full, so a deployment where nobody has reported a
	// deliverable state by hand reads as a flat zero rather than as no-data.
	for _, source := range deliverableReportSources {
		for _, outcome := range deliverableReportOutcomes {
			s.deliverableReports.WithLabelValues(source, outcome)
		}
	}
	for _, outcome := range deliverableVersionOutcomes {
		s.deliverableVersions.WithLabelValues(outcome)
	}
	for _, outcome := range publishGateOutcomes {
		s.publishGates.WithLabelValues(outcome)
	}
	// All three outcomes, so an instance where nobody has written a plan yet
	// reads as a flat zero rather than as no-data.
	for _, outcome := range planBudgetCheckOutcomes {
		s.planBudgetChecks.WithLabelValues(outcome)
	}
	for _, op := range projectDocumentWriteOps {
		s.projectDocumentWrites.WithLabelValues(op)
	}
	for _, op := range ideaWriteOps {
		s.ideaWrites.WithLabelValues(op)
	}
	for _, action := range intakeActions {
		s.intakeFlow.WithLabelValues(action)
	}
	for _, stage := range store.JumpStages {
		for _, outcome := range jumpOutcomes {
			s.jumpCompletions.WithLabelValues(stage, outcome)
		}
	}
}

// A follow that has gone quiet reads identically whether the log is quiet or
// the commit horizon is stuck behind a long-running transaction: the stream
// keeps heartbeating either way (WL-RULE-179). This gauge is the difference —
// flat while events are still being recorded means the horizon is held back,
// and pg_stat_activity is the next place to look.
var eventLogHorizonDesc = prometheus.NewDesc(
	"worklode_event_log_horizon_id",
	"Highest event id below the commit horizon (pg_snapshot_xmin) at scrape time. A log position, not a count.",
	nil, nil)

// The pool is capped at 16 connections (store.Open) and shared by every
// request, including a Progress page follow that holds no connection between
// polls but still competes for one every second it is open
// (WL-REQ-1339). A rising worklode_db_wait_count_total, or wait_duration growing
// faster than requests can absorb, means ordinary requests are queuing for a
// connection — the thing an otherwise-trivial request taking seconds looks
// like from outside.
var (
	dbOpenConnsDesc = prometheus.NewDesc(
		"worklode_db_open_connections", "Connections currently open in the pool (in use plus idle).", nil, nil)
	dbInUseDesc = prometheus.NewDesc(
		"worklode_db_in_use_connections", "Connections currently checked out of the pool.", nil, nil)
	dbIdleDesc = prometheus.NewDesc(
		"worklode_db_idle_connections", "Connections open but not in use.", nil, nil)
	dbWaitCountDesc = prometheus.NewDesc(
		"worklode_db_wait_count_total", "Total connection requests that had to wait because the pool was at its cap.", nil, nil)
	dbWaitDurationDesc = prometheus.NewDesc(
		"worklode_db_wait_duration_seconds_total", "Total time spent waiting for a connection because the pool was at its cap.", nil, nil)
)

// dbStatsCollector exposes the connection pool's own counters (database/sql
// tracks them; nothing here queries Postgres) at scrape time.
type dbStatsCollector struct {
	stats func() sql.DBStats
}

func (c *dbStatsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- dbOpenConnsDesc
	ch <- dbInUseDesc
	ch <- dbIdleDesc
	ch <- dbWaitCountDesc
	ch <- dbWaitDurationDesc
}

func (c *dbStatsCollector) Collect(ch chan<- prometheus.Metric) {
	st := c.stats()
	ch <- prometheus.MustNewConstMetric(dbOpenConnsDesc, prometheus.GaugeValue, float64(st.OpenConnections))
	ch <- prometheus.MustNewConstMetric(dbInUseDesc, prometheus.GaugeValue, float64(st.InUse))
	ch <- prometheus.MustNewConstMetric(dbIdleDesc, prometheus.GaugeValue, float64(st.Idle))
	ch <- prometheus.MustNewConstMetric(dbWaitCountDesc, prometheus.CounterValue, float64(st.WaitCount))
	ch <- prometheus.MustNewConstMetric(dbWaitDurationDesc, prometheus.CounterValue, st.WaitDuration.Seconds())
}

// eventHorizonCollector reads the horizon at scrape time, in the same mould as
// eventbus's lag collector: a bounded timeout, and an invalid metric on
// failure so a scrape error surfaces instead of a stale zero.
type eventHorizonCollector struct {
	horizonID func(context.Context) (int64, error)
}

func (c *eventHorizonCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- eventLogHorizonDesc
}

func (c *eventHorizonCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	id, err := c.horizonID(ctx)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(eventLogHorizonDesc, err)
		return
	}
	ch <- prometheus.MustNewConstMetric(eventLogHorizonDesc, prometheus.GaugeValue, float64(id))
}

// observeSkillSync records one sync pass, called from both syncOnce
// (background) and the admin sync handler. A partial failure still carries a
// summary of what landed before the error, so items are recorded on both
// paths (WL-REQ-32).
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeSkillSync(sum skillsync.Summary, err error, d time.Duration) {
	if s.syncDuration == nil {
		return
	}
	s.syncDuration.Observe(d.Seconds())
	result := "ok"
	if err != nil {
		result = "error"
	}
	s.syncRuns.WithLabelValues(result).Inc()
	for action, n := range map[string]int{
		"synced":  sum.Synced,
		"changed": sum.Changed,
		"deleted": sum.Deleted,
	} {
		s.syncItems.WithLabelValues(action).Add(float64(n))
	}
}

// initNavMetrics pre-initialises the navigation series for every destination
// the registered routes wrap (see navWrap), so one nobody has
// asked for yet reports zero rather than being absent from the scrape. Called
// from NewServer once registerRoutes has returned — not from inside it, where
// a route registered below the call would silently lose its zero-series.
// Nil-safe like the observers, for tests that build a *server directly.
func (s *server) initNavMetrics() {
	if s.navigations == nil {
		return
	}
	for _, destination := range s.navDestinations {
		for _, outcome := range []string{"ok", "not_found", "error", "rejected"} {
			s.navigations.WithLabelValues(destination, outcome)
		}
	}
}

// observeAssignment records one assignment action (assign, unassign, start,
// stop). Called on success only.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeAssignment(action string) {
	if s.assignments == nil {
		return
	}
	s.assignments.WithLabelValues(action).Inc()
}

// crewChangeActions are every action label worklode_crew_changes_total
// carries: the two membership mutations WL-REQ-123 defines, the invitation
// acts and the lead handoff acts (WL-REQ-1605).
var crewChangeActions = []string{"add", "remove", "invite", "link", "withdraw",
	"handoff_request", "handoff_accept", "handoff_authorize", "handoff_cancel"}

// crewChangeOutcomes are every outcome label worklode_crew_changes_total
// carries, pre-initialised so an instance where nobody has changed a Crew
// reads as a flat zero rather than as no-data.
var crewChangeOutcomes = []string{"ok", "rejected", "error"}

// crewOutcome classifies a Crew change error for the
// worklode_crew_changes_total outcome label. A refused change — an unknown
// actor, a role already held, a second lead, a member who still owns open
// work, the lead, a closed project — is "rejected": it is the caller's input
// or the project's state, not a fault.
func crewOutcome(err error) string {
	if err == nil {
		return "ok"
	}
	for _, refusal := range []error{store.ErrNotFound, store.ErrInvalidInput, store.ErrForbidden, store.ErrStaleRevision, store.ErrProjectClosed} {
		if errors.Is(err, refusal) {
			return "rejected"
		}
	}
	return "error"
}

// observeCrewChange records one attempted Crew membership change, called
// exactly once per attempt from the JSON API handlers (surface="api").
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeCrewChange(surface, action, outcome string) {
	if s.crewChanges == nil {
		return
	}
	s.crewChanges.WithLabelValues(surface, action, outcome).Inc()
}

// milestoneChangeActions and milestoneChangeOutcomes are every label
// worklode_milestone_changes_total carries, pinned by the milestones plan and
// pre-initialised so an instance where nobody has touched a milestone reads
// as a flat zero rather than as no-data. task_attach and deliverable_attach
// belong to the attach mutations that land alongside this counter.
var (
	milestoneChangeActions  = []string{"create", "delete", "delete_cascade", "task_attach", "deliverable_attach"}
	milestoneChangeOutcomes = []string{"ok", "rejected", "error"}
)

// observeMilestoneChange records one attempted milestone change, called
// exactly once per attempt with the error the attempt returned. A refused
// change — a blank or over-long title, an unknown project, a child in another
// project — is "rejected": the caller's input, not a fault.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeMilestoneChange(action string, err error) {
	if s.milestoneChanges == nil {
		return
	}
	outcome := "ok"
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrInvalidInput),
		errors.Is(err, store.ErrProcess), errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrProjectClosed):
		outcome = "rejected"
	default:
		outcome = "error"
	}
	s.milestoneChanges.WithLabelValues(action, outcome).Inc()
}

// referenceRels are every rel label worklode_reference_writes_total carries:
// the entity_edges vocabulary (WL-REQ-122, store.referenceShapes), pinned here so
// an instance where nobody has declared a reference of a given rel reads as a
// flat zero rather than as no-data. A rel outside this list (a caller's typo,
// refused as ErrInvalidInput before the write reaches the table) is folded
// into "unknown" so the label stays bounded regardless of what a caller
// sends.
var referenceRels = []string{"depends_on", "seeded_by"}

// observeReferenceWrite records one attempted reference write, called
// exactly once per POST /api/v1/references attempt with the rel it was
// attempted for and the error the attempt returned.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeReferenceWrite(rel string, err error) {
	if s.referenceWrites == nil {
		return
	}
	known := false
	for _, r := range referenceRels {
		if r == rel {
			known = true
			break
		}
	}
	if !known {
		rel = "unknown"
	}
	outcome := "ok"
	if err != nil {
		outcome = "error"
	}
	s.referenceWrites.WithLabelValues(rel, outcome).Inc()
}

// repoMappingActions are every action label worklode_repo_mapping_changes_total
// carries: the three mutations `lode project repo` offers.
var repoMappingActions = []string{"add", "edit", "remove"}

// repoMappingOutcomes are every outcome label
// worklode_repo_mapping_changes_total carries, pre-initialised so an instance
// where nobody has touched a mapping reads as a flat zero rather than as
// no-data.
var repoMappingOutcomes = []string{"ok", "rejected", "error"}

// repoMappingOutcome classifies a mapping-change error for the outcome label.
// An unmapped repo, a repo already taken, an unusable done_state: all the
// caller's input, so "rejected", not a fault.
func repoMappingOutcome(err error) string {
	if err == nil {
		return "ok"
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrInvalidInput) ||
		errors.Is(err, store.ErrRepoTaken) {
		return "rejected"
	}
	return "error"
}

// observeRepoMapping records one attempted project/repo mapping change,
// called exactly once per attempt. Nil-safe: tests build a *server directly
// without initMetrics.
func (s *server) observeRepoMapping(action, outcome string) {
	if s.repoMappings == nil {
		return
	}
	s.repoMappings.WithLabelValues(action, outcome).Inc()
}

// recordLocalMerge records the result of one task named in a local merge
// report. Nil-safe: tests build a *server directly without initMetrics.
func (s *server) recordLocalMerge(result string) {
	if s.localMerges == nil {
		return
	}
	s.localMerges.WithLabelValues(result).Inc()
}

// cockpitOutcome classifies an assembleProjectCockpit error for the
// worklode_cockpit_projection_requests_total outcome label.
func cockpitOutcome(err error) string {
	if err == nil {
		return "ok"
	}
	if errors.Is(err, store.ErrNotFound) {
		return "not_found"
	}
	return "error"
}

// observeCockpitProjection records one attempted cockpit projection assembly,
// called once per attempt by the JSON API handler, the only surface left.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeCockpitProjection(err error) {
	if s.cockpitProjections == nil {
		return
	}
	s.cockpitProjections.WithLabelValues("api", cockpitOutcome(err)).Inc()
}

// observeCockpitRootCauses records one project cockpit assembly's rootCauses
// call count (WL-840). Nil-safe: tests build a *server directly without
// initMetrics.
func (s *server) observeCockpitRootCauses(calls int) {
	if s.cockpitRootCauseCalls == nil {
		return
	}
	s.cockpitRootCauseCalls.Observe(float64(calls))
}

// observeNavigation records one request navWrap counts, by destination and
// outcome (navOutcome, from the response status).
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeNavigation(destination, outcome string) {
	if s.navigations == nil {
		return
	}
	s.navigations.WithLabelValues(destination, outcome).Inc()
}

// The three Home modes (see getHome), which are also this metric's only label
// values. model.HomeResponse.Mode carries the same string to the page.
const (
	homeModeActor = "actor"
	homeModeOpen  = "open"
	homeModeEmpty = "empty"
)

var homeRenderModes = []string{homeModeActor, homeModeOpen, homeModeEmpty}

// observeHomeRender records one Home read, by mode.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeHomeRender(mode string) {
	if s.homeRenders == nil {
		return
	}
	s.homeRenders.WithLabelValues(mode).Inc()
}

// apiSessionRequestOutcomes are the bounded label values of
// worklode_api_session_requests_total.
var apiSessionRequestOutcomes = []string{
	"allowed", "unauthenticated", "forbidden", "session_required",
	"refused_origin", "refused_header", "refused_content_type", "refused_actor",
}

// The SPA handler's outcomes (spa.go): "page" for the shell, "asset"/
// "asset_not_found" for /static/.
const (
	spaPage          = "page"
	spaAsset         = "asset"
	spaAssetNotFound = "asset_not_found"
)

var spaOutcomes = []string{spaPage, spaAsset, spaAssetNotFound}

// observeSPA records one SPA-handler outcome. Nil-safe: tests build a
// *server directly without initMetrics.
func (s *server) observeSPA(outcome string) {
	if s.spaRequests == nil {
		return
	}
	s.spaRequests.WithLabelValues(outcome).Inc()
}

// The inbox's two outcomes (see inbox.go's getInbox), which are also
// this metric's only label values: "empty" when assembleInbox found nothing
// waiting (including the signed-out case, which never calls it), "rendered"
// otherwise.
const (
	inboxRenderEmpty    = "empty"
	inboxRenderRendered = "rendered"
)

var inboxRenderOutcomes = []string{inboxRenderEmpty, inboxRenderRendered}

// observeInboxRender records one inbox read, by outcome. Nil-safe:
// tests build a *server directly without initMetrics.
func (s *server) observeInboxRender(outcome string) {
	if s.inboxRenders == nil {
		return
	}
	s.inboxRenders.WithLabelValues(outcome).Inc()
}

// observeAuthz records one authorization decision, called exactly once per
// guarded request from apiGuard (API) and webGuard (web). permPublic never
// reaches an enforcement point, so it never appears as a label value.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeAuthz(perm Permission, d Decision) {
	if s.authzDecisions == nil {
		return
	}
	outcome := "deny"
	if d.Allowed {
		outcome = "allow"
	}
	s.authzDecisions.WithLabelValues(string(perm), outcome).Inc()
}

// observeAPISessionRequest records one apiGuard outcome (WL-REQ-1307).
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeAPISessionRequest(outcome string) {
	if s.apiSessionRequests == nil {
		return
	}
	s.apiSessionRequests.WithLabelValues(outcome).Inc()
}

// approvalDecisionKinds and approvalDecisionOutcomes are the bounded label
// values of worklode_approval_decisions_total. decisionInvalid stands for
// both a submission whose decision was not one of the three and one refused
// before a decision could be read (a cross-origin POST, an unreadable body).
var (
	approvalDecisionKinds    = []string{"approve", "request_changes", "reject", decisionInvalid}
	approvalDecisionOutcomes = []string{"resolved", "repeated", "refused_self", "refused_role",
		"refused_prior", "refused_stale", "forbidden", "refused_process",
		"no_revision", "conflict", "not_found", "invalid", "error"}
)

// approvalActKinds and approvalActOutcomes are the bounded label values of
// worklode_approval_acts_total: WL-REQ-124's impact note, and withdrawing a
// sign-off that was asked for by hand. decisionInvalid
// stands for a submission refused before the act could run; "refused" is the
// store declining the act itself.
var (
	approvalActKinds    = []string{"note", "withdraw"}
	approvalActOutcomes = []string{"recorded", "conflict", "not_found",
		"refused", decisionInvalid, "error"}
)

// observeApprovalAct records one non-decision act on an approval. Nil-safe:
// tests build a *server directly without initMetrics.
func (s *server) observeApprovalAct(act, outcome string) {
	if s.approvalActs == nil {
		return
	}
	s.approvalActs.WithLabelValues(act, outcome).Inc()
}

// approvalActOutcome classifies a SetImpactNote or WithdrawSignOff error for
// the outcome label, mirroring approvalActAPIErr's status mapping.
func approvalActOutcome(err error) string {
	switch {
	case err == nil:
		return "recorded"
	case errors.Is(err, store.ErrNotFound):
		return "not_found"
	case errors.Is(err, store.ErrApprovalResolved), errors.As(err, new(*store.ChangedError)):
		return "conflict"
	case errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrSelfApproval),
		errors.Is(err, store.ErrProcess), errors.Is(err, store.ErrProjectClosed):
		return "refused"
	case errors.Is(err, store.ErrInvalidInput):
		return decisionInvalid
	default:
		return "error"
	}
}

// decisionInvalid is the decision label for a submission that named no valid
// decision, and the outcome label for refusing it.
const decisionInvalid = "invalid"

// observeApprovalDecision records one submitted approval decision, called
// exactly once per decide request that reaches a decide handler.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeApprovalDecision(decision, outcome string) {
	if s.approvalDecisions == nil {
		return
	}
	s.approvalDecisions.WithLabelValues(decision, outcome).Inc()
}

// approvalDecisionOutcome classifies a DecideApproval error for the outcome
// label, mirroring approvalActAPIErr's status mapping. "refused_process" is a
// decision the process does not take now, a closed project included.
func approvalDecisionOutcome(err error) string {
	switch {
	case err == nil:
		return "resolved"
	case errors.As(err, new(*store.AlreadyDecidedError)):
		return "repeated"
	case errors.Is(err, store.ErrNotFound):
		return "not_found"
	case errors.Is(err, store.ErrApprovalResolved), errors.Is(err, store.ErrKeyTaken),
		errors.Is(err, store.ErrStaleRevision), errors.As(err, new(*store.ChangedError)):
		return "conflict"
	case errors.Is(err, store.ErrSelfApproval):
		return "refused_self"
	case errors.Is(err, store.ErrNotQualified):
		return "refused_role"
	case errors.Is(err, store.ErrNotPriorApprover):
		return "refused_prior"
	case errors.Is(err, store.ErrNoRevision):
		return "no_revision"
	case errors.Is(err, store.ErrProcess), errors.Is(err, store.ErrProjectClosed):
		return "refused_process"
	case errors.Is(err, store.ErrForbidden):
		return "forbidden"
	case errors.Is(err, store.ErrInvalidInput):
		return decisionInvalid
	default:
		return "error"
	}
}

// approvalRequirementOrigins bounds worklode_approval_requirements_total's one
// label: "flow" is a row the project's stamped flow demanded, "adhoc" a row
// somebody asked for by hand.
var approvalRequirementOrigins = []string{originFlow, originAdhoc}

const (
	originFlow  = "flow"
	originAdhoc = "adhoc"
)

// observeApprovalRequirements adds n materialized approval rows to the named
// origin. Called with what the store actually inserted, so a re-materialization
// that hit the idempotency key adds nothing.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeApprovalRequirements(origin string, n int) {
	if s.approvalRequirements == nil || n == 0 {
		return
	}
	s.approvalRequirements.WithLabelValues(origin).Add(float64(n))
}

// flowApply* bound worklode_approval_flow_applied_total's one label:
// "applied" is a stamped project, "unknown_flow" a name the instance's flow
// configuration does not define, "error" anything that refused the write.
const (
	flowApplyApplied = "applied"
	flowApplyUnknown = "unknown_flow"
	flowApplyError   = "error"
)

var approvalFlowApplyOutcomes = []string{flowApplyApplied, flowApplyUnknown, flowApplyError}

// observeApprovalFlowApply records one POST
// /api/v1/projects/{id}/approval-flow, called exactly once per request that
// reaches the handler.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeApprovalFlowApply(outcome string) {
	if s.approvalFlowApplies == nil {
		return
	}
	s.approvalFlowApplies.WithLabelValues(outcome).Inc()
}

// progressWriteRoutes and progressWriteOutcomes bound
// worklode_progress_writes_total's two labels. The routes are WL-REQ-1341's write
// table plus publish (the task and plan pages' Publish); the outcomes are the gate's one ("refused") plus the three a write
// handler reports for itself.
var (
	progressWriteRoutes   = []string{"accept", "plan", "rally/add", "rally/confirm", "rally/discard", "merge", "publish"}
	progressWriteOutcomes = []string{"ok", "refused", "conflict", "error"}
)

// observeProgressWrite records one Progress page write, called once per POST:
// by beginProgressWrite when it answers the request itself, by the handler
// otherwise.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeProgressWrite(route, outcome string) {
	if s.progressWrites == nil {
		return
	}
	s.progressWrites.WithLabelValues(route, outcome).Inc()
}

// progressFragments and progressFragmentOutcomes bound
// worklode_progress_fragment_renders_total's two labels: the two fragment
// routes WL-REQ-1339 adds, and the outcomes a GET on either of them can report.
var (
	progressFragments        = []string{"spec", "summary"}
	progressFragmentOutcomes = []string{"ok", "not_found", "error"}
)

// observeProgressFragmentRender records one Progress page fragment request,
// called once per GET on either route in progress.go.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeProgressFragmentRender(fragment, outcome string) {
	if s.progressFragmentRenders == nil {
		return
	}
	s.progressFragmentRenders.WithLabelValues(fragment, outcome).Inc()
}

// taskTokenOutcomes bounds worklode_task_tokens_total's one label.
var taskTokenOutcomes = []string{"ok", "not_found", "refused", "error"}

// observeTaskToken records one POST /tasks/{id}/tokens, by outcome.
// Nil-safe like every observer here.
func (s *server) observeTaskToken(outcome string) {
	if s.taskTokens == nil {
		return
	}
	s.taskTokens.WithLabelValues(outcome).Inc()
}

// observeGitHubCall records one GitHub API call worklode makes itself, by
// operation. Counted per attempt, so a failing GitHub still shows the call
// rate. Nil-safe: tests build a *server directly without
// initMetrics.
func (s *server) observeGitHubCall(op string) {
	if s.githubCalls == nil {
		return
	}
	s.githubCalls.WithLabelValues(op).Inc()
}

// mergeStatusOutcomes bounds worklode_merge_status_posts_total's outcome label:
// the state posted, or "error" when GitHub did not take it.
var mergeStatusOutcomes = []string{"success", "pending", "error"}

// observeMergeStatus records one attempt to post a merge status. Nil-safe, like
// observeGitHubCall.
func (s *server) observeMergeStatus(outcome string) {
	if s.mergeStatusPosts == nil {
		return
	}
	s.mergeStatusPosts.WithLabelValues(outcome).Inc()
}

// probeReportResults bounds worklode_probe_reports_total's result label:
// "invalid" is a payload that failed validation (bad state, blank
// dedupe_key) before RecordEvent ever ran, "refused" a person's report about
// an investigation whose plan they may not change.
var probeReportResults = []string{"ok", "duplicate", "unrouted", "refused", "invalid", "error"}

// observeProbeReport records one POST /api/v1/artifact-reports attempt, by
// state (one of hooks.CatalogStates, or "invalid") and result.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeProbeReport(state, result string) {
	if s.probeReports == nil {
		return
	}
	s.probeReports.WithLabelValues(state, result).Inc()
}

// deliverableReportSources and deliverableReportOutcomes bound
// worklode_deliverable_reports_total's two labels: the two surfaces a person
// reports from, and what came of the attempt.
var (
	deliverableReportSources  = []string{"cli", "web"}
	deliverableReportOutcomes = []string{"reported", "refused", "invalid", "not_found", "error"}
)

// deliverableReportOutcome classifies a ReportDeliverableState error for the
// outcome label. A state outside the CHECK set and an unknown deliverable are
// the caller's input, not a fault; "refused" is the publish gate, a closed
// project, or somebody outside an investigation's Crew.
func deliverableReportOutcome(err error) string {
	switch {
	case err == nil:
		return "reported"
	case errors.Is(err, store.ErrNotFound):
		return "not_found"
	case errors.Is(err, store.ErrProcess), errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrProjectClosed):
		return "refused"
	case errors.Is(err, store.ErrInvalidInput):
		return "invalid"
	default:
		return "error"
	}
}

// observeDeliverableReport records one attempted user report of a
// deliverable's state, called exactly once per attempt from the JSON handler
// (source "cli") and the cockpit's row form (source "web").
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeDeliverableReport(source, outcome string) {
	if s.deliverableReports == nil {
		return
	}
	s.deliverableReports.WithLabelValues(source, outcome).Inc()
}

// projectDocumentWriteOps bounds worklode_project_documents_writes_total's
// one label.
var projectDocumentWriteOps = []string{"create", "update", "delete"}

// observeProjectDocumentWrite counts one successful register write. Nil-safe.
func (s *server) observeProjectDocumentWrite(op string) {
	if s.projectDocumentWrites == nil {
		return
	}
	s.projectDocumentWrites.WithLabelValues(op).Inc()
}

// ideaWriteOps bounds worklode_ideas_writes_total's one label.
var ideaWriteOps = []string{"create", "update", "share", "delete", "litmus", "pre_research"}

var jumpOutcomes = []string{"ok", "empty", "error"}

// observeJump counts one completion request. Nil-safe.
func (s *server) observeJump(stage, outcome string) {
	if s.jumpCompletions == nil {
		return
	}
	s.jumpCompletions.WithLabelValues(stage, outcome).Inc()
}

// observeIdeaWrite counts one successful ideas write. Nil-safe.
func (s *server) observeIdeaWrite(op string) {
	if s.ideaWrites == nil {
		return
	}
	s.ideaWrites.WithLabelValues(op).Inc()
}

// planBudgetCheckOutcomes bounds worklode_plan_budget_checks_total's one
// label (S6, S19): "ok" is a plan body under the soft budget (or any
// non-plan write, which checkPlanBudget never measures and so never
// observes), "warn" is over the soft budget but at or under the hard
// ceiling, "refused" is over the hard ceiling.
const (
	planBudgetCheckOK      = "ok"
	planBudgetCheckWarn    = "warn"
	planBudgetCheckRefused = "refused"
)

var planBudgetCheckOutcomes = []string{planBudgetCheckOK, planBudgetCheckWarn, planBudgetCheckRefused}

// observePlanBudgetCheck records one checkPlanBudget call that actually
// measured a body (kind == "plan"), by outcome.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observePlanBudgetCheck(outcome string) {
	if s.planBudgetChecks == nil {
		return
	}
	s.planBudgetChecks.WithLabelValues(outcome).Inc()
}

// observeEventSubscriberSeek records one successful admin seek of a
// subscriber's offsets. Called on success only, matching observeAssignment.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeEventSubscriberSeek(subscriber string) {
	if s.eventSubscriberSeeks == nil {
		return
	}
	s.eventSubscriberSeeks.WithLabelValues(subscriber).Inc()
}

// observeEventStreamOpen and observeEventStreamClose bracket one open
// follow; eventstream.go pairs them with a defer so a panicking handler still
// decrements.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeEventStreamOpen(stream string) {
	if s.eventStreamsActive == nil {
		return
	}
	s.eventStreamsActive.WithLabelValues(stream).Inc()
}

func (s *server) observeEventStreamClose(stream string) {
	if s.eventStreamsActive == nil {
		return
	}
	s.eventStreamsActive.WithLabelValues(stream).Dec()
}

// observeEventStreamSent records n frames pushed to one follower, called
// once per flushed batch rather than once per frame.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeEventStreamSent(stream string, n int) {
	if s.eventStreamEventsSent == nil {
		return
	}
	s.eventStreamEventsSent.WithLabelValues(stream).Add(float64(n))
}

// observeEventStreamClosed records why one follow ended, one of
// streamCloseReasons.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeEventStreamClosed(stream, reason string) {
	if s.eventStreamClosed == nil {
		return
	}
	s.eventStreamClosed.WithLabelValues(stream, reason).Inc()
}

// eventStreams is the bounded stream label: the event log follow and the
// Progress page follow.
var eventStreams = []string{"log", "progress"}

// streamCloseReasons is the bounded reason label of
// worklode_event_stream_closed_total: the client hung up, its buffer
// overflowed (WL-REQ-1919), its subject was revoked (WL-RULE-1918), the
// server shut down, or a read or write failed.
var streamCloseReasons = []string{"client", "overflow", "revoked", "shutdown", "error"}

// observeEventStreamRejected records one stream request refused over the
// per-actor limit (WL-REQ-1917).
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeEventStreamRejected(stream string) {
	if s.eventStreamRejected == nil {
		return
	}
	s.eventStreamRejected.WithLabelValues(stream).Inc()
}

// observeEventStreamWithheld records n events visibility kept from one
// stream's subject in one poll.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeEventStreamWithheld(stream string, n int) {
	if s.eventStreamEventsWithheld == nil || n == 0 {
		return
	}
	s.eventStreamEventsWithheld.WithLabelValues(stream).Add(float64(n))
}

// observeProgressStreamOpen and observeProgressStreamClose bracket one open
// Progress page follow, the same way observeEventStreamOpen/Close do for the
// log stream; progress.go pairs them with a defer.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeProgressStreamOpen() {
	if s.progressStreamsActive == nil {
		return
	}
	s.progressStreamsActive.Inc()
}

func (s *server) observeProgressStreamClose() {
	if s.progressStreamsActive == nil {
		return
	}
	s.progressStreamsActive.Dec()
}

// observeProgressStreamFrames records n frames pushed to one follower, called
// once per flushed batch rather than once per frame.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeProgressStreamFrames(n int) {
	if s.progressStreamFramesSent == nil {
		return
	}
	s.progressStreamFramesSent.Add(float64(n))
}

// The Activity follow's three observers, the same shape as the Progress
// follow's above (WL-REQ-1237).
func (s *server) observeActivityStreamOpen() {
	if s.activityStreamsActive == nil {
		return
	}
	s.activityStreamsActive.Inc()
}

func (s *server) observeActivityStreamClose() {
	if s.activityStreamsActive == nil {
		return
	}
	s.activityStreamsActive.Dec()
}

func (s *server) observeActivityStreamFrames(n int) {
	if s.activityStreamFramesSent == nil {
		return
	}
	s.activityStreamFramesSent.Add(float64(n))
}

// observeListExpansion records one expanded list request. Nil-safe: tests
// build a *server directly without initMetrics.
func (s *server) observeListExpansion(endpoint, expansion string) {
	if s.listExpansions == nil {
		return
	}
	s.listExpansions.WithLabelValues(endpoint, expansion).Inc()
}

// blobUploadOutcomes and blobServeOutcomes are the complete, bounded label
// sets for the two blob families. They are enumerated here rather than being
// whatever the handlers happen to pass, so the label stays a closed set and
// initMetrics can pre-initialise every series.
var (
	blobUploadOutcomes = []string{
		"stored",        // new bytes written to the bucket and indexed
		"deduplicated",  // the hash was already known; no object write
		"too_large",     // over maxBlobBytes
		"empty",         // zero-length payload
		"unconfigured",  // no bucket on this instance
		"storage_error", // the object store refused the PUT
		"error",         // spool, rewind, index, or body-read failure
	}
	blobServeOutcomes = []string{
		"redirect",      // 302 to a presigned URL
		"not_found",     // no such hash in the index
		"unconfigured",  // no bucket on this instance
		"storage_error", // presign failed, or the index read did
	}
	// posterExtractionOutcomes is the complete, bounded label set for
	// worklode_video_poster_extractions_total.
	posterExtractionOutcomes = []string{
		"stored",        // a frame decoded and was indexed as its own blob
		"deduplicated",  // the same frame was already a known blob
		"unavailable",   // no ffmpeg in this image
		"failed",        // ffmpeg ran and could not produce a frame
		"storage_error", // the object store refused the PUT
		"error",         // indexing the poster failed
	}
	// taskBlobRefActions is the complete, bounded label set for
	// worklode_task_blob_refs_total.
	taskBlobRefActions = []string{"attached", "detached"}
	// blobGCModes and blobGCOutcomes are the complete, bounded label sets for
	// worklode_blob_gc_runs_total.
	blobGCModes    = []string{"dry_run", "apply"}
	blobGCOutcomes = []string{"ok", "error"}
	// blobGCObjectActions is the complete, bounded label set for
	// worklode_blob_gc_objects_total: what sweep 1 found (unreferenced) and
	// what sweep 2 found (orphan), plus how many of either were actually
	// deleted outside dry-run.
	blobGCObjectActions = []string{"unreferenced", "orphan", "deleted"}
)

// observeBlobUpload records one POST /api/v1/blobs, called exactly once on
// every exit path of uploadBlob. Nil-safe: tests build a *server directly
// without initMetrics.
func (s *server) observeBlobUpload(outcome string) {
	if s.blobUploads == nil {
		return
	}
	s.blobUploads.WithLabelValues(outcome).Inc()
}

// observeBlobServe records one GET /blob/{hash}, called exactly once on every
// exit path of serveBlob. A refusal by eitherGuard is deliberately not
// counted here — the request never reached the handler, and
// worklode_authz_decisions_total is where a denial belongs.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeBlobServe(outcome string) {
	if s.blobServes == nil {
		return
	}
	s.blobServes.WithLabelValues(outcome).Inc()
}

// observePosterExtraction records one attempt to extract a poster frame from
// an uploaded video, called exactly once on every exit path of storePoster.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observePosterExtraction(outcome string) {
	if s.posterExtractions == nil {
		return
	}
	s.posterExtractions.WithLabelValues(outcome).Inc()
}

// observeTaskBlobRef records one attach or detach of a task's explicit blob
// reference. Called on the success path of attachTaskBlob and detachTaskBlob
// only. Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeTaskBlobRef(action string) {
	if s.taskBlobRefs == nil {
		return
	}
	s.taskBlobRefs.WithLabelValues(action).Inc()
}

// observeBlobGCRun records one GC sweep's mode and outcome. Called exactly
// once per invocation of blobGC. Nil-safe: tests build a *server directly
// without initMetrics.
func (s *server) observeBlobGCRun(dryRun bool, outcome string) {
	if s.blobGCRuns == nil {
		return
	}
	mode := "apply"
	if dryRun {
		mode = "dry_run"
	}
	s.blobGCRuns.WithLabelValues(mode, outcome).Inc()
}

// observeBlobGCObjects adds n to the named action's count. Nil-safe: tests
// build a *server directly without initMetrics.
func (s *server) observeBlobGCObjects(action string, n int) {
	if s.blobGCObjects == nil || n == 0 {
		return
	}
	s.blobGCObjects.WithLabelValues(action).Add(float64(n))
}

// The complete, bounded label sets for worklode_deletes_total. The
// entity id is deliberately not a label: it is unbounded, and which rows were
// deleted is a question for the events log, not for a counter.
var (
	deleteEntities = []string{entityTask, entityDoc}
	deleteOps      = []string{opDelete, opUndelete}
	deleteOutcomes = []string{deleteOK, deleteJustificationRequired, deleteNotFound, deleteError}
)

const (
	entityTask = "task"
	entityDoc  = "doc"

	opDelete   = "delete"
	opUndelete = "undelete"

	deleteOK                    = "ok"
	deleteJustificationRequired = "justification_required"
	deleteNotFound              = "not_found"
	deleteError                 = "error"
)

// observeDelete records one delete or undelete attempt. It is called once on
// every path that reached a decision about the row — including the
// prod-instance refusal, which is an outcome of the delete op and not an
// absence of one. A request that never got that far, because its body or its
// id would not parse, is counted by the HTTP middleware as the 400 it is and
// not here: it named no delete to have an outcome.
//
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeDelete(entity, op, outcome string) {
	if s.deletes == nil {
		return
	}
	s.deletes.WithLabelValues(entity, op, outcome).Inc()
}

// The complete, bounded label sets for worklode_overview_reads_total
// (WL-SPEC-82). The project filter is deliberately not a label: it is caller-chosen
// and unbounded, and which project someone looked at is a question for the
// access log, not for a counter.
var (
	overviewReadKinds    = []string{readDrift, readGaps, readCriticalPath, readBoard}
	overviewReadOutcomes = []string{overviewOK, overviewNoGraph, overviewErrored}
)

const (
	readDrift        = "drift"
	readGaps         = "gaps"
	readCriticalPath = "critical_path"
	readBoard        = "board"

	overviewOK      = "ok"
	overviewNoGraph = "no_graph"
	overviewErrored = "error"
)

// The read label of worklode_cost_reads_total.
const (
	readSetups      = "setups"
	readMergedTasks = "merged_tasks"
)

var costReadKinds = []string{readSetups, readMergedTasks}

// observeCostRead records one read of the setup recommendations or the merged
// tasks' cost. Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeCostRead(read string, err error) {
	if s.costReads == nil {
		return
	}
	s.costReads.WithLabelValues(read, cockpitOutcome(err)).Inc()
}

// overviewOutcome classifies an internal/overview error for the
// worklode_overview_reads_total outcome label. An unconfigured graph is its
// own outcome and not an error: the deployment has no endpoint, which is a
// standing fact about the instance rather than a failure of the request.
func overviewOutcome(err error) string {
	switch {
	case err == nil:
		return overviewOK
	case errors.Is(err, overview.ErrNoGraph):
		return overviewNoGraph
	default:
		return overviewErrored
	}
}

// observeOverviewRead records one WL-SPEC-82 read, called exactly once on every
// exit path of each of overviewReadKinds' handlers.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeOverviewRead(read, outcome string) {
	if s.overviewReads == nil {
		return
	}
	s.overviewReads.WithLabelValues(read, outcome).Inc()
}

// The complete, bounded label sets for worklode_derive_runs_total. The graph
// IRI is not a label: it is one per source, so it would say nothing the
// source does not, and it would stop being bounded the day a deriver derives
// a graph per repo.
var (
	deriveSources  = []string{deriveDeploy, derivePRAffects}
	deriveOutcomes = []string{deriveWritten, deriveSkipped, deriveRefusedEmpty, deriveErrored}
)

const (
	deriveDeploy    = "deploy"
	derivePRAffects = "pr-affects"

	deriveWritten      = "written"       // the graph was replaced
	deriveSkipped      = "skipped"       // the content hash matched; no write
	deriveRefusedEmpty = "refused_empty" // derive.ErrWouldEmptyGraph
	deriveErrored      = "error"         // input read or PUT failed
)

// deriveOutcome classifies one derive.Run for the worklode_derive_runs_total
// outcome label. refused_empty is separated from error because it is the
// guard doing its job — a deriver produced nothing and was stopped from
// replacing a populated graph — and its rate is the one worth alerting on.
func deriveOutcome(res model.DeriveResult, err error) string {
	switch {
	case errors.Is(err, derive.ErrWouldEmptyGraph):
		return deriveRefusedEmpty
	case err != nil:
		return deriveErrored
	case res.Skipped:
		return deriveSkipped
	default:
		return deriveWritten
	}
}

// observeDeriveRun records one deriver's run, called once per deriver rather
// than once per POST /api/v1/derive: a request runs both, and a skipped
// no-op beside a replaced graph is exactly the distinction the request's
// status code cannot carry.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeDeriveRun(source, outcome string) {
	if s.deriveRuns == nil {
		return
	}
	s.deriveRuns.WithLabelValues(source, outcome).Inc()
}

// The Morning Brief's assembly outcomes (see morningbrief.go's
// assembleMorningBrief): "empty" is a nil view (nothing at all to show),
// "truncated" is a non-nil view whose event fetch hit morningBriefEventCap,
// "rendered" is everything else. These are also this metric's only label
// values.
const (
	morningBriefRenderRendered  = "rendered"
	morningBriefRenderEmpty     = "empty"
	morningBriefRenderTruncated = "truncated"
)

var morningBriefRenderOutcomes = []string{
	morningBriefRenderRendered, morningBriefRenderEmpty, morningBriefRenderTruncated,
}

// observeMorningBriefRender records one Morning Brief assembled, by
// outcome. Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeMorningBriefRender(outcome string) {
	if s.morningBriefRenders == nil {
		return
	}
	s.morningBriefRenders.WithLabelValues(outcome).Inc()
}

// The Morning Brief's review-advance outcomes: "advanced" moved the cursor,
// "noop" found nothing past the current cursor to advance to, "invalid" is a
// malformed or stale request. These are also this metric's only label
// values.
const (
	briefReviewAdvanced = "advanced"
	briefReviewNoop     = "noop"
	briefReviewInvalid  = "invalid"
)

var briefReviewOutcomes = []string{briefReviewAdvanced, briefReviewNoop, briefReviewInvalid}

// observeBriefReview records one Morning Brief review-advance attempt, by
// outcome. Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeBriefReview(outcome string) {
	if s.briefReviews == nil {
		return
	}
	s.briefReviews.WithLabelValues(outcome).Inc()
}

// refsDeriveKinds and refsDeriveOutcomes are the bounded label values of
// worklode_refs_derived_total.
var (
	refsDeriveKinds    = []string{"doc", "task", "rule"}
	refsDeriveOutcomes = []string{"changed", "unchanged", "error"}
	refRenameKinds     = []string{"doc", "rule", "task", "milestone", "deliverable"}
	refRenameOutcomes  = []string{"renamed", "refused", "error"}
)

// observeRefsDerived records one node of a derive run (WL-REQ-1861). A run
// that wrote nothing is not counted. Nil-safe: tests build a *server directly
// without initMetrics.
func (s *server) observeRefsDerived(kind model.NodeKind, n model.RefDeriveNode, wrote bool) {
	if s.refsDerived == nil || !wrote {
		return
	}
	outcome := "unchanged"
	switch {
	case n.Error != "":
		outcome = "error"
	case n.Rewrites > 0 || len(n.Added) > 0 || len(n.Removed) > 0:
		outcome = "changed"
	}
	s.refsDerived.WithLabelValues(string(kind), outcome).Inc()
	if outcome != "error" && n.Rewrites > 0 {
		s.refsNormalized.WithLabelValues(string(kind)).Inc()
	}
}

// retentionMetrics holds the event retention sweep instruments (WL-REQ-1895,
// WL-REQ-32). A nil *retentionMetrics records nothing. The pattern label is
// bounded by the configured retention list.
type retentionMetrics struct {
	deletedTotal *prometheus.CounterVec
	errors       prometheus.Counter
}

// newRetentionMetrics registers the instruments on reg, with every
// configured pattern's series at zero.
func newRetentionMetrics(reg prometheus.Registerer, rules []store.RetentionRule) *retentionMetrics {
	m := &retentionMetrics{
		deletedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_events_retention_deleted_total",
			Help: "Events deleted by the event retention sweep, by the retention pattern that matched them.",
		}, []string{"pattern"}),
		errors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_events_retention_errors_total",
			Help: "Failed event retention sweep runs.",
		}),
	}
	reg.MustRegister(m.deletedTotal, m.errors)
	for _, r := range rules {
		m.deletedTotal.WithLabelValues(r.Pattern)
	}
	return m
}

func (m *retentionMetrics) deleted(byPattern map[string]int64) {
	if m == nil {
		return
	}
	for p, n := range byPattern {
		m.deletedTotal.WithLabelValues(p).Add(float64(n))
	}
}

func (m *retentionMetrics) failed() {
	if m == nil {
		return
	}
	m.errors.Inc()
}

// observeRefRename records one rename request (WL-REQ-1945). kind is the
// kind the caller named, bounded by refRenameKinds; refused is a 4xx store
// error, error anything else.
func (s *server) observeRefRename(kind model.NodeKind, outcome string) {
	if s.refRenames == nil || !slices.Contains(refRenameKinds, string(kind)) {
		return
	}
	s.refRenames.WithLabelValues(string(kind), outcome).Inc()
}
