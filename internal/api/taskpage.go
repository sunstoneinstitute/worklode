// taskpage.go serves the task page's data (WL-REQ-1755): the task's detail
// plus what only the page needs, assembled in one read so its sections cannot
// disagree with each other.
package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// getTaskPage handles GET /api/v1/tasks/{id}/page.
func (s *server) getTaskPage(w http.ResponseWriter, r *http.Request) {
	var p model.BodyParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	if _, ok := asBlocks(w, p); !ok {
		return
	}
	page, err := s.taskPageData(r.Context(), subjectFrom(r), r.PathValue("id"), p)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *server) taskPageData(ctx context.Context, sub Subject, id string, p model.BodyParams) (*model.TaskPage, error) {
	t, entries, err := s.assembleTimeline(ctx, id)
	if err != nil {
		return nil, err
	}
	blocked, err := s.st.BlockedTaskIDs(ctx)
	if err != nil {
		return nil, err
	}
	detail, err := s.taskDetail(ctx, sub, t, blocked, p)
	if err != nil {
		return nil, err
	}
	page := &model.TaskPage{
		TaskDetail:   *detail,
		TextSHA256:   store.TaskTextSHA256(*t),
		DisplayState: model.DisplayState(t.State, detail.Blocked),
		Timeline:     timelineRows(entries),
	}
	if page.Path, page.EditPath, err = s.taskPaths(ctx, t); err != nil {
		return nil, err
	}
	for i := range page.Generated {
		if err := s.setDocURL(ctx, &page.Generated[i].DocRef); err != nil {
			return nil, err
		}
	}

	if t.Milestone != "" {
		m, err := s.st.GetMilestone(ctx, t.Milestone)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if m != nil {
			page.MilestoneTitle = string(m.Title)
		}
	}
	if page.Plan, err = s.taskPageDoc(ctx, t.PlanDoc); err != nil {
		return nil, err
	}
	if page.About, err = s.taskPageDoc(ctx, t.AboutDoc); err != nil {
		return nil, err
	}
	// An event past its retention is gone; the task still names its id.
	if t.InformedBy != 0 {
		ev, err := s.st.GetEvent(ctx, t.InformedBy)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if err == nil {
			page.InformedByType = ev.Type
		}
	}
	if page.PullRequests, err = s.taskPullRequests(ctx, t.ID); err != nil {
		return nil, err
	}
	tree, err := s.st.BlockerTree(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if page.Prerequisites = taskPrerequisites(tree); page.Prerequisites != nil {
		for i := range page.Prerequisites.Plans {
			if err := s.setDocURL(ctx, &page.Prerequisites.Plans[i]); err != nil {
				return nil, err
			}
		}
	}
	if page.Relations, err = s.taskRelations(ctx, detail, blocked); err != nil {
		return nil, err
	}
	running := slices.ContainsFunc(page.AgentSessions, func(a model.AgentSession) bool { return a.EndedAt == nil })
	if page.HasActivity, err = s.hasActivity(ctx, t.ID, running); err != nil {
		return nil, err
	}

	cost, err := s.st.TaskCost(ctx, t.ID, true, time.Time{}, time.Time{})
	if err != nil {
		return nil, err
	}
	if cost.Sessions > 0 {
		page.Cost = &model.TaskCost{
			Task: t.ID, IncludesChildren: true, Sessions: cost.Sessions, Cost: toCostReportJSON(&cost.CostReport),
		}
	}
	return page, nil
}

// taskPaths returns the task's page and its edit form. A task whose id does
// not carry its project's key has neither under the project: its page is
// /tasks/{id}, and there is no form to link.
func (s *server) taskPaths(ctx context.Context, t *model.Task) (page, edit string, err error) {
	p, err := s.st.GetProject(ctx, t.Project)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", "", err
	}
	if err == nil {
		if u := taskCanonicalURL(t, p.Key); u != "" {
			return u, u + "/edit", nil
		}
	}
	return "/tasks/" + url.PathEscape(t.ID), "", nil
}

