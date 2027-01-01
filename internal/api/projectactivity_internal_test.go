package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// activityText is an entry's sentence as plain text, its links in brackets.
func activityText(e model.ProjectActivityEntry) string {
	var b strings.Builder
	for _, p := range e.Sentence {
		if p.URL != "" {
			b.WriteString("[" + p.Text + "](" + p.URL + ")")
		} else {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func wordedEvent(t *testing.T, typ, source, payload string, attr model.EventAttribution, changes ...store.EventTaskChange) model.ProjectActivityEntry {
	t.Helper()
	a := &activityEvent{
		project: "p", attr: attr, projects: map[string]string{"AB": "p"},
		event: store.Event{ID: 1, Type: typ, Source: source, Payload: []byte(payload)},
		names: &store.ActivityNames{
			Tasks: map[string]model.Task{
				"AB-1": {ID: "AB-1", Project: "p", Kind: "bug", Title: "One", CreatedBy: "ann"},
				"AB-2": {ID: "AB-2", Project: "p", Kind: "chore", Title: "Two"},
				"CD-9": {ID: "CD-9", Project: "q", Kind: "bug", Title: "Elsewhere"},
			},
			Docs:  map[string]model.Doc{"7": {ID: 7, Project: "p", ProjectKey: "AB", Kind: "spec", Number: 3, Title: "Loads"}},
			Rules: map[string]string{"AB-REQ-4": "Inputs"},
			Ideas: map[string]string{"i": "Smells"},
			Keys:  map[string]string{"p": "AB", "q": "CD"},
		},
		actors:  map[string]string{"ann": "Ann Lee", "bo": "Bo Ek"},
		byLogin: map[string]string{"annlee": "Ann Lee"},
	}
	if err := json.Unmarshal([]byte(payload), &a.payload); err != nil {
		t.Fatal(err)
	}
	a.findActor()
	return a.entry(changes)
}

// TestClaimRanOutSaysWhereItsTaskWent: the change a claim that ran out makes is
// part of its sentence, and any other is still listed with it.
func TestClaimRanOutSaysWhereItsTaskWent(t *testing.T) {
	task := model.EventAttribution{Kind: model.EventEntityTask, ID: "AB-1", Project: "p"}
	const ranOut = "The claim on [AB-1 One](/projects/p/bug/1) ran out"
	change := func(old, now string) store.EventTaskChange {
		raw, err := json.Marshal(stateChange{Field: "state", Old: old, New: now})
		if err != nil {
			t.Fatal(err)
		}
		return store.EventTaskChange{Task: "AB-1", Change: raw}
	}
	for _, c := range []struct {
		changes []store.EventTaskChange
		want    string
		listed  int
	}{
		{nil, ranOut, 0},
		{[]store.EventTaskChange{change("in_progress", "ready")}, ranOut + ", so it went back to ready", 0},
		{[]store.EventTaskChange{change("in_review", "blocked")}, ranOut, 1},
	} {
		e := wordedEvent(t, "lease.expired", "system", `{}`, task, c.changes...)
		if got := activityText(e); got != c.want || len(e.Changes) != c.listed {
			t.Errorf("%v reads %q with %q listed, want %q with %d", c.changes, got, e.Changes, c.want, c.listed)
		}
	}
}

// TestActivityWording pins how an event reads: who did it, the passive when
// the log does not say, the variant its payload picks, and the links.
func TestActivityWording(t *testing.T) {
	task := model.EventAttribution{Kind: model.EventEntityTask, ID: "AB-1", Project: "p"}
	doc := model.EventAttribution{Kind: model.EventEntityDoc, ID: "7", Project: "p"}
	rule := model.EventAttribution{Kind: model.EventEntityRule, ID: "AB-REQ-4", Project: "p"}
	project := model.EventAttribution{Kind: model.EventEntityProject, ID: "p", Project: "p"}
	several := model.EventAttribution{Kind: model.EventEntityTask, ID: "AB-1", Project: "p", Tasks: []model.EventTask{
		{ID: "AB-1", Project: "p"}, {ID: "CD-9", Project: "q"}, {ID: "AB-2", Project: "p"}}}
	const one, spec = "[AB-1 One](/projects/p/bug/1)", "[AB-SPEC-3 Loads](/projects/p/spec/3)"
	const inputs = "[AB-REQ-4 Inputs](/projects/p/rule/4)"
	const pr = `{"number":5,"repository":{"full_name":"o/r"},"pull_request":{"number":5,"merged":true,"html_url":"javascript:x","user":{"login":"AnnLee"}}}`
	for _, c := range []struct {
		typ, source, payload string
		attr                 model.EventAttribution
		want                 string
	}{
		{"lease.claimed", "cli", `{"actor":"bo"}`, task, "Bo Ek claimed " + one},
		{"lease.claimed", "cli", `{}`, task, one + " was claimed"},
		{"task.created", "cli", `{}`, task, "Ann Lee created " + one},
		{"task.created", "watcher", `{}`, task, "Worklode created " + one},
		{"task.stopped", "cli", `{}`, task, "Work on " + one + " stopped"},
		{"task.assigned", "cli", `{"assignee":"gone"}`, task, one + " was assigned to gone"},
		{"task.reviewers_set", "cli", `{"reviewers":["ann","bo"]}`, task, "Ann Lee and Bo Ek were asked to review " + one},
		{"task.reviewers_set", "cli", `{"reviewers":["ann"]}`, task, "Ann Lee was asked to review " + one},
		{"task.reviewers_set", "cli", `{"reviewers":[]}`, task, "The reviewers of " + one + " were removed"},
		{"task.checklist_set", "cli", `{"ordinal":2,"checked":false}`, task, "Item 2 of " + one + " was unticked"},
		{"task.governed", "watcher", `{"rule":"AB-REQ-4"}`, task, "Worklode linked " + one + " to [AB-REQ-4](/projects/p/rule/4)"},
		{"rule.unlinked", "cli", `{"actor":"bo","to":"CMS-REQ-4"}`, rule, "Bo Ek unlinked " + inputs + " from CMS-REQ-4"},
		{"rule.superseded", "cli", `{"actor":"bo","resolved":[{"old":"AB-REQ-4","new":[]}]}`, rule, "Bo Ek withdrew " + inputs},
		{"rule.superseded", "cli", `{"resolved":[{"old":"AB-REQ-4","new":[]},{"old":"AB-REQ-5","new":[]}]}`, rule, inputs + " and other rules were withdrawn"},
		// A ref of no project here, or an address, is no link.
		{"doc.edge_linked", "cli", `{"actor":"bo","request":{"to":"CMS-SPEC-4"}}`, doc, "Bo Ek linked " + spec + " to CMS-SPEC-4"},
		{"doc.edge_linked", "cli", `{"actor":"bo","request":{"to":"AB-SPEC-9"}}`, doc, "Bo Ek linked " + spec + " to [AB-SPEC-9](/projects/p/spec/9)"},
		{"doc.synced", "cli", `{"project":"p","actor":"ann","specs":[{"ref":"AB-SPEC-3"}]}`, project,
			"Ann Lee moved [AB-SPEC-3](/projects/p/spec/3) to the newest accepted text of its rules"},
		{"doc.synced", "cli", `{"project":"p","actor":"ann","specs":[{"ref":"AB-SPEC-3"},{"ref":"AB-SPEC-4"}]}`, project,
			"Ann Lee moved [AB-SPEC-3](/projects/p/spec/3) and [AB-SPEC-4](/projects/p/spec/4) to the newest accepted text of their rules"},
		{"doc.synced", "cli", `{"project":"p","specs":[{"ref":"AB-SPEC-1"},{"ref":"AB-SPEC-2"},{"ref":"AB-SPEC-3"},{"ref":"AB-SPEC-4"},{"ref":"AB-SPEC-5"},{"ref":"AB-SPEC-6"},{"ref":"AB-SPEC-7"}]}`, project,
			"[AB-SPEC-1](/projects/p/spec/1), [AB-SPEC-2](/projects/p/spec/2), [AB-SPEC-3](/projects/p/spec/3), [AB-SPEC-4](/projects/p/spec/4), " +
				"[AB-SPEC-5](/projects/p/spec/5) and 2 more specs were moved to the newest accepted text of their rules"},
		{"wl:DocumentAccepted", "cli", `{"prov:wasAssociatedWith":"wlid:agent/ann"}`, doc, "Ann Lee accepted " + spec},
		// The "actor" of a crew event is the member, not who acted.
		{"crew.member_added", "cli", `{"by":"ann","actor":"bo","roles":["data-scientist","editor"]}`, project, "Ann Lee added Bo Ek to the crew as data scientist and editor"},
		{"crew.lead_changed", "web", `{"by":"ann","to":"bo"}`, project, "Bo Ek became the lead"},
		{"project.stage_entered", "cli", `{"by":"ann","stage":"research"}`, project, "Ann Lee moved the project to the stage Research"},
		{"project.closed", "cli", `{"by":"ann"}`, project, "Ann Lee closed the project"},
		{"deliverable.version_submitted", "cli", `{"actor":"bo","name":"Report"}`, project,
			"Bo Ek submitted a version of the deliverable [“Report”](/projects/p/deliverables)"},
		{"intake.gate_answered", "cli", `{"actor":"bo","gate":"gate2"}`, task, "Bo Ek answered Gate 2 for " + one},
		{"intake.selection_started", "cli", `{"actor":"bo"}`, task, "Bo Ek started Selection of " + one},
		{"intake.selection_started", "cli", `{"actor":"bo","round":2}`, task, "Bo Ek started a new round of Selection of " + one},
		{"intake.parked", "cli", `{"actor":"bo","reason":"later"}`, task, "Bo Ek parked " + one},
		{"intake.closed", "cli", `{"actor":"bo"}`, task, "Bo Ek closed " + one},
		{"intake.promoted", "cli", `{"actor":"bo"}`, task, one + " became a project"},
		{"pull_request.closed", "github", pr, task, "Pull request [o/r#5](https://github.com/o/r/pull/5) was merged for " + one},
		{"pull_request.opened", "github", pr, task, "Ann Lee opened pull request [o/r#5](https://github.com/o/r/pull/5) for " + one},
		{"push", "github", `{"repository":{"full_name":"o/r"}}`, several, one + " and [AB-2 Two](/projects/p/chore/2) landed on the main branch of o/r"},
		{"deployment_status", "github", `{"deployment":{"environment":"dev"},"deployment_status":{"state":"success"}}`, several,
			one + " and [AB-2 Two](/projects/p/chore/2) were delivered to dev"},
		{"workflow_run.completed", "github", `{"workflow_run":{"name":"lint","conclusion":"failure"}}`, task, "Check “lint” failed on " + one},
		{"milestone.created", "cli", `{"id":"AB-MILE-1","title":"Beta {it}","created_by":"ann"}`, project,
			"Ann Lee added the milestone [“Beta {it}”](/projects/p/milestones#AB-MILE-1)"},
		{"approval.decided", "cli", `{"actor":"ann","approval_id":7}`, project, "Ann Lee decided [an approval](/approvals/7)"},
		{"approval.decided", "cli", `{"actor":"ann","approval_id":7,"decision":"approve","entity_kind":"pr","entity_id":"o/r#5"}`, task,
			"Ann Lee approved [pull request o/r#5](/approvals/7)"},
		{"approval.decided", "cli", `{"actor":"ann","approval_id":7,"decision":"reject","entity_kind":"doc","title":"Loads"}`, doc,
			"Ann Lee turned down [“Loads”](/approvals/7)"},
		{"approval.decided", "web", `{"actor":"ann","approval_id":7,"decision":"approve","review_kind":"impact","entity_kind":"doc","title":"Loads"}`, doc,
			"Ann Lee said that the sign-offs of [“Loads”](/approvals/7) still hold"},
		{"approval.required", "cli", `{"actor":"ann","entity_kind":"deliverable","title":"Report"}`, project,
			"Ann Lee asked for a sign-off of the deliverable [“Report”](/projects/p/deliverables)"},
		// A task the store no longer names keeps its id.
		{"task.done", "cli", `{"actor":"bo"}`, model.EventAttribution{Kind: model.EventEntityTask, ID: "AB-404", Project: "p"}, "Bo Ek marked [AB-404](/tasks/AB-404) done"},
		// A type nobody has worded still reads as words, never as data.
		{"task.some_new_thing", "cli", `{"actor":"ann","x":{"y":1}}`, task, one + ": task some new thing"},
		{"catalog.dataset.published", "catalog", `{}`, project, "Catalog dataset published"},
	} {
		if got := activityText(wordedEvent(t, c.typ, c.source, c.payload, c.attr)); got != c.want {
			t.Errorf("%s %s:\n got %s\nwant %s", c.typ, c.payload, got, c.want)
		}
	}
	long := wordedEvent(t, "doc.withdrawn", "cli", `{"actor":"ann","request":{"justification":"`+strings.Repeat("x", 400)+`"}}`, doc)
	if n := len([]rune(long.Note)); n != activityNoteMax+1 {
		t.Errorf("note is %d runes, want it cut at %d and an ellipsis", n, activityNoteMax)
	}
}

// TestActivityLinesAllRead words every type with and without a known actor and
// with nothing in the payload: none may leave a name unfilled or a hole.
func TestActivityLinesAllRead(t *testing.T) {
	attr := model.EventAttribution{Kind: model.EventEntityTask, ID: "AB-1", Project: "p"}
	for key, line := range activityLines {
		typ, _, _ := strings.Cut(key, ":")
		if strings.HasPrefix(key, "wl:") {
			typ = key
		}
		if line.by == "" && line.plain == "" {
			t.Errorf("%s has no wording", key)
		}
		for _, payload := range []string{`{}`, `{"actor":"ann","by":"ann","sender":{"login":"annlee"}}`} {
			e := wordedEvent(t, typ, "cli", payload, attr)
			text := activityText(e)
			if strings.ContainsAny(text, "{}") || strings.Contains(text, "  ") || strings.HasSuffix(text, " ") {
				t.Errorf("%s with %s reads %q", key, payload, text)
			}
			if e.Kind == "" {
				t.Errorf("%s is under no kind", key)
			}
		}
	}
}

func TestActivityChange(t *testing.T) {
	for raw, want := range map[string]string{
		`{"field":"state","old":"in_review","new":"merged"}`:      "State changed from in review to merged",
		`{"field":"milestone","new":"AB-MILE-1"}`:                 "Milestone set to AB-MILE-1",
		`{"field":"title","old":"snake_case","new":""}`:           "Title removed, was snake_case",
		`{"field":"needs_decomposition"}`:                         "Needs decomposition changed",
		`{"field":"body","old":"a","new":"b"}`:                    "",
		`{"field":"edge","op":"add","type":"childOf","from":"a"}`: "",
		`[1]`: "",
	} {
		if got := activityChange(json.RawMessage(raw)); got != want {
			t.Errorf("%s = %q, want %q", raw, got, want)
		}
	}
}
