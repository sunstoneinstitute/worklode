package cmd

import (
	"context"
	"strings"
	"testing"
)

// TestDocReviewersAddRemoveAndShow: add and remove leave the other reviewers
// assigned (WL-REQ-1658), the view lists the set and who still owes a review.
func TestDocReviewersAddRemoveAndShow(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	for _, a := range []string{"bob", "carol"} {
		if err := st.CreateActor(context.Background(), a, "human", a, false); err != nil {
			t.Fatalf("create actor %s: %v", a, err)
		}
	}
	specFile := writeDocFile(t, docTestBody)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--slug", "rev-spec", "--file", specFile); err != nil {
		t.Fatalf("doc add: %v", err)
	}
	run := func(want string, args ...string) {
		t.Helper()
		out, err := runLode(t, args...)
		if err != nil {
			t.Fatalf("%v: %v\noutput: %s", args, err, out)
		}
		if !strings.Contains(out, want) {
			t.Fatalf("%v output = %q, want %q", args, out, want)
		}
	}

	run("bob", "doc", "reviewers", "add", "bob", "rev-spec")
	run("bob, carol", "doc", "reviewers", "add", "carol", "bob", "rev-spec")
	run("SPEC-1: carol", "doc", "reviewers", "remove", "bob", "rev-spec")
	run("none assigned", "doc", "reviewers", "remove", "carol", "rev-spec")

	run("alice", "doc", "reviewers", "add", "alice", "bob", "rev-spec")
	if _, err := runLode(t, "approval", "request", "rev-spec"); err != nil {
		t.Fatalf("approval request: %v", err)
	}
	run("still owed", "doc", "reviewers", "rev-spec")

	if _, err := runLode(t, "doc", "set", "reviewers", "bob", "rev-spec"); err == nil {
		t.Fatal("lode doc set reviewers: want an unknown-field error, got nil")
	}
}
