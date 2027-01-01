package api

import (
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestDocRelationsCoversRule pins that a covers edge to a rule names the rule:
// unarranged, it has no far document and rendered with an empty label.
func TestDocRelationsCoversRule(t *testing.T) {
	rows := docRelations([]model.DocEdge{
		{Type: "covers", ToRule: "WL-REQ-1862"},
		{Type: "covers", ToRule: "WL-REQ-1824", ToDoc: 88, ToKey: "WL", ToSlug: "mcp", ToKind: "spec", ToNumber: 88, ToAnchor: "sec-4"},
	}, mdrender.ProjectKeys{})
	if rows[0].Label != "WL-REQ-1862" || rows[0].URL != "/WL-REQ-1862" {
		t.Errorf("unarranged rule: got %q %q", rows[0].Label, rows[0].URL)
	}
	if !strings.HasPrefix(rows[1].Label, "WL-REQ-1824 (") || !strings.Contains(rows[1].Label, "#sec-4") || rows[1].URL != "/WL-REQ-1824" {
		t.Errorf("arranged rule: got %q %q", rows[1].Label, rows[1].URL)
	}
}
