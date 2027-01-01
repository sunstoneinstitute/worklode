// projectactivity.go serves the project Activity page's one read, GET
// /api/v1/projects/{id}/activity: the project's recorded events, newest first,
// each as a sentence a person reads. Which project an event belongs to is
// event attribution's answer (WL-REQ-1916) and which events the caller sees is
// event log visibility's (WL-RULE-1918).
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

const (
	projectActivityLimit = 50
	// activityNoteMax and activityNamesMax keep one entry readable: a longer
	// note is cut, and an event about many tasks names the first few.
	activityNoteMax  = 280
	activityNamesMax = 5
)

// activityKinds are the page's filter values. Families are the first words of
// the event types each covers; a type in none of them shows under every kind
// only.
var activityKinds = []struct {
	value, label string
	families     []string
}{
	{"tasks", "Tasks", []string{"task", "lease", "decision", "issue", "agent_session", "rally", "secrets_materialized", "fix"}},
	{"documents", "Documents and rules", []string{"doc", "wl:DocumentSubmitted", "wl:DocumentAccepted", "rule", "document", "ref"}},
	{"reviews", "Reviews and approvals", []string{"review", "approval", "approval_flow"}},
	{"code", "Code and delivery", []string{"pull_request", "pull_request_review", "push", "merge_group", "merge", "pr", "workflow_run", "deployment_status", "release", "registry_package", "flux", "runtime"}},
	{"project", "Project and crew", []string{"project", "crew", "milestone", "deliverable", "idea", "intake"}},
}

// activitySkips are the types that say nothing a person would look for: a
// heartbeat, a derivation, a check that has not finished, a second report of
// the same check, and a pull request's housekeeping.
var activitySkips = []string{
	"lease.renewed", "refs.derived", "refs.classified",
	"workflow_run.requested", "workflow_run.in_progress", "workflow_run.queued",
	"check_run.created", "check_run.completed", "check_run.rerequested", "check_run.requested_action",
	"check_suite.requested", "check_suite.rerequested", "check_suite.completed",
	"pull_request.synchronize", "pull_request.edited", "pull_request.labeled", "pull_request.unlabeled",
	"pull_request.assigned", "pull_request.unassigned", "pull_request.auto_merge_enabled",
	"pull_request.auto_merge_disabled", "pull_request.enqueued", "pull_request.dequeued",
}

// activityLine words one event type. by follows the name of whoever did it;
// plain is the whole sentence when the log does not say who. An empty plain
// turns by around: "created {it}" reads "{it} was created". An empty by is a
// fact with nobody behind it, so plain always applies. {it} is the entity the
// event is about; activityEvent.fill lists the other names.
type activityLine struct{ by, plain string }

