package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestAttributeEvents covers one payload per producer family WL-REQ-1916
// lists, plus a payload with none of its keys and one naming a missing
// entity. All rows go through one AttributeEvents call, the way a stream
// attributes a poll.
func TestAttributeEvents(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := context.Background()

	doc := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	docID := strconv.FormatInt(doc.ID, 10)
	t1 := createTask(t, s, s.Now(), TaskInput{ProjectID: "p1", Title: "one", Kind: "feature", Priority: "medium", CreatedBy: "stig"})
	t2 := createTask(t, s, s.Now(), TaskInput{ProjectID: "p1", Title: "two", Kind: "feature", Priority: "medium", CreatedBy: "stig"})
	rule, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "H", Body: "x"}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	rule2, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "H2", Body: "x"}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	private, err := s.CreateIdea(ctx, "stig", model.CreateIdeaInput{Title: "private", Type: "general"})
	if err != nil {
		t.Fatal(err)
	}
	shared, err := s.CreateIdea(ctx, "stig", model.CreateIdeaInput{Title: "shared", Type: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ShareIdea(ctx, "stig", shared.ID, "p1"); err != nil {
		t.Fatal(err)
	}

	// A deleted task or document is still what its events are about. The new
	// spec takes the deleted one's number, and with it its IRI.
	gone := createTask(t, s, s.Now(), TaskInput{ProjectID: "p1", Title: "gone", Kind: "feature", Priority: "medium", CreatedBy: "stig"})
	goneSpec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "gone", Body: ruleDocV1, CreatedBy: "stig"})
	gonePlan := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "gone-plan", Body: "# Gone\n", CreatedBy: "stig"})
	if _, _, err := s.RecordEvent(ctx, "cli", nextExt(t), "test.deleted", nil, func(tx *sql.Tx, eventID int64) error {
		for _, id := range []int64{goneSpec.ID, gonePlan.ID} {
			if err := DeleteDoc(tx, s.Now(), id, "stig", "", eventID); err != nil {
				return err
			}
		}
		return DeleteTask(tx, s.Now(), gone.ID, "stig", "", eventID)
	}); err != nil {
		t.Fatal(err)
	}
	taker := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "taker", Body: ruleDocV1, CreatedBy: "stig"})
	if _, err := s.db.Exec(`UPDATE docs SET number = $2 WHERE id = $1`, taker.ID, goneSpec.Number); err != nil {
		t.Fatal(err)
	}

	task := func(id string) model.EventAttribution {
		return model.EventAttribution{Kind: "task", ID: id, Project: "p1", State: "ready"}
	}
	cases := []struct {
		name    string
		payload map[string]any
		want    model.EventAttribution
	}{
		{"task", map[string]any{"task": t1.ID, "doc": doc.ID}, task(t1.ID)},
		{"tasks", map[string]any{"tasks": []string{"P1-9999", t1.ID, t2.ID}}, model.EventAttribution{
			Kind: "task", ID: t1.ID, Project: "p1", State: "ready",
			Tasks: []model.EventTask{{ID: t1.ID, Project: "p1", State: "ready"}, {ID: t2.ID, Project: "p1", State: "ready"}},
		}},
		{"doc id", map[string]any{"doc": doc.ID, "rule": rule.Ref}, model.EventAttribution{Kind: "doc", ID: docID, Project: "p1"}},
		{"doc IRI", map[string]any{"doc": DocIRI(*doc)}, model.EventAttribution{Kind: "doc", ID: docID, Project: "p1"}},
		{"wl:subject", map[string]any{"wl:subject": DocIRI(*doc)}, model.EventAttribution{Kind: "doc", ID: docID, Project: "p1"}},
		{"rule", map[string]any{"rule": rule.Ref, "project": "p1"}, model.EventAttribution{Kind: "rule", ID: rule.Ref, Project: "p1"}},
		{"rule with rules", map[string]any{"rule": rule.Ref, "rules": []string{rule.Ref, "P1-REQ-9999", rule2.Ref}}, model.EventAttribution{
			Kind: "rule", ID: rule.Ref, Project: "p1",
			Rules: []model.EventRule{{ID: rule.Ref, Project: "p1"}, {ID: rule2.Ref, Project: "p1"}},
		}},
		{"private idea", map[string]any{"idea": private.ID, "actor": "stig"}, model.EventAttribution{Kind: "idea", ID: private.ID}},
		{"shared idea", map[string]any{"idea": shared.ID, "actor": "stig"}, model.EventAttribution{Kind: "idea", ID: shared.ID, Project: "p1"}},
		{"project", map[string]any{"project": "p1", "focus": "f"}, model.EventAttribution{Kind: "project", ID: "p1", Project: "p1"}},
		{"deleted task", map[string]any{"task": gone.ID}, task(gone.ID)},
		{"deleted doc id", map[string]any{"doc": goneSpec.ID}, model.EventAttribution{Kind: "doc", ID: strconv.FormatInt(goneSpec.ID, 10), Project: "p1"}},
		{"deleted doc IRI", map[string]any{"doc": DocIRI(*gonePlan)}, model.EventAttribution{Kind: "doc", ID: strconv.FormatInt(gonePlan.ID, 10), Project: "p1"}},
		{"IRI of a reused number", map[string]any{"doc": DocIRI(*goneSpec)}, model.EventAttribution{Kind: "doc", ID: strconv.FormatInt(taker.ID, 10), Project: "p1"}},
		{"no key", map[string]any{"repo": "r"}, model.EventAttribution{}},
		// The first key present decides: a missing task is not rescued by
		// the doc that follows it.
		{"missing entity", map[string]any{"task": "P1-9999", "doc": doc.ID}, model.EventAttribution{}},
		{"unparsed rule", map[string]any{"rule": "plan_accepted"}, model.EventAttribution{}},
	}

	events := make([]Event, len(cases))
	for i, c := range cases {
		p, err := json.Marshal(c.payload)
		if err != nil {
			t.Fatal(err)
		}
		events[i] = Event{ID: int64(i + 1), Type: "test." + c.name, Payload: p}
	}
	events = append(events, Event{ID: 99, Type: "test.not-json", Payload: []byte(`[1`)})

	got, err := s.AttributeEvents(ctx, events)
	if err != nil {
		t.Fatalf("AttributeEvents: %v", err)
	}
	if len(got) != len(events) {
		t.Fatalf("got %d attributions for %d events", len(got), len(events))
	}
	for i, c := range cases {
		if !reflect.DeepEqual(got[i], c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got[i], c.want)
		}
	}
	if !reflect.DeepEqual(got[len(cases)], model.EventAttribution{}) {
		t.Errorf("non-object payload: got %+v, want unattributed", got[len(cases)])
	}

	// EventFilter.Project lets every event of the project through, whichever
	// key names it, and none that names nothing of the project.
	if err := s.CreateProject(ctx, "p2", "P2", "PTWO"); err != nil {
		t.Fatal(err)
	}
	other := createTask(t, s, s.Now(), TaskInput{ProjectID: "p2", Title: "elsewhere", Kind: "feature", Priority: "medium", CreatedBy: "stig"})
	both := map[string]any{"tasks": []string{other.ID, t2.ID}}
	oldRef := map[string]any{"rule": "P1-RULE-00" + strconv.FormatInt(rule.Number, 10)}
	mine, recorded := map[string]bool{"both projects": true, "a rule by its former kind": true}, map[string]string{}
	record := func(name string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.RecordEvent(ctx, "cli", nextExt(t), "subject.test", raw, nil); err != nil {
			t.Fatalf("record %s: %v", name, err)
		}
		recorded[string(mustCompact(t, raw))] = name
	}
	for i, c := range cases {
		record(c.name, c.payload)
		if got[i].Kind != "" && got[i].AttributedTo("p1", "") {
			mine[c.name] = true
		}
	}
	record("both projects", both)
	record("a rule by its former kind", oldRef)
	record("other project", map[string]any{"task": other.ID})
	// A producer's odd payload is recorded like any other.
	record("odd values", map[string]any{"task": 7, "tasks": "P1-1", "rules": map[string]any{"a": 1}, "project": []string{"p1"}})
	record("no object", []string{"task"})
	record("long id", map[string]any{"task": strings.Repeat("x", 20000)})

	all := pollListEvents(t, ctx, s, EventFilter{Type: "subject.test"}, len(recorded))
	attrs, err := s.AttributeEvents(ctx, all)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range all {
		name := recorded[string(mustCompact(t, e.Payload))]
		if is := attrs[i].Kind != "" && attrs[i].AttributedTo("p1", ""); is != mine[name] {
			t.Errorf("%s is the project's: %v, want %v", name, is, mine[name])
		}
	}
	var let []string
	for _, latest := range []bool{true, false} {
		kept, err := s.ListEvents(ctx, EventFilter{Type: "subject.test", Project: "p1", Latest: latest})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.IsSortedFunc(kept, func(a, b Event) int {
			if latest {
				a, b = b, a
			}
			return cmp.Compare(a.ID, b.ID)
		}) {
			t.Errorf("latest %v: events out of order", latest)
		}
		names := map[string]bool{}
		for _, e := range kept {
			names[recorded[string(mustCompact(t, e.Payload))]] = true
		}
		for name := range mine {
			if !names[name] {
				t.Errorf("latest %v: the project's event %q is missing", latest, name)
			}
		}
		let = let[:0]
		for name := range names {
			if !mine[name] {
				let = append(let, name)
			}
		}
	}
	// Named by a later key than the one that decides: attribution's to refuse.
	if !slices.Equal(let, []string{"missing entity"}) {
		t.Errorf("events of nothing in the project that came through: %q", let)
	}
}

// mustCompact gives a JSON text one spelling, whether Postgres or Go wrote it.
func mustCompact(t *testing.T, raw []byte) []byte {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
