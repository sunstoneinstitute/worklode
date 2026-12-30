package model_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestDoneRefsEditKeepsAbsentAndNullApart: a client encodes and the server
// decodes the same three edits, and an edit that does not mention the
// declaration never sends the key: null would drop the task's own list.
func TestDoneRefsEditKeepsAbsentAndNullApart(t *testing.T) {
	for name, tc := range map[string]struct {
		edit model.DoneRefsEdit
		wire string // "" for no key at all
	}{
		"absent":  {model.DoneRefsEdit{}, ""},
		"inherit": {model.DoneRefsEdit{Set: true}, `"deliverables":null`},
		"empty":   {model.DoneRefsEdit{Set: true, Refs: []string{}}, `"deliverables":[]`},
		"list":    {model.DoneRefsEdit{Set: true, Refs: []string{"merge", "P-DEL-1"}}, `"deliverables":["merge","P-DEL-1"]`},
	} {
		b, err := json.Marshal(model.EditTaskInput{Deliverables: tc.edit})
		if err != nil {
			t.Fatal(err)
		}
		if tc.wire == "" && strings.Contains(string(b), "deliverables") || !strings.Contains(string(b), tc.wire) {
			t.Errorf("%s: encoded %s, want %q", name, b, tc.wire)
		}
		var back model.EditTaskInput
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(back.Deliverables, tc.edit) {
			t.Errorf("%s: decoded %#v, want %#v", name, back.Deliverables, tc.edit)
		}
	}
	var in model.EditTaskInput
	if err := json.Unmarshal([]byte(`{"deliverables":"merge"}`), &in); err == nil {
		t.Error("a bare string decoded, want an error")
	}
}
