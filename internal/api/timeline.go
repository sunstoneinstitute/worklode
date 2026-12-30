package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// taskTimeline handles GET /api/v1/tasks/{id}/timeline: one ascending
// time-ordered array merging the task's state changes, its linked PRs, CI
// runs and reviews on those PRs, artifacts built from the PRs' merge SHAs,
// and the delivery milestones its commits reached.
func (s *server) taskTimeline(w http.ResponseWriter, r *http.Request) {
	t, entries, err := s.assembleTimeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.TimelineResponse{Task: *t, Timeline: entries})
}

// assembleTimeline returns a task and its full timeline — state changes,
// linked PRs, CI runs and reviews on those PRs, artifacts built from the
// PRs' merge SHAs, and delivery milestones — ascending by time. Entries are
// appended source-by-source and then stably sorted, so equal timestamps keep
// that order. Shared by the timeline endpoint and the task page's data.
func (s *server) assembleTimeline(ctx context.Context, id string) (*model.Task, []model.TimelineEntry, error) {
	t, err := s.st.GetTask(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	id = t.ID // GetTask follows a rename, and every row below hangs off the new id

	// Non-nil, not `var entries []model.TimelineEntry`: this slice is the
	// response body's "timeline", and a nil one marshals to null rather than
	// the empty array a task with no history has to answer with.
	entries := []model.TimelineEntry{}
	// add appends one source's entries, or reports its error. Append order is
	// what the stable sort below tie-breaks on, so the sequence of calls is
	// significant: keep each source's entries contiguous.
	add := func(src []model.TimelineEntry, err error) error {
		if err != nil {
			return err
		}
		entries = append(entries, src...)
		return nil
	}

	if err := add(s.stateEntries(ctx, id)); err != nil {
		return nil, nil, err
	}

	prs, err := s.st.PRsForTask(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if err := add(prEntries(prs), nil); err != nil {
		return nil, nil, err
	}
	if err := add(s.ciEntries(ctx, prs)); err != nil {
		return nil, nil, err
	}
	if err := add(s.reviewEntries(ctx, prs)); err != nil {
		return nil, nil, err
	}

	artifacts, err := s.mergedArtifacts(ctx, prs)
	if err != nil {
		return nil, nil, err
	}
	if err := add(artifactEntries(artifacts), nil); err != nil {
		return nil, nil, err
	}
	if err := add(s.deliveryEntries(ctx, id)); err != nil {
		return nil, nil, err
	}

	sort.SliceStable(entries, func(i, j int) bool { return entries[i].At.Before(entries[j].At) })
	return t, entries, nil
}

func (s *server) stateEntries(ctx context.Context, taskID string) ([]model.TimelineEntry, error) {
	logs, err := s.st.StateLogForEntity(ctx, "task", taskID)
	if err != nil {
		return nil, err
	}
	out := make([]model.TimelineEntry, 0, len(logs))
	for _, l := range logs {
		out = append(out, model.TimelineEntry{
			At:      l.At,
			Type:    "state",
			Change:  json.RawMessage(l.Change),
			EventID: l.EventID,
		})
	}
	return out, nil
}

func prEntries(prs []store.PullRequest) []model.TimelineEntry {
	out := make([]model.TimelineEntry, 0, len(prs))
	for _, pr := range prs {
		out = append(out, model.TimelineEntry{
			At:       pr.OpenedAt,
			Type:     "pr",
			Repo:     pr.Repo,
			Number:   pr.Number,
			Title:    pr.Title,
			State:    pr.State,
			URL:      pr.URL,
			MergedAt: pr.MergedAt,
		})
	}
	return out
}

func (s *server) ciEntries(ctx context.Context, prs []store.PullRequest) ([]model.TimelineEntry, error) {
	keys := make([]store.RepoSHA, 0, len(prs))
	for _, pr := range prs {
		keys = append(keys, store.RepoSHA{Repo: pr.Repo, SHA: pr.HeadSHA})
	}
	byKey, err := s.st.CIRunsForSHAs(ctx, keys)
	if err != nil {
		return nil, err
	}

	var out []model.TimelineEntry
	for _, key := range keys {
		for _, run := range byKey[key] {
			out = append(out, model.TimelineEntry{
				At:          run.StartedAt,
				Type:        "ci",
				Repo:        run.Repo,
				Workflow:    run.Workflow,
				Status:      run.Status,
				Conclusion:  run.Conclusion,
				URL:         run.URL,
				CompletedAt: run.CompletedAt,
			})
		}
	}
	return out, nil
}

func (s *server) reviewEntries(ctx context.Context, prs []store.PullRequest) ([]model.TimelineEntry, error) {
	keys := make([]store.RepoPR, 0, len(prs))
	for _, pr := range prs {
		keys = append(keys, store.RepoPR{Repo: pr.Repo, Number: pr.Number})
	}
	byKey, err := s.st.ReviewsForPRs(ctx, keys)
	if err != nil {
		return nil, err
	}

	var out []model.TimelineEntry
	for _, key := range keys {
		for _, rv := range byKey[key] {
			out = append(out, model.TimelineEntry{
				At:       rv.SubmittedAt,
				Type:     "review",
				Repo:     rv.Repo,
				Number:   rv.PRNumber,
				Reviewer: rv.Reviewer,
				State:    rv.State,
			})
		}
	}
	return out, nil
}

// mergedArtifacts returns the artifacts built from the merge SHA of each
// merged PR, deduplicated by artifact id (two PRs can share a merge SHA).
func (s *server) mergedArtifacts(ctx context.Context, prs []store.PullRequest) ([]store.Artifact, error) {
	var shas []string
	for _, pr := range prs {
		if pr.MergeSHA != nil {
			shas = append(shas, *pr.MergeSHA)
		}
	}
	bySHA, err := s.st.ArtifactsBySourceSHAs(ctx, shas)
	if err != nil {
		return nil, err
	}

	var out []store.Artifact
	seen := map[int64]bool{}
	for _, sha := range shas {
		for _, a := range bySHA[sha] {
			if !seen[a.ID] {
				seen[a.ID] = true
				out = append(out, a)
			}
		}
	}
	return out, nil
}

func artifactEntries(artifacts []store.Artifact) []model.TimelineEntry {
	out := make([]model.TimelineEntry, 0, len(artifacts))
	for _, a := range artifacts {
		out = append(out, model.TimelineEntry{
			At:      a.BuiltAt,
			Type:    "artifact",
			Kind:    a.Kind,
			Name:    a.Name,
			Version: a.Version,
		})
	}
	return out
}

// deliveryEntries reports the task's delivery milestones: where its work
// landed, which environments have confirmably received it, and the release
// that shipped it — one set per repo the task landed commits in.
func (s *server) deliveryEntries(ctx context.Context, taskID string) ([]model.TimelineEntry, error) {
	facts, err := s.st.DeliveryFactsForTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	var out []model.TimelineEntry
	for _, f := range facts {
		out = append(out, model.TimelineEntry{
			At: f.LandedAt, Type: "landed", Repo: f.Repo, SHA: f.LandedSHA,
		})
		for _, d := range f.Deployed {
			out = append(out, model.TimelineEntry{
				At: d.At, Type: "deployed", Repo: f.Repo, Environment: d.Environment,
			})
		}
		if f.ReleaseTag != "" {
			out = append(out, model.TimelineEntry{
				At: f.ReleasedAt, Type: "released", Repo: f.Repo, Tag: f.ReleaseTag,
			})
		}
	}
	return out, nil
}

// timelineRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var timelineRouteDocs = map[string]routeDoc{
	"GET /api/v1/tasks/{id}/timeline": {
		summary:   "Get a task's merged delivery timeline",
		responses: map[int]any{http.StatusOK: model.TimelineResponse{}},
	},
}

// timelineRows maps a task's timeline entries into the rows its page shows.
func timelineRows(entries []model.TimelineEntry) []model.TimelineRow {
	out := make([]model.TimelineRow, 0, len(entries))
	for _, e := range entries {
		out = append(out, summarizeEntry(e))
	}
	return out
}

// summarizeEntry renders one timeline entry as a human-readable row: a type
// label plus a one-line summary. Which fields of the entry are populated
// follows from its Type — see model.TimelineEntry.
func summarizeEntry(e model.TimelineEntry) model.TimelineRow {
	row := model.TimelineRow{At: e.At, Type: e.Type}
	switch e.Type {
	case "state":
		row.Label = "State change"
		row.Summary = summarizeStateChange(e.Change)
	case "pr":
		row.Label = "Pull request"
		row.Summary = fmt.Sprintf("%s#%d %q %s", e.Repo, e.Number, e.Title, e.State)
		row.URL = webURL(e.URL)
	case "ci":
		row.Label = "CI run"
		summary := fmt.Sprintf("%s: %s", e.Workflow, e.Status)
		if e.Conclusion != nil && *e.Conclusion != "" {
			summary += " (" + *e.Conclusion + ")"
		}
		row.Summary = summary
		row.URL = webURL(e.URL)
	case "review":
		row.Label = "Review"
		row.Summary = fmt.Sprintf("%s: %s", e.Reviewer, e.State)
	case "artifact":
		row.Label = "Artifact"
		row.Summary = fmt.Sprintf("%s %s %s built", e.Kind, e.Name, e.Version)
	case "landed":
		row.Label = "Landed"
		row.Summary = fmt.Sprintf("%s %s on main", e.Repo, shortSHA(e.SHA))
	case "deployed":
		row.Label = "Delivered"
		row.Summary = fmt.Sprintf("%s confirmed in %s", e.Repo, e.Environment)
	case "released":
		row.Label = "Released"
		row.Summary = fmt.Sprintf("%s %s", e.Repo, e.Tag)
	default:
		row.Label = e.Type
	}
	// A body edit's "old -> new" runs to the whole task body, which is no
	// summary at all. Any over-long summary is cut to fit the column and
	// carries the full text in Detail, behind "see more".
	if r := []rune(row.Summary); len(r) > timelineSummaryMax {
		row.Detail = row.Summary
		row.Summary = string(r[:timelineSummaryMax]) + "\u2026"
	}
	return row
}

// timelineSummaryMax is how much of a timeline summary stays in the table
// cell before the rest moves behind "see more".
const timelineSummaryMax = 120

// stateChange is the state_log "change" payload store.LogChange writes: a
// stored row, not an HTTP body, which is why it is declared here rather than
// in internal/model (WL-RULE-1349). Field "edge" (store.AddEdge / RemoveEdge)
// uses Op/Type/From/To instead of Old/New — see summarizeStateChange.
type stateChange struct {
	Field string `json:"field"`
	Old   string `json:"old"`
	New   string `json:"new"`
	Op    string `json:"op"`
	Type  string `json:"type"`
	From  string `json:"from"`
	To    string `json:"to"`
	// Names is a secrets_materialized row's, in place of Old and New.
	Names []string `json:"names"`
}

// summarizeStateChange decodes a state-log "change" payload into a one-line
// summary. Three shapes: a plain field update (store.LogChange callers like
// Transition/UpdateTaskFields: {"field", "old", "new"}, "old" omitted for a
// create), an edge change (store.AddEdge/RemoveEdge:
// {"field":"edge","op","type","from","to"}), and the secrets a task packed
// ({"field":"secrets_materialized","names"}).
func summarizeStateChange(raw json.RawMessage) string {
	var change stateChange
	if err := json.Unmarshal(raw, &change); err != nil {
		return ""
	}
	if change.Field == "edge" {
		verb := "added"
		if change.Op == "remove" {
			verb = "removed"
		}
		return fmt.Sprintf("edge %s: %s %s %s", verb, change.From, change.Type, change.To)
	}
	if len(change.Names) > 0 {
		return fmt.Sprintf("%s: %s", change.Field, strings.Join(change.Names, ", "))
	}
	if change.Old == "" {
		return fmt.Sprintf("%s set to %s", change.Field, change.New)
	}
	return fmt.Sprintf("%s: %s -> %s", change.Field, change.Old, change.New)
}

// shortSHA abbreviates a commit sha for display.
func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
