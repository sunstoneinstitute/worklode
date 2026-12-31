package store

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/progress"
)

const storiesSpecBody = `---
status: draft
---

# Stories

## 1. Sign in {#sec-1}

As a reader I want to sign in.

## 2. Export {#sec-2}

As a reader I want to export.

## 3. Password {#sec-3}

It asks for a password.

## 4. Safety {#sec-4}

It is safe.

## 5. Lockout {#sec-5}

It locks after five tries.

## 6. Error codes {#sec-6}

The codes.

## 7. Backups {#sec-7}

It backs up.
`

// TestProjectProgressByUserStory: a user story holds the live requirements that
// refine it, directly or through a rule of another kind, by number. A catalogue
// is not one of them, a requirement of no user story is listed apart, and a
// plan's covers name the rule whether a spec arranges it or not.
func TestProjectProgressByUserStory(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	spec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "stories", Body: storiesSpecBody, CreatedBy: "stig"})
	id := func(n int64) int64 { return ruleID(t, s, "P1", n) }
	setRuleKind(t, s, 1, designdoc.RuleKindUserStory)
	setRuleKind(t, s, 2, designdoc.RuleKindUserStory)
	setRuleKind(t, s, 4, designdoc.RuleKindPrinciple)
	setRuleKind(t, s, 6, designdoc.RuleKindCatalogue)
	link := func(edges ...[2]int64) {
		t.Helper()
		if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
			for _, e := range edges {
				if err := LinkRules(tx, id(e[0]), id(e[1]), "refines", txEventID(t, tx)); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("link rules: %v", err)
		}
	}
	link([2]int64{5, 4}, [2]int64{4, 1}, [2]int64{3, 1}, [2]int64{6, 1})
	read := func() progress.Input {
		t.Helper()
		in, err := s.ProjectProgressByUserStory(t.Context(), "p1", "stig")
		if err != nil {
			t.Fatalf("ProjectProgressByUserStory: %v", err)
		}
		return in
	}
	rules := func(reqs []progress.Section) (refs []string) {
		for _, r := range reqs {
			refs = append(refs, r.Rule)
		}
		return refs
	}

	// Never accepted, a user story is not on the page; its requirements are.
	if in := read(); len(in.UserStories) != 0 || !slices.Equal(rules(in.NoUserStory), []string{"P1-REQ-3", "P1-REQ-5", "P1-REQ-7"}) {
		t.Errorf("before acceptance = %+v / %v", in.UserStories, rules(in.NoUserStory))
	}

	if _, _, err := acceptDoc(t, s, spec.ID, "stig"); err != nil {
		t.Fatalf("accept the spec: %v", err)
	}
	coveringPlan(t, s, "plan-a", true, "P1-REQ-3")
	in := read()
	if len(in.UserStories) != 2 {
		t.Fatalf("user stories = %+v, want two", in.UserStories)
	}
	signIn, export := in.UserStories[0], in.UserStories[1]
	if signIn.Ref != "P1-US-1" || signIn.Title != "Sign in" || !slices.Equal(rules(signIn.Requirements), []string{"P1-REQ-3", "P1-REQ-5"}) {
		t.Errorf("first user story = %+v", signIn)
	}
	if signIn.Requirements[0].Heading != "Password" {
		t.Errorf("heading = %q, want Password", signIn.Requirements[0].Heading)
	}
	if export.Ref != "P1-US-2" || export.Requirements != nil {
		t.Errorf("second user story = %+v, want no requirement", export)
	}
	if !slices.Equal(rules(in.NoUserStory), []string{"P1-REQ-7"}) {
		t.Errorf("outside every user story = %v, want P1-REQ-7", rules(in.NoUserStory))
	}
	covers := func(in progress.Input) (refs []string) {
		for _, p := range in.Plans {
			for _, c := range p.Covers {
				refs = append(refs, c.Rule)
			}
		}
		return refs
	}
	if got := covers(in); !slices.Equal(got, []string{"P1-REQ-3"}) {
		t.Errorf("covers = %v, want P1-REQ-3", got)
	}

	// A newer draft of a user story keeps it there under the accepted heading.
	if _, err := s.EditRule(t.Context(), "P1", 1, model.EditRuleInput{Heading: "Sign in with a key", Body: "Changed."}, "stig"); err != nil {
		t.Fatalf("edit the user story: %v", err)
	}
	if got := read().UserStories[0]; got.Title != "Sign in" {
		t.Errorf("title with a newer draft = %q, want the accepted one", got.Title)
	}

	// Out of every spec, a requirement still counts, and so does its plan.
	if _, err := s.db.ExecContext(t.Context(), `DELETE FROM doc_rules WHERE rule_id = $1`, id(3)); err != nil {
		t.Fatalf("unarrange: %v", err)
	}
	in = read()
	if got := rules(in.UserStories[0].Requirements); !slices.Equal(got, []string{"P1-REQ-3", "P1-REQ-5"}) {
		t.Errorf("requirements with one in no spec = %v", got)
	}
	if got := covers(in); !slices.Equal(got, []string{"P1-REQ-3"}) {
		t.Errorf("covers of a rule in no spec = %v, want P1-REQ-3", got)
	}

	// A withdrawn user story leaves its requirements outside.
	if _, err := s.db.ExecContext(t.Context(), `UPDATE rules SET status = 'withdrawn' WHERE id = $1`, id(1)); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	in = read()
	if len(in.UserStories) != 1 || !slices.Equal(rules(in.NoUserStory), []string{"P1-REQ-3", "P1-REQ-5", "P1-REQ-7"}) {
		t.Errorf("with the first withdrawn = %+v / %v", in.UserStories, rules(in.NoUserStory))
	}
}
