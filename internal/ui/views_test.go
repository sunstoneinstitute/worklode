package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// TestDocStatusChipDistinct: every document status gets its own chip class,
// so a stale or withdrawn document never reads as a draft (WL-870).
func TestDocStatusChipDistinct(t *testing.T) {
	seen := map[string]string{}
	for _, st := range ns.DesignDocStatuses {
		c := docStatusChip(st)
		if prev, ok := seen[c]; ok {
			t.Errorf("docStatusChip(%q) = %q, same as %q", st, c, prev)
		}
		seen[c] = st
	}
}

// TestDeliverableChipFollowsReportedState pins the page's one substantive
// judgment: a deliverable stores no state (WL-RULE-121), so the chip is
// whatever the newest evidence reported about the declared address, and
// "Declared" only while nothing has reported one.
func TestDeliverableChipFollowsReportedState(t *testing.T) {
	for _, c := range []struct{ state, chip, label string }{
		{"", "declared", "Declared"},
		{"published", "ok", "Published"},
		{"updated", "ok", "Updated"},
		{"deprecated", "warn", "Deprecated"},
		{"removed", "crit", "Removed"},
		{"failed", "crit", "Failed"},
	} {
		if got := deliverableChip(c.state); got != c.chip {
			t.Errorf("deliverableChip(%q) = %q, want %q", c.state, got, c.chip)
		}
		if got := deliverableLabel(c.state); got != c.label {
			t.Errorf("deliverableLabel(%q) = %q, want %q", c.state, got, c.label)
		}
	}
}

// TestDeliverablesPageShowsTheReport renders the page with one observed, one
// user-reported and one unreported row: the observed one shows its state and
// the time the emitter reported and nothing about provenance, the
// user-reported one is labelled as such, the unreported one still says
// Declared, and every row carries its own Report control (WL-RULE-121).
func TestDeliverablesPageShowsTheReport(t *testing.T) {
	reportedAt := time.Date(2026, 8, 19, 9, 12, 0, 0, time.UTC)
	var b strings.Builder
	err := Deliverables(DeliverablesView{
		Page:    PageProps{Title: "Deliverables"},
		Project: CockpitProject{ID: "p", Name: "Project", Key: "P"},
		Groups: []DeliverableGroup{{Rows: []DeliverableRow{
			{
				ID: "P-DEL-1", Name: "Casualties", CreatedAt: reportedAt,
				Artifact:      "bigquery://sunstone-prod/cow/casualties",
				ReportedState: "published", ReportedAt: &reportedAt,
			},
			{
				ID: "P-DEL-2", Name: "Field notes", CreatedAt: reportedAt,
				ReportedState: "published", ReportedAt: &reportedAt,
				ReportedProvenance: "user_reported",
				ReportURL:          "/deliverables/P-DEL-2/report",
			},
			{ID: "P-DEL-3", Name: "Methodology", CreatedAt: reportedAt},
		}}},
	}).Render(context.Background(), &b)
	if err != nil {
		t.Fatalf("render Deliverables: %v", err)
	}
	body := b.String()

	for _, want := range []string{
		`class="chip ok"`, "Published",
		"bigquery://sunstone-prod/cow/casualties",
		"reported 2026-08-19 09:12",
		`class="chip declared"`, "Declared",
		`<div class="def muted">User-reported</div>`,
		`action="/deliverables/P-DEL-2/report"`,
		`<option value="deprecated">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if strings.Contains(body, "are not built yet") || strings.Contains(body, "not built yet") {
		t.Error("the page still says something that can report a deliverable state is unbuilt")
	}
	// Exactly one row is labelled: an observed report must not read as a
	// person's claim, which is the whole point of carrying the provenance.
	if n := strings.Count(body, `<div class="def muted">User-reported</div>`); n != 1 {
		t.Errorf("User-reported labels = %d, want 1", n)
	}
}
