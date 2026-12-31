package inlineref

import "testing"

func TestRename(t *testing.T) {
	r := Renames{"WL-7": "WL-912", "WL-REQ-15": "WL-REQ-2000", "WL-SPEC-9": "DP-SPEC-3", "WL-RULE-40": "WL-RULE-41"}
	cases := []struct{ in, want string }{
		{"see WL-7 and WL-70", "see WL-912 and WL-70"},
		{"`WL-7` is literal", "`WL-912` is literal"},
		{`quoted "WL-7"`, `quoted "WL-912"`},
		{"rule WL-RULE-15 here", "rule WL-REQ-2000 here"},
		{"rule WL-US-15 here", "rule WL-REQ-2000 here"},
		{"WL-SPEC-9#sec-3 and WL-SPEC-90", "DP-SPEC-3#sec-3 and WL-SPEC-90"},
		{"WL-SPEC-1#rule-40", "WL-SPEC-1#rule-41"},
		{"WL-SPEC-9#rule-40", "DP-SPEC-3#rule-40"},
		{"<https://lode.example/tasks/WL-7>", "WL-912"},
		{"[WL-7](https://lode.example/WL-7)", "[WL-912](WL-912)"},
		{"[the task](https://lode.example/tasks/WL-7)", "[the task](WL-912)"},
		{"a path /WL-7 stays", "a path /WL-7 stays"},
		{"spec 9 stays", "spec 9 stays"},
		{"```\nWL-7\n```\nWL-7", "```\nWL-7\n```\nWL-912"},
		{"WL-7-slug branch", "WL-7-slug branch"},
		{"DP-7 is another project", "DP-7 is another project"},
	}
	for _, c := range cases {
		got, _ := Rename(c.in, r, nil)
		if got != c.want {
			t.Errorf("Rename(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if _, n := Rename("WL-7 WL-7 WL-REQ-15", r, nil); n != 3 {
		t.Errorf("count = %d, want 3", n)
	}
}
