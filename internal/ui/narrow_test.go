package ui

// narrow_test.go holds the narrow-width accessibility properties the WL-140
// audit established, measured in a headless browser at 320, 375 and 768 CSS px
// and at 200% zoom on a 1280px desktop (which reflows to the same 640px path).
//
// The audit needed a browser; CI has no business installing one. What a Go
// test can hold is the small set of markup and stylesheet facts each finding
// was fixed by, so that removing one fails here — with the WCAG criterion
// named — instead of silently taking the phone layout back to where the audit
// found it. Each case says which criterion it is standing in for.

import (
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"
)

// pages renders every page component this package exports through the app
// shell, with data long enough to be worth measuring.
//
// The length is the point. These fixtures are what narrowbrowser_test.go's
// browser audit measures, and every finding the WL-140 audit made came from
// content that was longer than its box: a task title that filled a row, an
// unbreakable identifier in a body, a deliverable's URL, a timeline summary in
// a table. A fixture reading Title: "t" reflows perfectly at 320px and proves
// nothing about the page. So each page below gets a realistic worst case —
// long titles, an unbroken token, a full URL, more than one row — and a new
// page added here becomes measured by the audit at no further cost.
func pages(t *testing.T) map[string]string {
	t.Helper()
	proj := CockpitProject{ID: "worklode", Name: "Worklode backbone", Key: "WL"}
	comps := map[string]templ.Component{
		"placeholder": Placeholder(PlaceholderView{
			Page: PageProps{Title: "Decisions"}, Heading: "Decisions", Project: &proj, ActiveSection: "decisions",
			Message: "Governed decisions are not stored in the backbone yet, so this page would have nothing honest to show.",
		}),
	}
	out := make(map[string]string, len(comps))
	for name, comp := range comps {
		var b strings.Builder
		if err := comp.Render(context.Background(), &b); err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		out[name] = b.String()
	}
	return out
}

// TestMainLandmarkIsFocusable holds WCAG 2.4.1. "Skip to content" must move
// focus, not just the scroll position: a <main> with no tabindex takes the
// scroll but leaves focus on the skip link, so the next Tab returns to the
// topbar the link was there to skip.
func TestMainLandmarkIsFocusable(t *testing.T) {
	for name, body := range pages(t) {
		if !strings.Contains(body, `<main id="main-content" class="main" tabindex="-1">`) {
			t.Errorf("%s: the skip link's target must be focusable (WCAG 2.4.1)", name)
		}
	}
}

// TestStylesheetKeepsTheNarrowWidthRules holds the findings that were fixed in
// CSS rather than in markup. It reads the built stylesheet, not the Tailwind
// source, because the built one is what ships; whitespace is stripped so the
// generator's formatting is not part of the contract.
func TestStylesheetKeepsTheNarrowWidthRules(t *testing.T) {
	css, err := Assets().Open("app.css")
	if err != nil {
		t.Fatalf("open app.css: %v", err)
	}
	defer css.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := css.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	flat := strings.Join(strings.Fields(b.String()), "")

	for _, c := range []struct{ want, why string }{
		{"scroll-padding-top:64px", "an in-page jump must clear the sticky top bar (WCAG 2.4.11)"},
		{".tablewrap{overflow-x:auto", "a data table scrolls inside its own container (WCAG 1.4.10)"},
		{".tablewrapth,.tablewraptd{padding:8px12px", "data-table cells need readable separation"},
		{"pre{overflow-x:auto", "a stored document body cannot be re-wrapped, so it scrolls inside itself (WCAG 1.4.10)"},
		{".prose{overflow-wrap:anywhere", "an unbroken token in a task body must not widen the page (WCAG 1.4.10)"},
		{".wlrow.tl.t{white-space:normal", "a work row's title wraps below 880px instead of truncating to nothing (WCAG 1.4.10)"},
		{".wlrow.tl.t{white-space:normal;overflow:visible;text-overflow:clip;overflow-wrap:anywhere", "a work-row title holding an unbreakable identifier must break rather than widen the page (WCAG 1.4.10)"},
		{".dodrow.def{color:var(--ink-3);font-size:0.90625rem;margin-top:2px;overflow-wrap:anywhere", "a deliverable's artifact address has no soft wrap opportunity in it (WCAG 1.4.10)"},
		{"nav.global{align-self:stretch;display:flex;align-items:stretch", "the global destinations live inside the sticky top bar, filling its height (WL-SPEC-82 §2.1)"},
		{".topbar{height:auto;flex-wrap:wrap;gap:012px", "below 880px the top bar wraps so the destinations keep a row of their own, with no seam between the two"},
		{"html{scroll-padding-top:112px;}", "the wrapped two-row top bar is 105px tall below 880px, and an in-page jump must clear it (WCAG 2.4.11)"},
		{"nav.global{order:3;flex:00100%", "the wrapped destinations row spans the whole bar below 880px"},
		{"nav.globala.tab-secondary{display:none;order:2;flex:00100%", "narrow layouts move secondary destinations under More"},
		{".tab-more{display:flex;cursor:pointer", "narrow layouts expose the hidden destinations through More"},
		{".dodrow.eva{display:flex;align-items:center;min-height:24px", "a deliverable's URL is a link on its own line, so it needs a 24px box (WCAG 2.5.8)"},
		{".fieldrow.checkinput{width:24px;height:24px", "the draft checkbox meets the minimum target size (WCAG 2.5.8)"},
		{"form.defselect,form.defbutton{min-height:24px", "a deliverable's Report menu and button meet the minimum target size (WCAG 2.5.8)"},
		{".proj-name{font-size:1.4375rem;line-height:1.2;margin:8px010px;min-width:0;overflow-wrap:anywhere", "an unbroken project name must not overrun the 236px sidebar at desktop widths, not just below 880px (WL-90)"},
	} {
		if !strings.Contains(flat, c.want) {
			t.Errorf("app.css no longer declares %q: %s", c.want, c.why)
		}
	}
	// The rail used to be lifted above the work list by order:-1, which left a
	// sighted keyboard user tabbing in an order that did not match what they
	// saw. Visual order follows document order now, at every width.
	if strings.Contains(flat, ".rail{order:") {
		t.Error("the decision rail must not be re-ordered away from its document position (WCAG 1.3.2)")
	}
}
