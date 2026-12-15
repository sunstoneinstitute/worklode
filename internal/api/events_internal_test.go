package api

import (
	"database/sql"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestVisibleEvents checks event log visibility (WL-RULE-1918) over one
// attributed batch: a user reads task, rule and project events and its own
// private idea, never another author's private idea or an unattributed
// event; an admin reads everything; sharing the idea makes its event
// readable to every user.
func TestVisibleEvents(t *testing.T) {
	t.Parallel()
	st := store.OpenTestStore(t)
	ctx := t.Context()
	if err := st.CreateProject(ctx, "p1", "P1", "P1"); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"ann", "bob"} {
		if err := st.EnsureActor(ctx, a, "human", a); err != nil {
			t.Fatal(err)
		}
	}
	var task *model.Task
	if _, _, err := st.RecordEvent(ctx, "cli", "visibility-task", "task.create", nil, func(tx *sql.Tx, eventID int64) error {
		var err error
		task, err = store.CreateTask(tx, st.Now(), store.TaskInput{ProjectID: "p1", Title: "t", Kind: "feature", Priority: "medium", CreatedBy: "ann"}, eventID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rule, err := st.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "H", Body: "x"}, "ann")
	if err != nil {
		t.Fatal(err)
	}
	oldRef := rule.Ref
	newRef := "P1-REQ-100"
	if _, _, err := st.RecordDocEvent(ctx, "rename", "cli", "visibility-rename", "ref.renamed", nil, func(tx *sql.Tx, eventID int64) error {
		_, err := store.RenameRef(tx, st.Now(), model.RefRenameInput{From: oldRef, To: newRef}, eventID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	idea, err := st.CreateIdea(ctx, "ann", model.CreateIdeaInput{Title: "private", Type: "general"})
	if err != nil {
		t.Fatal(err)
	}

	payloads := []struct {
		name    string
		payload map[string]any
	}{
		{"task", map[string]any{"task": task.ID}},
		{"rule", map[string]any{"rule": newRef}},
		{"project", map[string]any{"project": "p1"}},
		{"idea", map[string]any{"idea": idea.ID, "actor": "ann"}},
		{"unattributed", map[string]any{"repo": "r"}},
		// An alias-only rule ref attributes to nothing, so it is admin-only.
		{"renamed rule", map[string]any{"rule": oldRef}},
	}
	events := make([]store.Event, len(payloads))
	for i, p := range payloads {
		b, err := json.Marshal(p.payload)
		if err != nil {
			t.Fatal(err)
		}
		events[i] = store.Event{ID: int64(i + 1), Type: p.name, Payload: b}
	}

	s := &server{st: st}
	visible := func(sub Subject) []string {
		t.Helper()
		attrs, err := st.AttributeEvents(ctx, events)
		if err != nil {
			t.Fatal(err)
		}
		shown, shownAttrs, err := s.visibleEvents(ctx, sub, events, attrs)
		if err != nil {
			t.Fatal(err)
		}
		if len(shown) != len(shownAttrs) {
			t.Fatalf("%d events, %d attributions", len(shown), len(shownAttrs))
		}
		var names []string
		for _, e := range shown {
			names = append(names, e.Type)
		}
		return names
	}
	user := func(id string) Subject { return Subject{ActorID: id, Roles: []Role{RoleUser}, Via: authToken} }
	admin := Subject{ActorID: "root", Roles: []Role{RoleUser, RoleAdmin}, Via: authToken}
	all := []string{"task", "rule", "project", "idea", "unattributed", "renamed rule"}

	cases := []struct {
		name string
		sub  Subject
		want []string
	}{
		{"author", user("ann"), []string{"task", "rule", "project", "idea"}},
		{"other user", user("bob"), []string{"task", "rule", "project"}},
		{"admin", admin, all},
		{"no roles", Subject{ActorID: "ann"}, nil},
	}
	for _, c := range cases {
		if got := visible(c.sub); !slices.Equal(got, c.want) {
			t.Errorf("private idea, %s: got %v, want %v", c.name, got, c.want)
		}
	}

	if _, err := st.ShareIdea(ctx, "ann", idea.ID, "p1"); err != nil {
		t.Fatal(err)
	}
	if got, want := visible(user("bob")), []string{"task", "rule", "project", "idea"}; !slices.Equal(got, want) {
		t.Errorf("shared idea, other user: got %v, want %v", got, want)
	}
	if got := visible(admin); !slices.Equal(got, all) {
		t.Errorf("shared idea, admin: got %v, want %v", got, all)
	}
}
