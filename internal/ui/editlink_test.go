package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestPagesLinkToTheBodyEditor: a plan's page links at its SPA edit route
// (WL-REQ-1868); a spec, whose text is its rules', gets none.
func TestPagesLinkToTheBodyEditor(t *testing.T) {
	html := func(t *testing.T, r func(*strings.Builder) error) string {
		t.Helper()
		var b strings.Builder
		if err := r(&b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	ctx := context.Background()
	plan := html(t, func(b *strings.Builder) error {
		return Doc(DocView{Doc: model.Doc{ID: 3, Project: "web", Kind: "plan", Number: 5}}).Render(ctx, b)
	})
	spec := html(t, func(b *strings.Builder) error {
		return Doc(DocView{Doc: model.Doc{ID: 4, Project: "web", Kind: "spec", Number: 89}}).Render(ctx, b)
	})
	for name, c := range map[string]struct {
		page, want string
	}{
		"plan": {plan, `href="/projects/web/plan/5/edit"`},
	} {
		if !strings.Contains(c.page, c.want) {
			t.Errorf("%s page lacks %s", name, c.want)
		}
	}
	if strings.Contains(spec, "/edit\"") {
		t.Errorf("spec page links to the editor")
	}
}