var activityLines = map[string]activityLine{
	"task.created":           {by: "created {it}"},
	"task.updated":           {by: "changed {it}"},
	"task.done":              {by: "marked {it} done"},
	"task.completed":         {by: "completed {it}"},
	"task.abandoned":         {by: "abandoned {it}"},
	"task.reopened":          {by: "reopened {it}"},
	"task.started":           {by: "started {it}"},
	"task.stopped":           {by: "stopped work on {it}", plain: "Work on {it} stopped"},
	"task.transition":        {by: "moved {it}"},
	"task.assigned":          {by: "assigned {it} to {assignee}"},
	"task.unassigned":        {by: "unassigned {it}"},
	"task.deleted":           {by: "deleted {it}"},
	"task.undeleted":         {by: "restored {it}"},
	"task.decomposed":        {by: "split {it} into smaller tasks"},
	"task.governed":          {by: "linked {it} to {rule}"},
	"task.ungoverned":        {by: "unlinked {it} from {rule}"},
	"task.skills_set":        {by: "changed the skills of {it}", plain: "The skills of {it} were changed"},
	"task.reviewers_set":     {by: "asked {reviewers} to review {it}", plain: "{reviewers} were asked to review {it}"},
	"task.reviewers_set:one": {by: "asked {reviewers} to review {it}", plain: "{reviewers} was asked to review {it}"},
	"task.reviewers_set:none": {by: "removed the reviewers of {it}",
		plain: "The reviewers of {it} were removed"},
	"task.checklist_set:ticked":  {by: "ticked item {ordinal} of {it}", plain: "Item {ordinal} of {it} was ticked"},
	"task.checklist_set:cleared": {by: "unticked item {ordinal} of {it}", plain: "Item {ordinal} of {it} was unticked"},
	"task.gap_found":             {by: "found a gap in {doc} while working on {it}", plain: "A gap in {doc} was found while working on {it}"},
	"task.instructed":            {by: "left instructions on {it}", plain: "Instructions were left on {it}"},
	"task.decided":               {by: "answered a question on {it}", plain: "A question on {it} was answered"},
	"decision.posed":             {by: "asked a question on {it}", plain: "A question was asked on {it}"},
	"decision.edited":            {by: "reworded a question on {it}", plain: "A question on {it} was reworded"},
	"lease.claimed":              {by: "claimed {it}"},
	"lease.released":             {by: "released {it}"},
	"lease.expired":              {plain: "The claim on {it} ran out"},
	"lease.rebound":              {by: "moved the claim on {it} to another working copy", plain: "The claim on {it} was moved to another working copy"},
	"agent_session.started":      {by: "started an agent session on {it}", plain: "An agent session started on {it}"},
	"agent_session.ended":        {by: "ended an agent session on {it}", plain: "An agent session on {it} ended"},
	"issue.promoted":             {by: "made a GitHub issue into {it}", plain: "A GitHub issue became {it}"},
	"issue.linked":               {by: "linked a GitHub issue to {it}", plain: "A GitHub issue was linked to {it}"},
	"rally.assembled":            {by: "put together the rally {it}", plain: "The rally {it} was put together"},
	"secrets_materialized":       {by: "loaded the secrets {it} needs", plain: "The secrets {it} needs were loaded"},
	"fix.started":                {by: "started a fix for {it}", plain: "A fix for {it} was started"},
	"fix.finished":               {by: "finished a fix for {it}", plain: "A fix for {it} was finished"},

	"doc.created":            {by: "created {it}"},
	"doc.updated":            {by: "edited {it}"},
	"doc.patched":            {by: "edited {it}"},
	"doc.columns_set":        {by: "changed the details of {it}", plain: "The details of {it} were changed"},
	"doc.edges_replaced":     {by: "changed the links of {it}", plain: "The links of {it} were changed"},
	"doc.edge_linked":        {by: "linked {it} to {to}"},
	"doc.edge_unlinked":      {by: "unlinked {it} from {to}"},
	"doc.note_added":         {by: "added a note to {it}", plain: "A note was added to {it}"},
	"doc.reviewers_changed":  {by: "changed the reviewers of {it}", plain: "The reviewers of {it} were changed"},
	"doc.approval_requested": {by: "asked for approval of {it}", plain: "Approval of {it} was asked for"},
	"doc.revised":            {by: "started a revision of {it}", plain: "A revision of {it} was started"},
	"doc.revision_updated":   {by: "edited the revision of {it}", plain: "The revision of {it} was edited"},
	"doc.revision_discarded": {by: "discarded the revision of {it}", plain: "The revision of {it} was discarded"},
	"doc.revision_accepted":  {by: "accepted the revision of {it}", plain: "The revision of {it} was accepted"},
	"doc.rule_arranged":      {by: "added {rule} to {it}", plain: "{rule} was added to {it}"},
	"doc.rule_unarranged":    {by: "took {rule} out of {it}", plain: "{rule} was taken out of {it}"},
	"doc.owner_changed":      {by: "made {owner} the owner of {it}", plain: "{owner} became the owner of {it}"},
	"doc.withdrawn":          {by: "withdrew {it}", plain: "{it} was withdrawn"},
	"doc.deleted":            {by: "deleted {it}"},
	"doc.undeleted":          {by: "restored {it}"},
	"doc.stale":              {plain: "{it} went out of date"},
	"doc.covers_resolved":    {plain: "The rules {it} covers were looked up"},
	"doc.synced": {by: "moved {specs} to the newest accepted text of their rules",
		plain: "{specs} were moved to the newest accepted text of their rules"},
	"doc.synced:one": {by: "moved {specs} to the newest accepted text of its rules",
		plain: "{specs} was moved to the newest accepted text of its rules"},
	"wl:DocumentSubmitted":           {by: "submitted {it} for review"},
	"wl:DocumentAccepted":            {by: "accepted {it}"},
	"rule.added":                     {by: "added {it}"},
	"rule.edited":                    {by: "edited {it}"},
	"rule.updated":                   {by: "changed the details of {it}", plain: "The details of {it} were changed"},
	"rule.accepted":                  {by: "accepted {it}"},
	"rule.linked":                    {by: "linked {it} to {to}"},
	"rule.unlinked":                  {by: "unlinked {it} from {to}"},
	"rule.superseded":                {by: "withdrew {it}", plain: "{it} was withdrawn"},
	"rule.superseded:several":        {by: "withdrew {it} and other rules", plain: "{it} and other rules were withdrawn"},
	"document.registered":            {by: "added the file {name}", plain: "The file {name} was added"},
	"document.updated":               {by: "changed the file {name}", plain: "The file {name} was changed"},
	"document.removed":               {by: "removed the file {name}", plain: "The file {name} was removed"},
	"ref.renamed":                    {by: "renamed {from} to {to}", plain: "{from} was renamed to {to}"},
	"review.opened":                  {by: "opened a review of {it}", plain: "A review of {it} was opened"},
	"review.thread_opened":           {by: "commented on {it}", plain: "A comment was left on {it}"},
	"approval_flow.applied":          {by: "", plain: "The approval flow {flow} was applied"},
	"approval.awaiting_materialized": {plain: "{it} is waiting for approval"},
	"approval.required":              {by: "asked for a sign-off of {approval}", plain: "A sign-off of {approval} was asked for"},
	"approval.impact_noted":          {by: "wrote what a change means for {approval}", plain: "Somebody wrote what a change means for {approval}"},
	"approval.decided":               {by: "decided {approval}", plain: "{approval} was decided"},
	"approval.decided:approve":       {by: "approved {approval}"},
	"approval.decided:request_changes": {by: "asked for changes to {approval}",
		plain: "Changes to {approval} were asked for"},
	"approval.decided:reject": {by: "turned down {approval}", plain: "{approval} was turned down"},
	"approval.decided:holds": {by: "said that the sign-offs of {approval} still hold",
		plain: "The sign-offs of {approval} still hold"},
	"approval.decided:reopened": {by: "said that {approval} has to be signed off again",
		plain: "{approval} has to be signed off again"},
	"approval.withdrawn": {plain: "An approval of {it} is no longer asked for"},
	"approval.withdrawn:by_hand": {by: "withdrew a sign-off of {approval}",
		plain: "A sign-off of {approval} was withdrawn"},

	"pull_request.opened":             {by: "opened {pr} for {it}"},
	"pull_request.reopened":           {by: "reopened {pr} for {it}"},
	"pull_request.closed":             {by: "closed {pr} for {it} without merging it"},
	"pull_request.closed:merged":      {by: "merged {pr} for {it}"},
	"pull_request.ready_for_review":   {by: "marked {pr} for {it} ready for review"},
	"pull_request.converted_to_draft": {by: "turned {pr} for {it} back into a draft"},
	"pull_request.review_requested":   {by: "asked for a review of {pr} for {it}", plain: "A review of {pr} for {it} was asked for"},

	"pull_request_review.submitted":                   {by: "reviewed {pr} for {it}"},
	"pull_request_review.submitted:approved":          {by: "approved {pr} for {it}"},
	"pull_request_review.submitted:changes_requested": {by: "asked for changes to {pr} for {it}", plain: "Changes to {pr} for {it} were asked for"},
	"pull_request_review.submitted:commented":         {by: "commented on {pr} for {it}", plain: "A comment was left on {pr} for {it}"},

	"push":                             {plain: "{it} landed on the main branch of {repo}"},
	"merge.local":                      {plain: "{it} landed on the main branch of {repo}"},
	"merge_group.checks_requested":     {plain: "{it} is being checked in the merge queue of {repo}"},
	"merge_group.destroyed":            {plain: "{it} left the merge queue of {repo}"},
	"pr.merge_requested":               {by: "asked GitHub to merge {pr} for {it}", plain: "GitHub was asked to merge {pr} for {it}"},
	"pr.merge_result":                  {plain: "GitHub took the request to merge {pr} for {it}"},
	"pr.merge_result:refused":          {plain: "GitHub refused to merge {pr} for {it}"},
	"workflow_run.completed":           {plain: "Check {run} ended on {it}"},
	"workflow_run.completed:success":   {plain: "Check {run} passed on {it}"},
	"workflow_run.completed:failure":   {plain: "Check {run} failed on {it}"},
	"workflow_run.completed:timed_out": {plain: "Check {run} ran out of time on {it}"},
	"workflow_run.completed:cancelled": {plain: "Check {run} was cancelled on {it}"},
	"workflow_run.completed:skipped":   {plain: "Check {run} was skipped on {it}"},
	"deployment_status":                {plain: "Delivery of {it} to {environment} was reported"},
	"deployment_status:success":        {plain: "{it} was delivered to {environment}"},
	"deployment_status:failure":        {plain: "Delivery of {it} to {environment} failed"},
	"deployment_status:error":          {plain: "Delivery of {it} to {environment} failed"},
	"release.published":                {plain: "{it} was released in {tag}"},
	"registry_package.published":       {plain: "A package with {it} was published"},

	"project.focus_set":            {by: "set the focus to {focus}", plain: "The focus was set to {focus}"},
	"project.focus_set:none":       {by: "cleared the focus", plain: "The focus was cleared"},
	"crew.member_added":            {by: "added {member} to the crew as {roles}", plain: "{member} joined the crew as {roles}"},
	"crew.member_removed":          {by: "removed {member} from the crew", plain: "{member} left the crew"},
	"crew.invited":                 {by: "invited someone to the crew", plain: "Someone was invited to the crew"},
	"crew.invite_withdrawn":        {by: "withdrew an invitation to the crew", plain: "An invitation to the crew was withdrawn"},
	"crew.lead_handoff_requested":  {by: "asked {to_actor} to take over as lead", plain: "{to_actor} was asked to take over as lead"},
	"crew.lead_handoff_cancelled":  {by: "called off the handover of the lead to {to_actor}", plain: "The handover of the lead to {to_actor} was called off"},
	"crew.lead_handoff_accepted":   {by: "agreed to the handover of the lead to {to_actor}", plain: "The handover of the lead to {to_actor} was agreed to"},
	"crew.lead_handoff_authorized": {by: "approved the handover of the lead to {to_actor}", plain: "The handover of the lead to {to_actor} was approved"},
	"crew.lead_changed":            {plain: "{to_actor} became the lead"},
	"crew.invite_linked":           {plain: "{member} joined the crew on an invitation"},
	"project.stage_entered":        {by: "moved the project to the stage {stage}", plain: "The project moved to the stage {stage}"},
	"project.closed":               {by: "closed the project", plain: "The project was closed"},
	"milestone.created":            {by: "added the milestone {milestone}", plain: "The milestone {milestone} was added"},
	"milestone.deleted":            {by: "deleted the milestone {milestone}", plain: "The milestone {milestone} was deleted"},
	"deliverable.created":          {by: "declared the deliverable {deliverable}", plain: "The deliverable {deliverable} was declared"},
	"deliverable.updated": {by: "changed the milestone of the deliverable {deliverable}",
		plain: "The milestone of the deliverable {deliverable} was changed"},
	"deliverable.reported": {by: "reported the deliverable {deliverable} as {state}",
		plain: "The deliverable {deliverable} was reported as {state}"},
	"deliverable.version_submitted": {by: "submitted a version of the deliverable {deliverable}",
		plain: "A version of the deliverable {deliverable} was submitted"},
	"idea.created":                   {by: "wrote the idea {it}", plain: "The idea {it} was written"},
	"idea.updated":                   {by: "changed the idea {it}", plain: "The idea {it} was changed"},
	"idea.shared":                    {by: "shared the idea {it}", plain: "The idea {it} was shared"},
	"idea.deleted":                   {by: "deleted the idea {it}", plain: "The idea {it} was deleted"},
	"idea.intake_updated":            {by: "filled in the intake of {it}", plain: "The intake of {it} was filled in"},
	"idea.finding_recorded:litmus":   {by: "recorded a litmus test of {it}", plain: "A litmus test of {it} was recorded"},
	"idea.finding_recorded":          {by: "recorded a finding on {it}", plain: "A finding on {it} was recorded"},
	"intake.selection_started":       {by: "started Selection of {it}", plain: "Selection of {it} started"},
	"intake.gate_answered":           {by: "answered {gate} for {it}", plain: "{gate} was answered for {it}"},
	"intake.proposal_changed":        {by: "changed the project plan of {it}", plain: "The project plan of {it} was changed"},
	"intake.selection_started:again": {by: "started a new round of Selection of {it}", plain: "A new round of Selection of {it} started"},
	"intake.parked":                  {by: "parked {it}", plain: "{it} was parked"},
	"intake.closed":                  {by: "closed {it}"},
	"intake.promoted":                {plain: "{it} became a project"},
}

