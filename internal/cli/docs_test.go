package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// TestDocStatusBannerDistinct: every status but accepted gets its own banner,
// so an old version never reads as current (WL-870). Accepted is the current
// state and stays banner-free.
func TestDocStatusBannerDistinct(t *testing.T) {
	seen := map[string]string{}
	for _, st := range ns.DesignDocStatuses {
		b := docStatusBanner(model.Doc{Status: st})
		if st == "accepted" {
			if b != "" {
				t.Errorf("docStatusBanner(accepted) = %q, want none", b)
			}
			continue
		}
		if b == "" {
			t.Errorf("docStatusBanner(%q) is empty", st)
		}
		if prev, ok := seen[b]; ok {
			t.Errorf("docStatusBanner(%q) = %q, same as %q", st, b, prev)
		}
		seen[b] = st
	}
}

const inlineSpecBody = `---
status: accepted
---

# A spec

## 1. Scope {#sec-1}

Scope body.

## 2. Model {#sec-2}

Model body.
`

// TestInlineDocNotesMarksPatchedSections is WL-REQ-170's render: a patched
// section carries the marker and its notes inline, and an unpatched
// neighbour carries neither.
func TestInlineDocNotesMarksPatchedSections(t *testing.T) {
	out := InlineDocNotes(inlineSpecBody,
		[]model.DocNote{{Anchor: "sec-2", Body: "tightened the wording", CreatedBy: "stig"}},
		[]model.DocSection{{Anchor: "sec-1", Patched: true}, {Anchor: "sec-2"}})

	sec1, sec2, ok := strings.Cut(out, "## 2. Model")
	if !ok {
		t.Fatalf("render lost the second section:\n%s", out)
	}
	if !strings.Contains(sec1, docPatchedMarker) {
		t.Errorf("patched section carries no marker:\n%s", sec1)
	}
	if strings.Contains(sec2, docPatchedMarker) {
		t.Errorf("unpatched section carries the marker:\n%s", sec2)
	}
	if !strings.Contains(sec2, "tightened the wording") {
		t.Errorf("note not folded into its section:\n%s", sec2)
	}
}

// TestInlineDocNotesMarksPendingDrafts: a section whose rule has a newer
// draft version carries the pending marker naming it (WL-REQ-1298).
func TestInlineDocNotesMarksPendingDrafts(t *testing.T) {
	out := InlineDocNotes(inlineSpecBody, nil,
		[]model.DocSection{{Anchor: "sec-1"}, {Anchor: "sec-2", Rule: "WL-REQ-7", Pending: 3}})
	sec1, sec2, _ := strings.Cut(out, "## 2. Model")
	want := designdoc.PendingMarker("WL-REQ-7", 3)
	if strings.Contains(sec1, want) || !strings.Contains(sec2, want) {
		t.Errorf("pending marker belongs under sec-2 only:\n%s", out)
	}
}

// TestInlineDocNotesUntouchedWithoutMarksOrNotes: the common case returns the
// body verbatim rather than round-tripping it through the parser.
func TestInlineDocNotesUntouchedWithoutMarksOrNotes(t *testing.T) {
	if got := InlineDocNotes(inlineSpecBody, nil, []model.DocSection{{Anchor: "sec-1"}}); got != inlineSpecBody {
		t.Errorf("body was rewritten with nothing to fold:\n%s", got)
	}
}

