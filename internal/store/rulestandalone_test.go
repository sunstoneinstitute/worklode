package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestAddRuleStandalone: a rule added without a document is a full rule
// (WL-REQ-1296). It reads back by ref with no arrangement, derives
// references edges from its text, a plan covers it, and the plan's minted
// tasks are governed by it.
func TestAddRuleStandalone(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})

	r, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "Standalone", Body: "Follows P1-SPEC-1#sec-2.", Tags: []string{"x"}}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	if r.Ref != "P1-REQ-4" || r.Status != "draft" || r.Version != 1 || r.Owner != "stig" || r.Kind != "requirement" ||
		len(r.ArrangedIn) != 0 || len(r.Tags) != 1 || r.Tags[0] != "x" {
		t.Errorf("added rule = %+v", r)
	}
	got, err := s.GetRule(ctx, "P1", 4)
	if err != nil {
		t.Fatal(err)
	}
	if got.Heading != "Standalone" || got.Body != "\nFollows P1-SPEC-1#sec-2.\n" {
		t.Errorf("read back = %q %q", got.Heading, got.Body)
	}
	if len(got.Edges) != 1 || got.Edges[0].Type != "references" || got.Edges[0].To != "P1-REQ-3" {
		t.Errorf("edges = %+v, want one references edge to P1-REQ-3", got.Edges)
	}

	plan := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "plan", CreatedBy: "stig",
		Body: "---\nstatus: draft\ncovers: [P1-REQ-4]\n---\n# Plan\n\n## Tasks\n\n### Task 1 — Build it\n\n```yaml\nkind: feature\n```\n\nDo it.\n"})
	_, minted, err := acceptDoc(t, s, plan.ID, "stig")
	if err != nil {
		t.Fatal(err)
	}
	if len(minted) != 1 {
		t.Fatalf("minted %d tasks, want 1", len(minted))
	}
	if g := governingNumbers(t, s, minted[0].ID); !equalInt64s(g, []int64{4}) {
		t.Errorf("minted task governed by %v, want [4]", g)
	}
	got, err = s.GetRule(ctx, "P1", 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.CoveredBy) != 1 || got.CoveredBy[0].Doc != plan.ID {
		t.Errorf("covered_by = %+v", got.CoveredBy)
	}
}

// TestAddRuleUserStory: a user story is added with a WL-US ref, and capability
// is refused by an error that lists the kinds (WL-REQ-1642).
func TestAddRuleUserStory(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	r, err := s.AddRule(context.Background(), model.AddRuleInput{Project: "p1", Heading: "Do things", Body: "B.", Kind: "userstory"}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	if r.Ref != "P1-US-4" || r.Kind != "userstory" {
		t.Errorf("added rule = %s %s, want P1-US-4 userstory", r.Ref, r.Kind)
	}
	_, err = s.AddRule(context.Background(), model.AddRuleInput{Project: "p1", Heading: "H", Kind: "capability"}, "stig")
	if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), strings.Join(designdoc.RuleKinds, ", ")) {
		t.Errorf("capability: %v, want ErrInvalidInput listing the kinds", err)
	}
}

func TestAddRuleRefusals(t *testing.T) {
	s := openDocStore(t)
	s.metrics = newStoreMetrics(prometheus.NewRegistry())
	ctx := context.Background()
	cases := []struct {
		in   model.AddRuleInput
		want error
	}{
		{model.AddRuleInput{Project: "p1", Body: "B."}, ErrInvalidInput},
		{model.AddRuleInput{Project: "p1", Heading: "H", Kind: "informative"}, ErrInvalidInput},
		{model.AddRuleInput{Project: "p1", Heading: "H", Kind: "bogus"}, ErrInvalidInput},
		{model.AddRuleInput{Project: "nope", Heading: "H"}, ErrNotFound},
	}
	for _, c := range cases {
		if _, err := s.AddRule(ctx, c.in, "stig"); !errors.Is(err, c.want) {
			t.Errorf("AddRule(%+v) = %v, want %v", c.in, err, c.want)
		}
	}
	r, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "Term", Kind: "definition"}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	if r.Ref != "P1-RULE-1" || r.Kind != "definition" {
		t.Errorf("definition rule = %s %s", r.Ref, r.Kind)
	}
	if got := testutil.ToFloat64(s.metrics.ruleOps.WithLabelValues("add", "invalid")); got != 3 {
		t.Errorf("add invalid = %v, want 3", got)
	}
}