// activityShowsChanges are the types whose sentence does not already say what
// changed on the task, so the recorded changes are listed with it.
var activityShowsChanges = map[string]bool{
	"task.updated": true, "task.transition": true, "task.gap_found": true, "task.decided": true,
	"push": true, "merge.local": true, "deployment_status": true, "release.published": true,
	"pull_request.opened": true, "pull_request.reopened": true, "pull_request.closed": true,
	"pull_request.ready_for_review": true, "pull_request.converted_to_draft": true,
}

// getProjectActivity handles GET /api/v1/projects/{id}/activity.
func (s *server) getProjectActivity(w http.ResponseWriter, r *http.Request) {
	var p model.ProjectActivityParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	limit := projectActivityLimit
	if p.Limit != nil {
		if *p.Limit < 1 {
			writeErr(w, http.StatusUnprocessableEntity, "invalid limit: must be a positive integer")
			return
		}
		limit = min(*p.Limit, store.MaxEventListLimit)
	}
	if p.Before < 0 {
		writeErr(w, http.StatusUnprocessableEntity, "invalid before: must be an event id")
		return
	}
	resp := model.ProjectActivityResponse{Entries: []model.ProjectActivityEntry{}}
	f := store.EventFilter{Latest: true, Before: p.Before, NotTypes: activitySkips}
	var values []string
	for _, k := range activityKinds {
		resp.Kinds = append(resp.Kinds, model.ProjectActivityKind{Value: k.value, Label: k.label})
		values = append(values, k.value)
		if k.value == p.Kind {
			f.Families = k.families
		}
	}
	if p.Kind != "" && f.Families == nil {
		writeErr(w, http.StatusUnprocessableEntity, "invalid kind: must be one of "+strings.Join(values, ", "))
		return
	}
	ctx := r.Context()
	project, err := s.st.GetProject(ctx, r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	events, attrs, next, err := s.projectEventPage(ctx, subjectFrom(r), project.ID, f, limit, eventScanFactor*limit)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if resp.Entries, err = s.activityEntries(ctx, slices.Repeat([]string{project.ID}, len(events)), events, attrs); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp.NextBefore = next
	s.observeProjectActivity(p.Kind, len(resp.Entries))
	writeJSON(w, http.StatusOK, resp)
}

// projectEventPage reads events matching f from f.Before down, newest first,
// and keeps those attributed to project that sub may read (visibleEvents)
// until it holds limit of them or has examined budget. next is the id to
// continue below, 0 once the oldest event was examined.
func (s *server) projectEventPage(ctx context.Context, sub Subject, project string, f store.EventFilter, limit, budget int) (out []store.Event, outAttrs []model.EventAttribution, next int64, err error) {
	for budget > 0 {
		f.Limit = min(budget, store.MaxEventListLimit)
		page, err := s.st.ListEvents(ctx, f)
		if err != nil {
			return nil, nil, 0, err
		}
		attrs, err := s.st.AttributeEvents(ctx, page)
		if err != nil {
			return nil, nil, 0, err
		}
		var mine []store.Event
		var mineAttrs []model.EventAttribution
		for i, a := range attrs {
			if a.Kind != "" && a.AttributedTo(project, "") {
				mine, mineAttrs = append(mine, page[i]), append(mineAttrs, a)
			}
		}
		if mine, mineAttrs, err = s.visibleEvents(ctx, sub, mine, mineAttrs); err != nil {
			return nil, nil, 0, err
		}
		if room := limit - len(out); len(mine) > room {
			out, outAttrs = append(out, mine[:room]...), append(outAttrs, mineAttrs[:room]...)
			return out, outAttrs, out[len(out)-1].ID, nil
		}
		out, outAttrs = append(out, mine...), append(outAttrs, mineAttrs...)
		if len(page) < f.Limit {
			return out, outAttrs, 0, nil // short page: reached the oldest event
		}
		next = page[len(page)-1].ID
		if len(out) == limit {
			return out, outAttrs, next, nil
		}
		budget -= len(page)
		f.Before = next
	}
	return out, outAttrs, next, nil
}

// activityEntries words attributed events. projects names, event by event, the
// project whose page the words are for: its links lead there, and an event
// about several projects' tasks names only that project's.
func (s *server) activityEntries(ctx context.Context, projects []string, events []store.Event, attrs []model.EventAttribution) ([]model.ProjectActivityEntry, error) {
	names, err := s.st.ActivityNames(ctx, attrs)
	if err != nil {
		return nil, err
	}
	idByKey := map[string]string{}
	for id, key := range s.projectKeyByID(ctx) {
		idByKey[key] = id
	}
	items := make([]*activityEvent, len(events))
	var eventIDs []int64
	var actorIDs, logins []string
	for i, e := range events {
		it := &activityEvent{project: projects[i], event: e, attr: attrs[i], names: names, projects: idByKey}
		_ = json.Unmarshal(e.Payload, &it.payload)
		it.findActor()
		items[i] = it
		eventIDs = append(eventIDs, e.ID)
		actorIDs = append(actorIDs, it.people()...)
		if it.login != "" {
			logins = append(logins, it.login)
		}
	}
	actors, err := s.st.ActorDisplayNames(ctx, actorIDs)
	if err != nil {
		return nil, err
	}
	byLogin, err := s.st.ActorNamesByGitHubLogin(ctx, logins)
	if err != nil {
		return nil, err
	}
	changes, err := s.st.EventTaskChanges(ctx, eventIDs)
	if err != nil {
		return nil, err
	}
	byEvent := map[int64][]store.EventTaskChange{}
	for _, c := range changes {
		byEvent[c.EventID] = append(byEvent[c.EventID], c)
	}
	out := make([]model.ProjectActivityEntry, 0, len(items))
	for _, it := range items {
		it.actors, it.byLogin = actors, byLogin
		out = append(out, it.entry(byEvent[it.event.ID]))
	}
	return out, nil
}

// activityEvent is one event being worded.
type activityEvent struct {
	project string
	event   store.Event
	attr    model.EventAttribution
	names   *store.ActivityNames
	// projects maps each project key to its id.
	projects map[string]string
	payload  map[string]any
	// actor is who the payload says acted; login is a GitHub login instead.
	actor, login    string
	actors, byLogin map[string]string
}

// at reads a payload value by path, nil when any step is absent.
func (a *activityEvent) at(path ...string) any {
	var v any = a.payload
	for _, key := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[key]
	}
	return v
}