// TestDocDetailRenderFlagsStaleness is WL-REQ-170's rendering rule on
// `lode doc show`: a stale document leads with a banner, a `requires` edge
// whose target is stale says so on its own line, and a spec section covered
// by a stale plan is named in the sections table. A current target picks up
// no suffix.
func TestDocDetailRenderFlagsStaleness(t *testing.T) {
	var buf strings.Builder
	DocDetailRender(&buf, model.DocDetail{
		Doc: model.Doc{
			ID: 7, Title: "A spec", Project: "p1", ProjectKey: "WL", Kind: "spec", Number: 25,
			Slug: "025-a", Status: "stale", Version: 3,
			UpdatedAt: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC),
		},
		Sections: []model.DocSection{
			{Anchor: "sec-1", Number: "1", Heading: "Scope"},
			{Anchor: "sec-2", Number: "2", Heading: "Model"},
		},
		Edges: []model.DocEdge{
			{Type: "requires", ToDoc: 9, ToSlug: "004-backbone", ToKey: "WL", ToKind: "spec", ToNumber: 4, ToAnchor: "sec-6", ToStatus: "stale"},
			{Type: "requires", ToDoc: 10, ToSlug: "006-graph", ToKey: "WL", ToKind: "spec", ToNumber: 6, ToStatus: "accepted"},
		},
		EdgesIn: []model.DocEdge{
			{Type: "isCoveredBy", FromAnchor: "sec-2", ToDoc: 11, ToSlug: "210-plan", ToKey: "WL", ToKind: "plan", ToNumber: 210, ToStatus: "stale"},
			{Type: "isCoveredBy", FromAnchor: "sec-1", ToDoc: 12, ToSlug: "211-plan", ToStatus: "accepted"},
		},
	})
	out := buf.String()
	for _, want := range []string{
		"STALE since " + LocalTime(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)) +
			" — re-planning owed (WL-REQ-170)",
		"WL-SPEC-25 requires WL-SPEC-4#sec-6 (stale)",
		"COVERED BY",
		"covered by WL-PLAN-210 (stale)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q, want it to contain %q", out, want)
		}
	}
	if strings.Contains(out, "006-graph (stale)") {
		t.Errorf("output = %q, want no stale suffix on an accepted target", out)
	}
	// 211-plan is still listed as an inbound edge; what it must not do is
	// flag sec-1, which it covers and has not left stale.
	if strings.Contains(out, "covered by 211-plan") {
		t.Errorf("output = %q, want no coverage flag for a current covering plan", out)
	}
}

// TestDocDetailRenderWithdrawnBanner: the second status WL-REQ-170 serves
// differently gets its own banner, and a document in good standing gets none
// and no COVERED BY column.
func TestDocDetailRenderWithdrawnBanner(t *testing.T) {
	var withdrawn, accepted strings.Builder
	base := model.DocDetail{
		Doc:      model.Doc{ID: 7, Title: "A spec", Slug: "025-a", Status: "withdrawn"},
		Sections: []model.DocSection{{Anchor: "sec-1", Number: "1", Heading: "Scope"}},
	}
	DocDetailRender(&withdrawn, base)
	if !strings.Contains(withdrawn.String(), "WITHDRAWN since") {
		t.Errorf("output = %q, want a withdrawn banner", withdrawn.String())
	}

	base.Status = "accepted"
	DocDetailRender(&accepted, base)
	out := accepted.String()
	if strings.Contains(out, "WITHDRAWN") || strings.Contains(out, "STALE") {
		t.Errorf("output = %q, want no banner on an accepted document", out)
	}
	if strings.Contains(out, "COVERED BY") {
		t.Errorf("output = %q, want no coverage column when nothing is stale", out)
	}
}

// TestDocUnresolvedTableShowsAge: `lode doc list --unresolved`'s extra column
// is what makes the view readable — the age of the document, in days.
func TestDocUnresolvedTableShowsAge(t *testing.T) {
	var buf strings.Builder
	DocUnresolvedTable(&buf, []model.Doc{{
		ProjectKey: "WL", Kind: "spec", Number: 25, Title: "A spec", Status: "accepted",
		UpdatedAt: time.Now().Add(-45 * 24 * time.Hour),
	}})
	out := buf.String()
	if !strings.Contains(out, "AGE") || !strings.Contains(out, "45d") {
		t.Errorf("output = %q, want an AGE column reading 45d", out)
	}
}

func TestDocVersionsTableMarksNormalize(t *testing.T) {
	var b strings.Builder
	DocVersionsTable(&b, []model.DocVersionSummary{
		{Version: 3, Title: "T", Change: "normalize"},
		{Version: 2, Title: "T", Change: "edit", Accepted: true},
	})
	lines := strings.Split(b.String(), "\n")
	if len(lines) < 3 || !strings.HasSuffix(strings.TrimSpace(lines[1]), "no") || !strings.HasSuffix(strings.TrimSpace(lines[2]), "yes") || !strings.Contains(lines[0], "CHANGE") || !strings.Contains(lines[1], "normalize") || strings.Contains(lines[2], "normalize") {
		t.Errorf("table:\n%s", b.String())
	}
}