// TestAcceptRule: only the owner accepts, the newest draft version becomes
// accepted, and a rule with no draft version is refused.
func TestAcceptRule(t *testing.T) {
	s := openDocStore(t)
	s.metrics = newStoreMetrics(prometheus.NewRegistry())
	ctx := context.Background()
	if _, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "H", Body: "B."}, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptRule(ctx, "P1", 1, model.AcceptRuleInput{}, "ada"); !errors.Is(err, ErrForbidden) {
		t.Errorf("non-owner accept: %v, want ErrForbidden", err)
	}
	r, err := s.AcceptRule(ctx, "P1", 1, model.AcceptRuleInput{}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != "accepted" || r.Version != 1 {
		t.Errorf("accepted rule = %s v%d", r.Status, r.Version)
	}
	if _, err := s.AcceptRule(ctx, "P1", 1, model.AcceptRuleInput{}, "stig"); !errors.Is(err, ErrBadTransition) {
		t.Errorf("second accept: %v, want ErrBadTransition", err)
	}
	if _, err := s.AcceptRule(ctx, "P1", 99, model.AcceptRuleInput{}, "stig"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing rule: %v, want ErrNotFound", err)
	}
	if got := testutil.ToFloat64(s.metrics.ruleOps.WithLabelValues("accept", "ok")); got != 1 {
		t.Errorf("accept ok = %v, want 1", got)
	}
}