func (a *activityEvent) str(path ...string) string {
	s, _ := a.at(path...).(string)
	return strings.TrimSpace(s)
}

func (a *activityEvent) strs(path ...string) []string {
	list, _ := a.at(path...).([]any)
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// num reads a JSON number as a whole number, "" when there is none.
func (a *activityEvent) num(path ...string) string {
	n, ok := a.at(path...).(float64)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%.0f", n)
}

func (a *activityEvent) family() string {
	family, _, _ := strings.Cut(a.event.Type, ".")
	return family
}

// findActor reads who acted. A crew event's "actor" is the member it is about,
// and "by" the one who acted.
func (a *activityEvent) findActor() {
	switch a.family() {
	case "crew":
		a.actor = a.str("by")
	case "pull_request":
		if a.login = a.str("sender", "login"); a.login == "" && a.event.Type == "pull_request.opened" {
			a.login = a.str("pull_request", "user", "login")
		}
	case "pull_request_review":
		if a.login = a.str("review", "user", "login"); a.login == "" {
			a.login = a.str("sender", "login")
		}
	default:
		for _, v := range []string{
			a.str("actor"), a.str("created_by"),
			strings.TrimPrefix(a.str("prov:wasAssociatedWith"), iri.CURIE(iri.Agent(""))), a.str("by"),
		} {
			if v != "" {
				a.actor = v
				return
			}
		}
		if a.event.Type == "task.created" && a.event.Source != "watcher" {
			a.actor = a.names.Tasks[a.attr.ID].CreatedBy
		}
	}
}

// people are the actor ids the sentence can name.
func (a *activityEvent) people() []string {
	ids := []string{a.actor, a.str("assignee"), a.str("actor"), a.str("to"), a.str("request", "owner")}
	return append(ids, a.strs("reviewers")...)
}

func (a *activityEvent) actorName() string {
	switch {
	case a.login != "":
		return firstNonEmpty(a.byLogin[strings.ToLower(a.login)], a.login)
	case a.actor != "":
		return a.person(a.actor)
	case a.event.Source == "watcher" || a.event.Source == "system":
		return "Worklode"
	}
	return ""
}

func (a *activityEvent) person(id string) string { return firstNonEmpty(a.actors[id], id) }

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// variant names the wording a type splits on, "" for the plain one.
func (a *activityEvent) variant() string {
	switch a.event.Type {
	case "task.reviewers_set":
		switch len(a.strs("reviewers")) {
		case 0:
			return "none"
		case 1:
			return "one"
		}
	case "doc.synced":
		if specs, _ := a.at("specs").([]any); len(specs) == 1 {
			return "one"
		}
	case "task.checklist_set":
		if checked, _ := a.at("checked").(bool); !checked {
			return "cleared"
		}
		return "ticked"
	case "rule.superseded":
		if entries, _ := a.at("resolved").([]any); len(entries) > 1 {
			return "several"
		}
	case "pull_request.closed":
		if merged, _ := a.at("pull_request", "merged").(bool); merged {
			return "merged"
		}
	case "pull_request_review.submitted":
		return strings.ToLower(a.str("review", "state"))
	case "workflow_run.completed":
		return a.str("workflow_run", "conclusion")
	case "deployment_status":
		return a.str("deployment_status", "state")
	case "pr.merge_result":
		return a.str("outcome")
	case "project.focus_set":
		if len(a.strs("focus")) == 0 {
			return "none"
		}
	case "idea.finding_recorded":
		return a.str("kind")
	case "approval.withdrawn":
		if a.str("withdrawn", "reason") != "" {
			return "by_hand"
		}
	case "intake.selection_started":
		if round, _ := a.at("round").(float64); round > 1 {
			return "again"
		}
	case "approval.decided":
		switch decision := a.str("decision"); {
		case a.str("review_kind") != "impact":
			return decision
		case decision == "approve":
			return "holds"
		default:
			return "reopened"
		}
	}
	return ""
}

// line picks the event's wording. A type nobody has worded yet still shows,
// as the words of its type.
func (a *activityEvent) line() activityLine {
	typ := a.event.Type
	if a.family() == "deployment_status" {
		typ = "deployment_status"
	}
	for _, key := range []string{typ + ":" + a.variant(), typ} {
		if l, ok := activityLines[key]; ok {
			return l
		}
	}
	words := strings.NewReplacer(".", " ", "_", " ", ":", " ").Replace(typ)
	if a.attr.Kind == model.EventEntityProject {
		return activityLine{plain: words}
	}
	return activityLine{plain: "{it}: " + words}
}

var (
	activityName = regexp.MustCompile(`\{[a-z_]+\}`)
	activityVerb = regexp.MustCompile(`^(\w+) (\{[a-z_]+\})(.*)$`)
)

// entry words the event.
func (a *activityEvent) entry(changes []store.EventTaskChange) model.ProjectActivityEntry {
	e := model.ProjectActivityEntry{ID: a.event.ID, At: a.event.ReceivedAt}
	for _, k := range activityKinds {
		if slices.Contains(k.families, a.family()) {
			e.Kind = k.value
		}
	}
	line := a.line()
	text := line.plain
	if line.by != "" {
		if e.Actor = a.actorName(); e.Actor != "" {
			e.Sentence = append(e.Sentence, model.SentencePart{Text: e.Actor + " "})
			text = line.by
		} else if text == "" {
			text = activityVerb.ReplaceAllString(line.by, "$2 was $1$3")
		}
	}
	shows := activityShowsChanges[a.event.Type] || activityShowsChanges[a.family()]
	if a.event.Type == "lease.expired" {
		if a.wentBackToReady(changes) {
			text += ", so it went back to ready"
		} else {
			shows = true
		}
	}
	if len(a.tasks()) > 1 {
		text = strings.NewReplacer("{it} was ", "{it} were ", "{it} is ", "{it} are ").Replace(text)
	}
	add := func(p model.SentencePart) {
		if n := len(e.Sentence); n > 0 && p.URL == "" && e.Sentence[n-1].URL == "" {
			e.Sentence[n-1].Text += p.Text
		} else if p.Text != "" {
			e.Sentence = append(e.Sentence, p)
		}
	}
	at := 0
	for _, m := range activityName.FindAllStringIndex(text, -1) {
		add(model.SentencePart{Text: text[at:m[0]]})
		for _, p := range a.fill(text[m[0]+1 : m[1]-1]) {
			add(p)
		}
		at = m[1]
	}
	add(model.SentencePart{Text: text[at:]})
	if len(e.Sentence) > 0 {
		e.Sentence[0].Text = upperFirst(e.Sentence[0].Text)
	}
	if shows {
		e.Changes = a.changes(changes)
	}
	e.Note = cutText(firstNonEmpty(a.str("justification"), a.str("request", "justification"), a.str("reason"), a.str("message"), a.str("note")), activityNoteMax)
	return e
}

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return strings.ToUpper(string(r)) + s[n:]
}