// taskPageDoc names the document a task field points at, nil for none.
func (s *server) taskPageDoc(ctx context.Context, id int64) (*model.DocRef, error) {
	if id == 0 {
		return nil, nil
	}
	d, err := s.st.GetDoc(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	doc := s.withProjectKey(ctx, *d)
	ref := &model.DocRef{
		ID: doc.ID, Slug: doc.Slug, Ref: doc.Ref, Title: string(doc.Title), Status: doc.Status,
		URL: model.DocCanonicalURL(doc),
	}
	if doc.Tombstone != nil {
		// A deleted document answers at its row's address alone.
		ref.URL = model.DocPageURL(doc.ID)
	}
	return ref, nil
}

// setDocURL gives a document its own page as its link.
func (s *server) setDocURL(ctx context.Context, ref *model.DocRef) error {
	d, err := s.taskPageDoc(ctx, ref.ID)
	if err != nil {
		return err
	}
	if d != nil {
		ref.URL = d.URL
	}
	return nil
}

// taskPullRequests lists a task's pull requests, open ones first and then by
// repo and number. An open one carries its CI roll-up and whether GitHub's
// merge queue holds it (WL-933); on a merged or closed one neither says
// anything about where the task stands.
func (s *server) taskPullRequests(ctx context.Context, taskID string) ([]model.TaskPullRequest, error) {
	prs, err := s.st.PRsForTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	var shas []store.RepoSHA
	for _, pr := range prs {
		if pr.State == "open" {
			shas = append(shas, store.RepoSHA{Repo: pr.Repo, SHA: pr.HeadSHA})
		}
	}
	ci, err := s.st.CIRunsForSHAs(ctx, shas)
	if err != nil {
		return nil, err
	}
	return taskPRRows(prs, ci), nil
}

// taskPRRows words a task's pull requests. Label is "#<number>", prefixed
// with the repo's name when prs spans more than one repo, so a task worked
// across repos can still tell its pull requests apart. ci is keyed the way
// store.CIRunsForSHAs returns it.
func taskPRRows(prs []store.PullRequest, ci map[store.RepoSHA][]store.CIRun) []model.TaskPullRequest {
	multiRepo := slices.ContainsFunc(prs, func(pr store.PullRequest) bool { return pr.Repo != prs[0].Repo })
	rows := make([]model.TaskPullRequest, 0, len(prs))
	for _, pr := range prs {
		row := model.TaskPullRequest{
			Label: fmt.Sprintf("#%d", pr.Number), Repo: pr.Repo, Number: pr.Number,
			Title: pr.Title, URL: webURL(pr.URL), State: pr.State, MergedAt: pr.MergedAt,
		}
		if multiRepo {
			_, name, _ := strings.Cut(pr.Repo, "/")
			row.Label = name + row.Label
		}
		if pr.State == "open" {
			row.CI = prCIState(ci[store.RepoSHA{Repo: pr.Repo, SHA: pr.HeadSHA}])
			row.Queued = pr.QueuedAt != nil
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b model.TaskPullRequest) int {
		return cmp.Compare(prStateRank(a.State), prStateRank(b.State))
	})
	return rows
}

func prStateRank(state string) int {
	if state == "open" {
		return 0
	}
	return 1
}

// webURL returns raw when it is an http or https address and "" otherwise: a
// link's target comes from a webhook, and a javascript: one must never reach
// a page's href.
func webURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return raw
}

// prCIState rolls up every CI run recorded for a PR's head SHA into one
// state for the task page header dot (WL-933): take the newest run per
// workflow name, then any not yet "completed" makes the PR "running";
// otherwise any conclusion outside "success", "skipped" and "neutral" makes
// it "failed"; otherwise "passed". "" when no run is recorded.
func prCIState(runs []store.CIRun) string {
	newest := make(map[string]store.CIRun, len(runs))
	for _, r := range runs {
		if cur, ok := newest[r.Workflow]; !ok || r.StartedAt.After(cur.StartedAt) {
			newest[r.Workflow] = r
		}
	}
	if len(newest) == 0 {
		return ""
	}
	failed := false
	for _, r := range newest {
		if r.Status != "completed" {
			return "running"
		}
		conclusion := ""
		if r.Conclusion != nil {
			conclusion = *r.Conclusion
		}
		if conclusion != "success" && conclusion != "skipped" && conclusion != "neutral" {
			failed = true
		}
	}
	if failed {
		return "failed"
	}
	return "passed"
}