// setRuleOwner makes owner the owner of rule key-number.
func setRuleOwner(t *testing.T, s *Store, key string, number int64, owner string) {
	t.Helper()
	if err := s.Tx(context.Background(), func(tx *sql.Tx) error {
		return SetRuleMeta(tx, ruleID(t, s, key, number), model.RuleMetaInput{Owner: &owner}, txEventID(t, tx))
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAcceptRuleBumpsArrangingSpecs: editing a rule arranged in two accepted
// specs, then accepting it, bumps both specs' versions; each now shows the
// new text and its prior version still renders the old (WL-REQ-1298).
// A version nobody judged substantive and nothing refers to mints no review.
func TestAcceptRuleBumpsArrangingSpecs(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	a := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	b := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "b", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# B\n\n## 1. Own {#sec-1}\n\nX.\n"})
	if _, err := arrangeRule(t, s, b.ID, model.ArrangeRuleInput{Rule: "P1-REQ-3"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{a.ID, b.ID} {
		if _, _, err := acceptDoc(t, s, id, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	setRuleOwner(t, s, "P1", 3, "stig")
	longAgo := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := s.db.Exec(`UPDATE docs SET updated_at = $1`, longAgo); err != nil {
		t.Fatal(err)
	}
	before := map[int64]int{}
	for _, id := range []int64{a.ID, b.ID} {
		d, err := s.GetDoc(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		before[id] = d.Version
	}

	if err := editRule(t, s, "P1", 3, model.EditRuleInput{Heading: "Two", Body: "C changed."}, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptRule(ctx, "P1", 3, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{a.ID, b.ID} {
		d, err := s.GetDoc(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if d.Version != before[id]+1 || !strings.Contains(string(d.Body), "C changed.") {
			t.Errorf("doc %d: version %d (was %d), body:\n%s", id, d.Version, before[id], d.Body)
		}
		prior, err := s.GetDocVersion(ctx, id, before[id])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(prior.Body, "\nC.\n") || strings.Contains(prior.Body, "C changed.") {
			t.Errorf("doc %d v%d must render the old text:\n%s", id, before[id], prior.Body)
		}
		// The new version is an update of the spec, and the old one keeps its time.
		if !d.UpdatedAt.After(longAgo) || !prior.CreatedAt.Equal(longAgo) {
			t.Errorf("doc %d updated %s, v%d made %s; want now and %s", id, d.UpdatedAt, before[id], prior.CreatedAt, longAgo)
		}
	}
	var reviews int
	if err := s.db.QueryRow(`SELECT count(*) FROM tasks WHERE kind = 'review'`).Scan(&reviews); err != nil {
		t.Fatal(err)
	}
	if reviews != 0 {
		t.Errorf("a non-substantive version minted %d review tasks", reviews)
	}
}

// TestSpecShowsNewestAcceptedRule: a spec that still stores an older version of a
// rule, as one does whose rule was accepted before an accept moved the specs,
// shows the newest accepted version in every read (WL-REQ-1298). A closed spec
// keeps what it has.
func TestSpecShowsNewestAcceptedRule(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := context.Background()
	spec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	setRuleOwner(t, s, "P1", 3, "stig")
	edit := func(heading, body string) {
		t.Helper()
		if err := editRule(t, s, "P1", 3, model.EditRuleInput{Heading: model.Markdown(heading), Body: model.Markdown(body)}, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	edit("Two renamed", "C changed.")
	if _, err := s.AcceptRule(ctx, "P1", 3, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	liveHash := func() (h string) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT `+liveHashSQL[SubjectDoc]+` FROM docs d WHERE id = $1`, spec.ID).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	hash := liveHash()
	if _, err := s.db.Exec(`UPDATE doc_rules SET rule_version = 1 WHERE rule_id = $1`, ruleID(t, s, "P1", 3)); err != nil {
		t.Fatal(err)
	}

	shows := func(when string, version, pending int, heading, text string) {
		t.Helper()
		d, err := s.GetDoc(ctx, spec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if body := string(d.Body); !strings.Contains(body, heading+" (P1-REQ-3)") && !strings.Contains(body, heading+" {") || !strings.Contains(body, "\n"+text+"\n") {
			t.Errorf("%s: body does not show %q and %q:\n%s", when, heading, text, body)
		}
		v, err := s.GetDocVersion(ctx, spec.ID, d.Version)
		if err != nil {
			t.Fatal(err)
		}
		if v.Body != string(d.Body) || v.Rules[2].RuleVersion != version {
			t.Errorf("%s: the current version arranges rule version %d, want %d, with body:\n%s", when, v.Rules[2].RuleVersion, version, v.Body)
		}
		secs, err := s.ListDocSections(ctx, spec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if secs[2].Heading != heading || secs[2].Pending != pending {
			t.Errorf("%s: section %q pending %d, want %q and %d", when, secs[2].Heading, secs[2].Pending, heading, pending)
		}
		r, err := s.GetRule(ctx, "P1", 3)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.ArrangedIn[0].RuleVersion; got != version {
			t.Errorf("%s: rule is arranged at version %d, want %d", when, got, version)
		}
	}
	shows("accepted", 2, 0, "Two renamed", "C changed.")
	if got := liveHash(); got != hash {
		t.Errorf("the index hashes another text than the spec shows")
	}
	// A write keeps the text shown and stores its version; the version it
	// replaces keeps the one it was written with.
	cur, err := s.GetDoc(ctx, spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := reviseDoc(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := updateRevision(t, s, spec.ID, strings.Replace(string(cur.Body), "\nA.\n", "\nA changed.\n", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptRevision(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if got := arrangementOf(t, s, spec.ID)[2].RuleVersion; got != 2 {
		t.Errorf("after a write the spec stores rule version %d, want 2", got)
	}
	shows("after a write", 2, 0, "Two renamed", "C changed.")
	old, err := s.GetDocVersion(ctx, spec.ID, cur.Version)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(old.Body, "\nC.\n") || old.Rules[2].RuleVersion != 1 {
		t.Errorf("the replaced version arranges rule version %d, want 1, with body:\n%s", old.Rules[2].RuleVersion, old.Body)
	}

	edit("Two renamed", "C drafted.")
	if _, err := s.db.Exec(`UPDATE doc_rules SET rule_version = 1`); err != nil {
		t.Fatal(err)
	}
	shows("newer draft", 2, 3, "Two renamed", "C changed.")
	if _, err := s.db.Exec(`UPDATE docs SET status = 'withdrawn'`); err != nil {
		t.Fatal(err)
	}
	shows("withdrawn spec", 1, 3, "Two", "C.")
}

// TestAcceptRuleSubstantiveGates: a version its author judges substantive
// marks the accepted plan covering the rule stale. Only when two accepted specs
// arrange the rule does it request approval on each with a reviewer other than
// the accepting actor, and mint one review task about the rule version
// (WL-REQ-1679, WL-REQ-1929).
func TestAcceptRuleSubstantiveGates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		specs     int
		reviewers []string
		approvals int // specs asked to approve
		reviews   int
	}{
		{"no reviewers", 2, nil, 0, 0},
		{"accepting actor is the only reviewer", 2, []string{"stig"}, 0, 0},
		{"one spec, another reviewer", 1, []string{"stig", "ada"}, 0, 0},
		{"two specs, another reviewer", 2, []string{"stig", "ada"}, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testAcceptRuleSubstantive(t, tc.specs, tc.reviewers, tc.approvals, tc.reviews)
		})
	}
}

func testAcceptRuleSubstantive(t *testing.T, specs int, reviewers []string, approvals, want int) {
	s := openDocStore(t)
	ctx := context.Background()
	spec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	arranging := []int64{spec.ID}
	if specs == 2 {
		arranging = append(arranging, acceptSpecArranging(t, s, "P1-REQ-1"))
	}
	plan := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "pl", Body: governedPlanBody, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, plan.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	setRuleOwner(t, s, "P1", 1, "stig")
	if reviewers != nil {
		for _, id := range arranging {
			assignDocReviewers(t, s, id, reviewers)
		}
	}
	if err := editRule(t, s, "P1", 1, model.EditRuleInput{Heading: "One", Body: "A narrowed."}, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptRule(ctx, "P1", 1, model.AcceptRuleInput{Substantive: true}, "stig"); err != nil {
		t.Fatal(err)
	}
	var reviews, about int
	if err := s.db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE about_rule = $1 AND about_rule_version = 2 AND about_doc IS NULL)
		FROM tasks WHERE kind = 'review'`, ruleID(t, s, "P1", 1)).Scan(&reviews, &about); err != nil {
		t.Fatal(err)
	}
	if reviews != want || about != want {
		t.Errorf("review tasks = %d, about the rule version = %d, want %d", reviews, about, want)
	}
	if got := awaitingDocs(t, s); len(got) != approvals {
		t.Errorf("docs awaiting approval = %v, want %d", got, approvals)
	}
	if d, err := s.GetDoc(ctx, plan.ID); err != nil || d.Status != "stale" {
		t.Errorf("covering plan = %v %v, want stale", d.Status, err)
	}
}

// acceptSpecArranging accepts a second spec that arranges rule.
func acceptSpecArranging(t *testing.T, s *Store, rule string) int64 {
	t.Helper()
	b := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "b", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# B\n\n## 1. Own {#sec-1}\n\nX.\n"})
	if _, err := arrangeRule(t, s, b.ID, model.ArrangeRuleInput{Rule: rule}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := acceptDoc(t, s, b.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	return b.ID
}

// awaitingDocs is the entity ids of the documents with an awaiting approval.
func awaitingDocs(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT DISTINCT entity_id FROM approvals WHERE entity_kind = 'doc' AND state = 'awaiting'`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := scanColumn[string](rows, "docs awaiting approval")
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// TestAcceptRevisionApprovesSharedRuleElsewhere: a spec revision landing a
// rule version also arranged in a second accepted spec requests approval on
// that spec only, and mints one review task (WL-REQ-1679).
func TestAcceptRevisionApprovesSharedRuleElsewhere(t *testing.T) {
	s := openDocStore(t)
	spec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	other := acceptSpecArranging(t, s, "P1-REQ-1")
	for _, id := range []int64{spec.ID, other} {
		assignDocReviewers(t, s, id, []string{"ada"})
	}
	if err := reviseDoc(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := updateRevision(t, s, spec.ID, strings.Replace(ruleDocV1, "\nA.\n", "\nA calls `Frob()`.\n", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptRevision(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if got, want := awaitingDocs(t, s), []string{DocEntityID(other)}; !slices.Equal(got, want) {
		t.Errorf("docs awaiting approval = %v, want %v", got, want)
	}
	var reviews int
	if err := s.db.QueryRow(`SELECT count(*) FROM tasks WHERE kind = 'review'`).Scan(&reviews); err != nil {
		t.Fatal(err)
	}
	if reviews != 1 {
		t.Errorf("review tasks = %d, want 1", reviews)
	}
}

// TestAcceptRevisionGatesRuleVersions: a spec revision that adds a code span
// to one rule trips the gate for that rule and marks the plan covering it
// stale; a rule left unchanged, and one reworded without tripping a check,
// trip nothing (WL-REQ-1298). No other spec is bumped, so no approval is
// requested and no review is minted (WL-REQ-1929).
func TestAcceptRevisionGatesRuleVersions(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	spec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	plan := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "pl", Body: governedPlanBody, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, plan.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := reviseDoc(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	v2 := strings.Replace(ruleDocV1, "\nA.\n", "\nA calls `Frob()`.\n", 1)
	v2 = strings.Replace(v2, "\nC.\n", "\nC reworded.\n", 1)
	if err := updateRevision(t, s, spec.ID, v2); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptRevision(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	var gated, others int
	if err := s.db.QueryRow(`SELECT count(*) FILTER (WHERE payload ? 'P1-REQ-1'),
		count(*) FILTER (WHERE payload ?| array['P1-REQ-2', 'P1-REQ-3']) FROM events`).Scan(&gated, &others); err != nil {
		t.Fatal(err)
	}
	if gated != 1 || others != 0 {
		t.Errorf("gated events: P1-REQ-1 = %d, other rules = %d, want 1 and 0", gated, others)
	}
	var reviews int
	if err := s.db.QueryRow(`SELECT count(*) FROM tasks WHERE kind = 'review'`).Scan(&reviews); err != nil {
		t.Fatal(err)
	}
	if reviews != 0 {
		t.Errorf("review tasks = %d, want 0: the accept requested no approval", reviews)
	}
	if d, err := s.GetDoc(ctx, plan.ID); err != nil || d.Status != "stale" {
		t.Errorf("covering plan = %v %v, want stale", d.Status, err)
	}
}

// TestAcceptRuleUnderOpenRevision: a candidate revision opened before a rule
// version was accepted still holds the older text; landing it keeps the
// accepted version rather than writing the older text back as a new one.
func TestAcceptRuleUnderOpenRevision(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	a := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := reviseDoc(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	setRuleOwner(t, s, "P1", 3, "stig")
	if err := editRule(t, s, "P1", 3, model.EditRuleInput{Heading: "Two", Body: "C changed."}, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptRule(ctx, "P1", 3, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptRevision(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	r, err := s.GetRule(ctx, "P1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != 2 || r.Status != "accepted" {
		t.Errorf("rule after landing = v%d %s, want accepted v2", r.Version, r.Status)
	}
	if body := docBody(t, s, a.ID); !strings.Contains(body, "C changed.") {
		t.Errorf("landed spec lost the accepted text:\n%s", body)
	}
}

// TestArrangeRuleShowsAcceptedVersion: a rule with a pending draft is
// arranged at its accepted version, and the spec marks the draft
// (WL-REQ-1298).
func TestArrangeRuleShowsAcceptedVersion(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	a := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := editRule(t, s, "P1", 3, model.EditRuleInput{Heading: "Two", Body: "C draft."}, "stig"); err != nil {
		t.Fatal(err)
	}
	b := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "b", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# B\n\n## 1. Own {#sec-1}\n\nX.\n"})
	if _, err := arrangeRule(t, s, b.ID, model.ArrangeRuleInput{Rule: "P1-REQ-3"}); err != nil {
		t.Fatal(err)
	}
	if body := docBody(t, s, b.ID); !strings.Contains(body, "\nC.\n") || strings.Contains(body, "C draft.") {
		t.Errorf("arranged spec must show the accepted version:\n%s", body)
	}
	secs, err := s.ListDocSections(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(secs) != 2 || secs[1].Pending != 2 || secs[1].Rule != "P1-REQ-3" {
		t.Errorf("sections = %+v, want sec-2 pending v2 of P1-REQ-3", secs)
	}
}

// TestAcceptRuleOwnedByArrangingSpec: a rule minted from a spec section has
// no owner of its own, so the owner of the lowest-id spec arranging it
// accepts it (WL-REQ-1296). The owner of a later arranging spec is
// refused, and an unarranged rule with no owner is refused naming the fix.
func TestAcceptRuleOwnedByArrangingSpec(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	b := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "b", CreatedBy: "ada",
		Body: "---\nstatus: draft\n---\n# B\n\n## 1. Own {#sec-1}\n\nX.\n"})
	if _, err := arrangeRule(t, s, b.ID, model.ArrangeRuleInput{Rule: "P1-REQ-3"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptRule(ctx, "P1", 3, model.AcceptRuleInput{}, "ada"); !errors.Is(err, ErrForbidden) {
		t.Errorf("later spec's owner accept: %v, want ErrForbidden", err)
	}
	if _, err := s.AcceptRule(ctx, "P1", 3, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatalf("first spec's owner accept: %v", err)
	}

	r, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "Loose", Body: "B."}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	num := r.Number
	setRuleOwner(t, s, "P1", num, "")
	_, err = s.AcceptRule(ctx, "P1", num, model.AcceptRuleInput{}, "stig")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "lode rule set owner") {
		t.Errorf("unarranged ownerless accept: %v, want ErrForbidden naming lode rule set owner", err)
	}
}