func cutText(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return strings.TrimSpace(string(r[:limit])) + "…"
	}
	return s
}

// fill resolves one name of a wording. A name the payload does not carry
// becomes the plain word for it, so the sentence still reads.
func (a *activityEvent) fill(name string) []model.SentencePart {
	word := func(value, missing string) []model.SentencePart {
		return []model.SentencePart{{Text: firstNonEmpty(value, missing)}}
	}
	quoted := func(value, missing, link string) []model.SentencePart {
		if value == "" {
			return word("", missing)
		}
		return []model.SentencePart{{Text: "“" + value + "”", URL: link}}
	}
	page := "/projects/" + a.project
	switch name {
	case "it":
		return a.subject()
	case "specs":
		return a.specs()
	case "assignee":
		return word(a.person(a.str("assignee")), "someone")
	case "reviewers":
		var people []string
		for _, id := range a.strs("reviewers") {
			people = append(people, a.person(id))
		}
		return word(joinWords(people), "someone")
	case "owner":
		return word(a.person(a.str("request", "owner")), "someone")
	case "member":
		return word(a.person(a.str("actor")), "someone")
	case "to_actor":
		return word(a.person(a.str("to")), "someone")
	case "roles":
		var roles []string
		for _, r := range a.strs("roles") {
			roles = append(roles, strings.ReplaceAll(r, "-", " "))
		}
		return word(joinWords(roles), "member")
	case "focus":
		return word(joinWords(a.strs("focus")), "nothing")
	case "ordinal":
		return word(a.num("ordinal"), "?")
	case "rule":
		return a.ref(firstNonEmpty(a.str("rule"), a.str("request", "rule")), "a rule")
	case "to":
		return a.ref(firstNonEmpty(a.str("to"), a.str("request", "to")), "another document")
	case "from":
		return word(a.str("from"), "a ref")
	case "doc":
		return a.ref(a.str("doc"), "a document")
	case "name":
		return quoted(a.str("name"), "without a name", page+"/documents?tab=files")
	case "flow":
		return quoted(a.str("flow"), "of the project", "")
	case "stage":
		return word(upperFirst(a.str("stage")), "after this one")
	case "gate":
		return word(strings.Replace(a.str("gate"), "gate", "Gate ", 1), "a gate")
	case "milestone":
		if a.event.Type == "milestone.deleted" {
			return quoted(a.str("title"), "without a name", "")
		}
		return quoted(a.str("title"), "without a name", page+"/milestones#"+a.str("id"))
	case "deliverable":
		return quoted(a.str("name"), "without a name", page+"/deliverables")
	case "approval":
		link := ""
		if id := a.num("approval_id"); id != "" && a.event.Type != "approval.withdrawn" { // nothing is left there
			link = "/approvals/" + id
		}
		switch a.str("entity_kind") {
		case "deliverable":
			return append(word("the deliverable ", ""), quoted(a.str("title"), "without a name", page+"/deliverables")...)
		case "pr":
			return []model.SentencePart{{Text: "pull request " + a.str("entity_id"), URL: link}}
		}
		if a.str("title") == "" {
			return []model.SentencePart{{Text: "an approval", URL: link}}
		}
		return quoted(a.str("title"), "something", link)
	case "state":
		return word(a.str("state"), "changed")
	case "repo":
		return word(firstNonEmpty(a.str("repository", "full_name"), a.str("repo")), "its repository")
	case "environment":
		return word(a.str("deployment", "environment"), "its environment")
	case "tag":
		return quoted(a.str("release", "tag_name"), "a release", webLink(a.str("release", "html_url")))
	case "run":
		return quoted(a.str("workflow_run", "name"), "run", webLink(a.str("workflow_run", "html_url")))
	case "pr":
		number := firstNonEmpty(a.num("pull_request", "number"), a.num("number"))
		if number == "" {
			return word("", "a pull request")
		}
		repo := firstNonEmpty(a.str("repository", "full_name"), a.str("repo"))
		link := webLink(a.str("pull_request", "html_url"))
		if link == "" && repo != "" {
			link = webLink("https://github.com/" + repo + "/pull/" + number)
		}
		return []model.SentencePart{{Text: "pull request "}, {Text: repo + "#" + number, URL: link}}
	}
	return word("", name)
}

