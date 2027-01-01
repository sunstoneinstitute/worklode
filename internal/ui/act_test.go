package ui

import (
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestAcceptActionByViewer: WL-REQ-1337's rule about who may press Accept.
// The button is enabled only for the document's owner, because that is the
// only actor store.AcceptDoc admits (WL-REQ-170); everyone else gets it
// disabled with the reason, never hidden.
func TestAcceptActionByViewer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, owner, viewer, reason string
	}{
		{name: "the owner", owner: "alice", viewer: "alice"},
		{name: "another actor", owner: "alice", viewer: "bob", reason: "WL-PLAN-9 is owned by alice"},
		{name: "nobody signed in", owner: "alice", viewer: "", reason: "sign in to accept"},
		{name: "no owner", owner: "", viewer: "bob", reason: "WL-PLAN-9 has no owner to accept it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := progressAcceptAction("p", 7, "WL-PLAN-9", tc.owner, tc.viewer)
			want := ProgressAction{Route: "/api/v1/projects/p/progress/accept", Body: `{"doc":7}`,
				Label: "Accept", Confirm: "Accept WL-PLAN-9", Reason: tc.reason}
			if a != want {
				t.Fatalf("action = %+v; want %+v", a, want)
			}
		})
	}
}

// TestDocActionsOnlyOnDraft: the document page offers Accept on a draft and
// on nothing else — a stale or withdrawn document renders distinctly
// (WL-870) and is not acceptable from the page.
func TestDocActionsOnlyOnDraft(t *testing.T) {
	for _, status := range []string{"accepted", "stale", "withdrawn", "superseded"} {
		v := DocView{Doc: model.Doc{ID: 9, Project: "p", Status: status, Owner: "dana"}, Ref: "WL-PLAN-9", Viewer: "dana"}
		if acts := docActions(v); len(acts) != 0 {
			t.Errorf("%s document carries %+v; want no acts", status, acts)
		}
	}
	v := DocView{Doc: model.Doc{ID: 9, Project: "p", Status: "draft", Owner: "dana"}, Ref: "WL-PLAN-9", Viewer: "erin"}
	acts := docActions(v)
	if len(acts) != 1 || acts[0].Route != "/api/v1/projects/p/progress/accept" || acts[0].Reason != "WL-PLAN-9 is owned by dana" {
		t.Fatalf("draft document as a non-owner = %+v; want a disabled Accept naming the owner", acts)
	}
}