// taskRelations names every task the task's edges join it to, grouped by
// relation. An edge is classified by its type, so an outgoing childOf names
// the parent and an incoming one a child. A pair joined by two dependency
// kinds is listed once, with both.
func (s *server) taskRelations(ctx context.Context, d *model.TaskDetail, blocked map[string]bool) ([]model.TaskRelation, error) {
	ids := make([]string, 0, len(d.Edges.Out)+len(d.Edges.In))
	for _, e := range d.Edges.Out {
		ids = append(ids, e.To)
	}
	for _, e := range d.Edges.In {
		ids = append(ids, e.From)
	}
	links, err := s.st.TaskLinks(ctx, ids)
	if err != nil {
		return nil, err
	}
	for id, l := range links {
		l.State = model.DisplayState(l.State, blocked[id])
		links[id] = l
	}
	return relationRows(d.Edges.Out, d.Edges.In, links), nil
}

func relationRows(out []model.TaskEdgeOut, in []model.TaskEdgeIn, links map[string]model.TaskLink) []model.TaskRelation {
	rels := []model.TaskRelation{
		{Key: "blocked_by", Label: "Blocked by"},
		{Key: "blocks", Label: "Blocks"},
		{Key: "deploys_after", Label: "Deploys after"},
		{Key: "deploys_before", Label: "Deploys before"},
		{Key: "parent", Label: "Part of"},
		{Key: "children", Label: "Subtasks"},
		{Key: "follow_up_to", Label: "Follow-up to"},
		{Key: "follow_ups", Label: "Follow-ups"},
		{Key: "duplicate_of", Label: "Duplicate of"},
		{Key: "duplicates", Label: "Duplicates"},
	}
	add := func(key, id, kind string) {
		if key == "" {
			return
		}
		r := &rels[slices.IndexFunc(rels, func(r model.TaskRelation) bool { return r.Key == key })]
		i := slices.IndexFunc(r.Tasks, func(l model.TaskLink) bool { return l.ID == id })
		if i < 0 {
			l := links[id]
			l.ID, i = id, len(r.Tasks)
			r.Tasks = append(r.Tasks, l)
		}
		if kind != "" && !slices.Contains(r.Tasks[i].Kinds, kind) {
			r.Tasks[i].Kinds = append(r.Tasks[i].Kinds, kind)
		}
	}
	for _, e := range out {
		key, kind := edgeRelation(e.Type, "blocked_by", "deploys_after", "parent", "follow_up_to", "duplicate_of")
		add(key, e.To, kind)
	}
	for _, e := range in {
		key, kind := edgeRelation(e.Type, "blocks", "deploys_before", "children", "follow_ups", "duplicates")
		add(key, e.From, kind)
	}
	for i := range rels {
		if rels[i].Tasks == nil {
			rels[i].Tasks = []model.TaskLink{}
		}
		slices.SortFunc(rels[i].Tasks, func(a, b model.TaskLink) int { return model.CompareTaskIDs(a.ID, b.ID) })
	}
	return rels
}

// edgeRelation picks the relation an edge type stands for, and the dependency
// kind of a blocking one. A deployDependsOn edge blocks nothing: it holds
// only the merge, so it has a relation of its own (WL-REQ-1901).
func edgeRelation(typ, blocking, deploy, child, followUp, duplicate string) (key, kind string) {
	switch typ {
	case "deployDependsOn":
		return deploy, ""
	case "childOf":
		return child, ""
	case "followUpTo":
		return followUp, ""
	case "duplicateOf":
		return duplicate, ""
	}
	if kind = model.DependencyStage(typ); kind != "" {
		return blocking, kind
	}
	return "", ""
}

// taskPageRouteDocs documents this file's routes.
var taskPageRouteDocs = map[string]routeDoc{
	"GET /api/v1/tasks/{id}/page": {
		summary:   "Everything a task's page shows; ?as=blocks adds its body as editor blocks",
		params:    model.BodyParams{},
		responses: map[int]any{http.StatusOK: model.TaskPage{}, http.StatusNotFound: model.ErrorResponse{}},
	},
}
