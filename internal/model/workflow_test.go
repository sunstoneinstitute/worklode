package model

import (
	"encoding/json"
	"testing"
)

func TestWorkflowTransitionIsExactlyTwoStates(t *testing.T) {
	t.Parallel()
	var e WorkflowTransition
	if err := json.Unmarshal([]byte(`["merged","released"]`), &e); err != nil || e != (WorkflowTransition{"merged", "released"}) {
		t.Fatalf("decoded %v, %v", e, err)
	}
	for _, in := range []string{`["merged"]`, `["merged","released","ready"]`, `[]`, `"merged"`, `null`, `{"from":"merged"}`} {
		if err := json.Unmarshal([]byte(in), &e); err == nil {
			t.Errorf("%s decoded as %v, want an error", in, e)
		}
	}
}
