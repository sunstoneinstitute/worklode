package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// draftedSpecs is an accepted spec arranging rules 1, 2 and 3 and a second one
// arranging 1 and 2 of them, with a newer draft of every rule: rule 3 is ada's,
// the others stig's.
func draftedSpecs(t *testing.T) (s *Store, a, b int64) {
	t.Helper()
	s = openDocStore(t)
	s.metrics = newStoreMetrics(prometheus.NewRegistry())
	a = mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"}).ID
	b = mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "b", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# B\n\n## 1. Own {#sec-1}\n\nX.\n"}).ID
	for _, rule := range []string{"P1-REQ-1", "P1-REQ-2"} {
		if _, err := arrangeRule(t, s, b, model.ArrangeRuleInput{Rule: rule}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int64{a, b} {
		if _, _, err := acceptDoc(t, s, id, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	for n, owner := range map[int64]string{1: "stig", 2: "stig", 3: "ada"} {
		setRuleOwner(t, s, "P1", n, owner)
		draftRule(t, s, n, "Draft "+string(rune('0'+n))+".")
	}
	return s, a, b
}

func draftRule(t *testing.T, s *Store, n int64, body string) {
	t.Helper()
	r, err := s.GetRule(context.Background(), "P1", n)
	if err != nil {
		t.Fatal(err)
	}
	if err := editRule(t, s, "P1", n, model.EditRuleInput{Heading: r.Heading, Body: model.Markdown(body)}, "ada"); err != nil {
		t.Fatal(err)
	}
}

func docDrafts(t *testing.T, s *Store, id int64) ([]model.DocDraft, string) {
	t.Helper()
	drafts, text, err := s.DocDrafts(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return drafts, text
}

// asRead is the drafts of rules as a caller sends them back after reading them.
func asRead(drafts []model.DocDraft, rules ...string) []model.AcceptDocRule {
	var out []model.AcceptDocRule
	for _, d := range drafts {
		if slices.Contains(rules, d.Rule) {
			out = append(out, model.AcceptDocRule{Rule: d.Rule, Version: d.Version, SHA256: d.SHA256})
		}
	}
	return out
}

func docVersions(t *testing.T, s *Store, ids ...int64) []int {
	t.Helper()
	var out []int
	for _, id := range ids {
		d, err := s.GetDoc(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, d.Version)
	}
	return out
}

func TestDocDrafts(t *testing.T) {
	t.Parallel()
	s, a, _ := draftedSpecs(t)
	drafts, text := docDrafts(t, s, a)
	var got []string
	for _, d := range drafts {
		got = append(got, strings.Join([]string{d.Rule, d.Anchor, d.Heading, strings.Join(d.Authors, "+"), d.Owner}, " "))
		if d.Version != 2 || len(d.SHA256) != 64 {
			t.Errorf("draft %+v", d)
		}
	}
	plain, err := s.GetDoc(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	sections, err := s.ListDocSections(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for i, sec := range sections {
		want = append(want, strings.Join([]string{sec.Rule, sec.Anchor, sec.Heading, "ada", []string{"stig", "stig", "ada"}[i]}, " "))
	}
	if !slices.Equal(got, want) {
		t.Errorf("drafts = %q, want %q", got, want)
	}
	for _, body := range []string{"Draft 1.", "Draft 2.", "Draft 3."} {
		if !strings.Contains(text, body) || strings.Contains(string(plain.Body), body) {
			t.Errorf("%q must be in the text with drafts and not in the spec's own:\n%s", body, text)
		}
	}
	// A spec's own first drafts are its text, not drafts beside it.
	own := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "c", CreatedBy: "stig", Body: ruleDocV1})
	if drafts, text := docDrafts(t, s, own.ID); len(drafts) != 0 || !strings.Contains(text, "## ") {
		t.Errorf("a draft spec has drafts %+v beside its text:\n%s", drafts, text)
	}
	if _, _, err := s.DocDrafts(context.Background(), 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing spec: %v, want ErrNotFound", err)
	}
}

// TestAcceptDocRules: drafts accepted together land in one transaction, each
// with its own rule.accepted event, and each accepted spec arranging any of
// them moves on by exactly one version (WL-REQ-1925).
func TestAcceptDocRules(t *testing.T) {
	t.Parallel()
	s, a, b := draftedSpecs(t)
	ctx := context.Background()
	for _, id := range []int64{a, b} {
		assignDocReviewers(t, s, id, []string{"ada"})
	}
	before := docVersions(t, s, a, b)
	drafts, _ := docDrafts(t, s, a)
	in := asRead(drafts, "P1-REQ-1", "P1-REQ-2")
	in[0].Substantive = true
	out, err := s.AcceptDocRules(ctx, a, in, "stig")
	if err != nil {
		t.Fatal(err)
	}
	after := docVersions(t, s, a, b)
	if after[0] != before[0]+1 || after[1] != before[1]+1 {
		t.Errorf("spec versions %v, were %v; want one more each", after, before)
	}
	if !slices.Equal(out.Rules, []string{"P1-REQ-1", "P1-REQ-2"}) || len(out.Specs) != 2 || out.Specs[0].Version != after[0] || out.Specs[1].Version != after[1] {
		t.Errorf("answer = %+v", out)
	}
	for _, id := range []int64{a, b} {
		d, err := s.GetDoc(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(d.Body), "Draft 1.") || !strings.Contains(string(d.Body), "Draft 2.") || strings.Contains(string(d.Body), "Draft 3.") {
			t.Errorf("doc %d shows:\n%s", id, d.Body)
		}
	}
	if left, _ := docDrafts(t, s, a); len(left) != 1 || left[0].Rule != "P1-REQ-3" {
		t.Errorf("drafts left = %+v, want rule 3's", left)
	}
	var events, logged, reviews int
	if err := s.db.QueryRow(`
		SELECT (SELECT count(*) FROM events WHERE type = 'rule.accepted' AND payload->>'actor' = 'stig' AND payload->>'rule' IN ('P1-REQ-1', 'P1-REQ-2')),
		       (SELECT count(DISTINCT event_id) FROM state_log l JOIN events e ON e.id = l.event_id
		         WHERE l.entity_kind = 'rule' AND l.change->>'field' = 'rule_status' AND e.type = 'rule.accepted'),
		       (SELECT count(*) FROM tasks WHERE kind = 'review' AND about_rule IS NOT NULL)`).Scan(&events, &logged, &reviews); err != nil {
		t.Fatal(err)
	}
	// Only the first was judged substantive, and both specs arrange it.
	if events != 2 || logged != 2 || reviews != 1 {
		t.Errorf("%d rule.accepted events, %d of them logged on a rule, %d review tasks; want 2, 2, 1", events, logged, reviews)
	}
	if got := testutil.ToFloat64(s.metrics.ruleOps.WithLabelValues("accept_drafts", "ok")); got != 1 {
		t.Errorf("accept_drafts ok = %v, want 1", got)
	}
}

// TestAcceptDocRulesAllOrNothing: one draft that may not be accepted as read
// leaves every rule and spec as it was.
func TestAcceptDocRulesAllOrNothing(t *testing.T) {
	t.Parallel()
	s, a, b := draftedSpecs(t)
	ctx := context.Background()
	drafts, _ := docDrafts(t, s, a)
	mine := asRead(drafts, "P1-REQ-1", "P1-REQ-2")
	before := docVersions(t, s, a, b)
	refuse := func(name string, in []model.AcceptDocRule, id int64, actor string, want error) {
		t.Helper()
		if _, err := s.AcceptDocRules(ctx, id, in, actor); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
		if left, _ := docDrafts(t, s, a); len(left) != 3 {
			t.Errorf("%s: %d drafts left, want 3", name, len(left))
		}
		if got := docVersions(t, s, a, b); !slices.Equal(got, before) {
			t.Errorf("%s: spec versions %v, want %v", name, got, before)
		}
	}
	refuse("another owner's draft among them", asRead(drafts, "P1-REQ-1", "P1-REQ-2", "P1-REQ-3"), a, "stig", ErrForbidden)
	refuse("nobody", mine, a, "", ErrForbidden)
	refuse("no rules", nil, a, "stig", ErrInvalidInput)
	refuse("one rule twice", append(slices.Clone(mine), mine[0]), a, "stig", ErrInvalidInput)
	refuse("a rule the spec does not arrange", asRead(drafts, "P1-REQ-1", "P1-REQ-3"), b, "stig", ErrInvalidInput)
	refuse("no such spec", mine, 9999, "stig", ErrNotFound)
	refuse("a word for a ref", []model.AcceptDocRule{{Rule: "one", Version: 2}}, a, "stig", ErrInvalidInput)

	changed := func(name string, in []model.AcceptDocRule, want ...string) {
		t.Helper()
		_, err := s.AcceptDocRules(ctx, a, in, "stig")
		var stale *DraftsChangedError
		if !errors.As(err, &stale) || !slices.Equal(stale.Rules, want) {
			t.Errorf("%s: %v, want the change of %v", name, err, want)
		}
		if got := docVersions(t, s, a, b); !slices.Equal(got, before) {
			t.Errorf("%s: spec versions %v, want %v", name, got, before)
		}
	}
	old := slices.Clone(mine)
	old[1].Version = 1
	changed("an older version", old, "P1-REQ-2")
	// A draft is rewritten in place: same number, other text.
	draftRule(t, s, 2, "Changed behind your back.")
	changed("rewritten since", mine, "P1-REQ-2")
	fresh, _ := docDrafts(t, s, a)
	if _, err := s.AcceptRule(ctx, "P1", 1, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	before = docVersions(t, s, a, b)
	changed("accepted elsewhere", asRead(fresh, "P1-REQ-1", "P1-REQ-2"), "P1-REQ-1")
	if got := testutil.ToFloat64(s.metrics.ruleOps.WithLabelValues("accept_drafts", "conflict")); got != 3 {
		t.Errorf("accept_drafts conflict = %v, want 3", got)
	}
	// Without the digest, the version number alone decides.
	if _, err := s.AcceptDocRules(ctx, a, []model.AcceptDocRule{{Rule: "P1-RULE-2", Version: 2}}, "stig"); err != nil {
		t.Errorf("by version alone: %v", err)
	}
}

// TestAcceptDocRulesClosedSpec: a withdrawn spec keeps the text it had, so its
// page cannot accept into it.
func TestAcceptDocRulesClosedSpec(t *testing.T) {
	t.Parallel()
	s, a, _ := draftedSpecs(t)
	drafts, _ := docDrafts(t, s, a)
	if _, err := s.db.Exec(`UPDATE docs SET status = 'withdrawn' WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptDocRules(context.Background(), a, asRead(drafts, "P1-REQ-1"), "stig"); !errors.Is(err, ErrBadTransition) {
		t.Errorf("withdrawn spec: %v, want ErrBadTransition", err)
	}
}

// TestAcceptDocRulesLocksProjectsFirst: every write takes the projects it
// changes before their documents and rules, in one order. While another write
// holds the project of a rule that the spec shares with it, accepting the
// spec's drafts has locked nothing the other one still needs.
func TestAcceptDocRulesLocksProjectsFirst(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	if err := s.CreateProject(t.Context(), "p0", "Shared", "P0"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRule(t.Context(), model.AddRuleInput{Project: "p0", Heading: "Shared", Body: "S."}, "stig"); err != nil {
		t.Fatal(err)
	}
	spec := specArranging(t, s, "c", "P0-REQ-1")
	if _, err := s.db.Exec(`UPDATE projects SET approval_flow_name = 'story', approval_flow_rev = 'r1', approval_flow =
		'{"flow": {"name": "story", "milestones": [{"title": "Report", "deliverables": [{"name": "Report", "stage": "report"}]}]}}'`); err != nil {
		t.Fatal(err)
	}
	accept := func() error {
		_, err := s.AcceptDocRules(t.Context(), spec, []model.AcceptDocRule{{Rule: "P1-REQ-1", Version: 1}, {Rule: "P0-REQ-1", Version: 1}}, "stig")
		return err
	}

	other := mustBegin(t, s)
	if _, err := other.Exec(`UPDATE projects SET closed_at = now(), closed_by = 'stig' WHERE id = 'p0'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- accept() }()
	waitForLock(t, s)
	for table, want := range map[string]int{"projects": 1, "docs": 1, "rules": 2} {
		rows, err := s.db.Query(`SELECT 1 FROM ` + table + ` WHERE id::text <> 'p0' FOR UPDATE SKIP LOCKED`)
		if err != nil {
			t.Fatal(err)
		}
		if free, err := scanColumn[int](rows, table); err != nil || len(free) != want {
			t.Errorf("%s not locked while it waits for the first project = %d, %v, want all %d", table, len(free), err, want)
		}
	}
	if err := other.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrProjectClosed) {
		t.Errorf("accept a rule of a project that was closed meanwhile = %v, want ErrProjectClosed", err)
	}
	if _, err := s.db.Exec(`UPDATE projects SET closed_at = NULL, closed_by = NULL`); err != nil {
		t.Fatal(err)
	}
	if err := accept(); err != nil {
		t.Errorf("accept once it is open = %v", err)
	}
}

// TestAcceptSharedRuleLeavesAClosedProject: the accepted spec of a closed
// project keeps the text it had when somebody accepts a new version of a rule
// it shares with a live one, and its reviewers are not asked for an approval
// that nobody can give any more. A review task would wait for it for good.
func TestAcceptSharedRuleLeavesAClosedProject(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	if err := s.CreateProject(t.Context(), "p0", "Shared", "P0"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRule(t.Context(), model.AddRuleInput{Project: "p0", Heading: "Shared", Body: "It must hold."}, "stig"); err != nil {
		t.Fatal(err)
	}
	specs := []int64{specArranging(t, s, "closed", "P0-REQ-1"), specArranging(t, s, "live", "P0-REQ-1"), specArranging(t, s, "live-too", "P0-REQ-1")}
	for _, id := range specs {
		if _, _, err := acceptDoc(t, s, id, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	assignDocReviewers(t, s, specs[0], []string{"ada"})
	for _, q := range []string{`UPDATE docs SET project_id = 'p0' WHERE slug <> 'closed'`,
		`UPDATE projects SET closed_at = now(), closed_by = 'stig' WHERE id = 'p1'`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	before := docVersions(t, s, specs[0])[0]
	if err := editRule(t, s, "P0", 1, model.EditRuleInput{Heading: "Shared", Body: "It must never hold."}, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptRule(t.Context(), "P0", 1, model.AcceptRuleInput{Substantive: true}, "stig"); err != nil {
		t.Fatal(err)
	}
	if got := docVersions(t, s, specs[0])[0]; got != before || strings.Contains(docBody(t, s, specs[0]), "never") {
		t.Errorf("the closed project's spec moved from version %d to %d: %s", before, got, docBody(t, s, specs[0]))
	}
	for _, id := range specs[1:] {
		if !strings.Contains(docBody(t, s, id), "It must never hold.") {
			t.Errorf("the live spec %d did not follow the rule: %s", id, docBody(t, s, id))
		}
	}
	var asked int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM approvals WHERE state = 'awaiting') + (SELECT count(*) FROM tasks WHERE kind = 'review')`).Scan(&asked); err != nil || asked != 0 {
		t.Errorf("approvals and review tasks waiting = %d, %v, want none", asked, err)
	}
}
