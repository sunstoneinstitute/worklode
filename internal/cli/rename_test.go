package cli

import (
	"strings"
	"testing"
)

// TestRenamedNotice: a ref that resolves to another number or project was
// renamed, and another infix on the same rule was not (WL-RULE-1946).
func TestRenamedNotice(t *testing.T) {
	for _, c := range []struct {
		asked, current string
		renamed        bool
	}{
		{"WL-REQ-7", "WL-REQ-7", false},
		{"WL-REQ-7", "WL-RULE-7", false},
		{"WL-RULE-7", "WL-US-7", false},
		{"WL-US-7", "WL-REQ-7", false},
		{"WL-US-7", "WL-US-9", true},
		{"WL-US-7", "DP-US-7", true},
		{"WL-SPEC-7", "WL-PLAN-7", true},
		{"WL-7", "WL-9", true},
	} {
		var b strings.Builder
		RenamedNotice(&b, c.asked, c.current)
		want := ""
		if c.renamed {
			want = c.asked + " was renamed to " + c.current + ".\n"
		}
		if b.String() != want {
			t.Errorf("RenamedNotice(%s, %s) = %q, want %q", c.asked, c.current, b.String(), want)
		}
	}
}