var activityDocRef = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-(SPEC|PLAN)-([1-9][0-9]*)$`)

// ref links a printed rule or document ref to its page. A ref of no project
// here, or an address outside Worklode, stays plain text.
func (a *activityEvent) ref(ref, missing string) []model.SentencePart {
	link := ""
	if r, ok := designdoc.ParseRuleRef(ref); ok {
		if project := a.projects[r.Key]; project != "" {
			link = fmt.Sprintf("/projects/%s/rule/%d", project, r.Number)
		}
	} else if m := activityDocRef.FindStringSubmatch(ref); m != nil && a.projects[m[1]] != "" {
		link = "/projects/" + a.projects[m[1]] + "/" + strings.ToLower(m[2]) + "/" + m[3]
	}
	return []model.SentencePart{{Text: firstNonEmpty(ref, missing), URL: link}}
}

// webLink is raw when it is an address a browser opens as a web page, "" when
// it is anything else: it arrives in a delivery's payload.
func webLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return raw
}

func joinWords(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	last := len(words) - 1
	return strings.Join(words[:last], ", ") + " and " + words[last]
}

// tasks are the event's tasks in this project, nil when it is about something
// else.
func (a *activityEvent) tasks() []model.Task {
	if a.attr.Kind != model.EventEntityTask {
		return nil
	}
	if len(a.attr.Tasks) == 0 {
		t := a.names.Tasks[a.attr.ID]
		t.ID = a.attr.ID // a task the store no longer names still has its id
		return []model.Task{t}
	}
	var out []model.Task
	for _, t := range a.attr.Tasks {
		if t.Project == a.project {
			out = append(out, a.names.Tasks[t.ID])
		}
	}
	return out
}

// named is a task or document the event is about, linked to its page. A deleted
// one links to the project's deleted things, where it is restored, and is
// called deleted unless the event says so itself.
func (a *activityEvent) named(text, page, project string, tombstone *model.Tombstone) []model.SentencePart {
	part := model.SentencePart{Text: strings.TrimSpace(text), URL: page}
	if tombstone == nil {
		return []model.SentencePart{part}
	}
	part.URL = "/projects/" + project + "/deleted"
	if strings.HasSuffix(a.event.Type, ".deleted") {
		return []model.SentencePart{part}
	}
	return []model.SentencePart{part, {Text: " (deleted)"}}
}

// subject names what the event is about: its tasks, its document, rule or
// idea.
func (a *activityEvent) subject() []model.SentencePart {
	switch a.attr.Kind {
	case model.EventEntityTask:
		tasks := a.tasks()
		var out []model.SentencePart
		for i, t := range tasks {
			if i == activityNamesMax {
				out = append(out, model.SentencePart{Text: fmt.Sprintf(" and %d more tasks", len(tasks)-i)})
				break
			}
			if i > 0 {
				out = append(out, model.SentencePart{Text: listSep(i, len(tasks))})
			}
			link := firstNonEmpty(taskCanonicalURL(&t, a.names.Keys[t.Project]), "/tasks/"+t.ID)
			out = append(out, a.named(t.ID+" "+string(t.Title), link, t.Project, t.Tombstone)...)
		}
		return out
	case model.EventEntityDoc:
		d, ok := a.names.Docs[a.attr.ID]
		if !ok {
			return []model.SentencePart{{Text: "a document"}}
		}
		return a.named(d.FormatRef()+" "+string(d.Title), model.DocCanonicalURL(d), d.Project, d.Tombstone)
	case model.EventEntityRule:
		part := a.ref(a.attr.ID, "")
		part[0].Text = strings.TrimSpace(a.attr.ID + " " + a.names.Rules[a.attr.ID])
		return part
	case model.EventEntityIdea:
		return []model.SentencePart{{Text: "“" + a.names.Ideas[a.attr.ID] + "”", URL: "/ideas/" + url.PathEscape(a.attr.ID) + "/intake"}}
	}
	return []model.SentencePart{{Text: "the project"}}
}

// specs names and links the documents an event about several lists.
func (a *activityEvent) specs() []model.SentencePart {
	list, _ := a.at("specs").([]any)
	var out []model.SentencePart
	for i, v := range list {
		if i == activityNamesMax {
			return append(out, model.SentencePart{Text: fmt.Sprintf(" and %d more specs", len(list)-i)})
		}
		if i > 0 {
			out = append(out, model.SentencePart{Text: listSep(i, len(list))})
		}
		spec, _ := v.(map[string]any)
		ref, _ := spec["ref"].(string)
		out = append(out, a.ref(ref, "a spec")...)
	}
	if out == nil {
		return []model.SentencePart{{Text: "some specs"}}
	}
	return out
}

// listSep is what stands before name i of n in a sentence.
func listSep(i, n int) string {
	if i == n-1 {
		return " and "
	}
	return ", "
}

// wentBackToReady reports whether all the event did was put its one task back
// to ready, which a sentence about a claim that ran out can say itself.
func (a *activityEvent) wentBackToReady(recorded []store.EventTaskChange) bool {
	var c stateChange
	return len(a.attr.Tasks) < 2 && len(recorded) == 1 &&
		json.Unmarshal(recorded[0].Change, &c) == nil && c.Field == "state" && c.New == "ready"
}

// changes words the task changes the event recorded, for the project's own
// tasks. An event about several tasks names the task on each.
func (a *activityEvent) changes(recorded []store.EventTaskChange) []string {
	var out []string
	several := len(a.attr.Tasks) > 1
	for _, c := range recorded {
		if t, ok := a.names.Tasks[c.Task]; !ok || t.Project != a.project {
			continue
		}
		text := activityChange(c.Change)
		if text == "" {
			continue
		}
		if several {
			text = c.Task + ": " + text
		}
		out = append(out, text)
	}
	return out
}

// activityChange words one state-log change, "" for one that is no field
// change. The bodies are whole documents, so a change to one only says so.
func activityChange(raw json.RawMessage) string {
	var c stateChange
	if err := json.Unmarshal(raw, &c); err != nil || c.Field == "" || c.Field == "edge" {
		return ""
	}
	field := upperFirst(strings.ReplaceAll(c.Field, "_", " "))
	value := func(s string) string {
		if c.Field == "state" {
			s = strings.ReplaceAll(s, "_", " ")
		}
		return cutText(s, timelineSummaryMax)
	}
	switch {
	case c.Field == "body" || c.Field == "message":
		return ""
	case c.Old == "" && c.New == "":
		return field + " changed"
	case c.Old == "":
		return field + " set to " + value(c.New)
	case c.New == "":
		return field + " removed, was " + value(c.Old)
	}
	return field + " changed from " + value(c.Old) + " to " + value(c.New)
}

// projectActivityOutcomes bounds worklode_project_activity_reads_total's
// outcome label.
var projectActivityOutcomes = []string{"entries", "empty"}

// projectActivityKindLabels bounds its kind label: every filter value, and
// "all" for none.
func projectActivityKindLabels() []string {
	labels := []string{"all"}
	for _, k := range activityKinds {
		labels = append(labels, k.value)
	}
	return labels
}

// observeProjectActivity counts one served page of n entries. Nil-safe.
func (s *server) observeProjectActivity(kind string, n int) {
	if s.projectActivityReads == nil {
		return
	}
	outcome := "entries"
	if n == 0 {
		outcome = "empty"
	}
	s.projectActivityReads.WithLabelValues(firstNonEmpty(kind, "all"), outcome).Inc()
}

// projectActivityRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var projectActivityRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/activity": {
		summary:   "List a project's recorded events, newest first, each as a sentence",
		responses: map[int]any{http.StatusOK: model.ProjectActivityResponse{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
		params:    model.ProjectActivityParams{},
	},
}
