package eventbus

import (
	"database/sql"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// subclassPattern finds wl:Event subclasses declared in ns/ontology.ttl, e.g.:
//
//	wl:DocumentSubmitted a owl:Class ;
//	    skos:definition "document submission" ;
//	    rdfs:subClassOf wl:Event ;
var subclassPattern = regexp.MustCompile(`(?m)^(wl:\w+) a owl:Class ;\n(?:\s+skos:definition "[^"]*" ;\n)?\s+rdfs:subClassOf wl:Event\b`)

// TestVocabMatchesOntology guards against vocab.go drifting from
// ns/ontology.ttl: every wl:Event subclass declared there must be a key in
// payloadProperties, and vice versa.
func TestVocabMatchesOntology(t *testing.T) {
	data, err := os.ReadFile("../../ns/ontology.ttl")
	if err != nil {
		t.Fatalf("read ontology.ttl: %v", err)
	}

	var fromTTL []string
	for _, m := range subclassPattern.FindAllSubmatch(data, -1) {
		fromTTL = append(fromTTL, string(m[1]))
	}
	if len(fromTTL) == 0 {
		t.Fatal("no wl:Event subclasses found in ontology.ttl; regexp may be stale")
	}
	slices.Sort(fromTTL)

	var fromGo []string
	for typ := range payloadProperties {
		fromGo = append(fromGo, typ)
	}
	slices.Sort(fromGo)

	if !slices.Equal(fromTTL, fromGo) {
		t.Errorf("vocab.go drifted from ns/ontology.ttl\n  ontology.ttl: %v\n  vocab.go:     %v", fromTTL, fromGo)
	}
}

func TestKnownType(t *testing.T) {
	tests := []struct {
		typ  string
		want bool
	}{
		{"wl:DocumentAccepted", true},
		{"wl:DocumentSubmitted", true},
		{"wl:TaskTransitioned", true},
		{"push", false},
	}
	for _, tt := range tests {
		if got := KnownType(tt.typ); got != tt.want {
			t.Errorf("KnownType(%q) = %v, want %v", tt.typ, got, tt.want)
		}
	}
}

// TestStoreTransitionMatchesVocab pins the event internal/store writes for a
// state change to this package's constant and property set, since the store
// cannot import either.
func TestStoreTransitionMatchesVocab(t *testing.T) {
	s := store.OpenTestStore(t)
	ctx := t.Context()
	if err := s.CreateProject(ctx, "proj", "Proj", "PRJ"); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.RecordEvent(store.WithActor(ctx, "stig"), "cli", "cause", "test.cause", nil,
		func(tx *sql.Tx, eventID int64) error {
			task, err := store.CreateTask(tx, time.Now(), store.TaskInput{
				ProjectID: "proj", Title: "t", Priority: "medium", Kind: "feature",
			}, eventID)
			if err != nil {
				return err
			}
			return store.Transition(tx, time.Now(), task.ID, "ready", "completed", eventID)
		})
	if err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := s.DBForTests().QueryRow(`SELECT payload FROM events WHERE type = $1`, TypeTaskTransitioned).Scan(&raw); err != nil {
		t.Fatalf("read the %s event: %v", TypeTaskTransitioned, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["task"] != "PRJ-1" {
		t.Errorf(`payload["task"] = %v, want PRJ-1`, payload["task"])
	}
	delete(payload, "task") // backbone attribution, not a vocabulary property
	if err := validatePayload(TypeTaskTransitioned, keysOf(payload)); err != nil {
		t.Error(err)
	}
	for _, k := range baseProperties {
		if payload[k] == nil {
			t.Errorf("payload has no %s: %s", k, raw)
		}
	}
}
