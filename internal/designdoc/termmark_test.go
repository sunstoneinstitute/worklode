package designdoc

import (
	"slices"
	"testing"
)

func TestTermMarks(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []TermMark
	}{
		{"plain and shown text", "A [[Task]] and [[Edge Agent|agents]].", []TermMark{{Term: "Task", Text: "Task"}, {Term: "Edge Agent", Text: "agents"}}},
		{"unmarked words", "A task, [Task] and [Task](/x).", nil},
		{"spaces are trimmed", "[[ Task | tasks ]]", []TermMark{{Term: "Task", Text: "tasks"}}},
		{"code span", "`[[Task]]` and ``[[Plan]] ` `` but [[Rule]]", []TermMark{{Term: "Rule", Text: "Rule"}}},
		{"code span over two lines", "a `b\n[[Task]]` c", nil},
		{"fenced block", "```bash\nif [[ -f x ]]\n```\n\n~~~\n[[Task]]\n~~~\n[[Rule]]", []TermMark{{Term: "Rule", Text: "Rule"}}},
		{"table cell pipe", `| [[Task\|tasks]] |`, []TermMark{{Term: "Task", Text: "tasks"}}},
		{"escaped, link text and empty", `\[[Task]] [[Task]](/x) [[]] [[ ]] [[Task|]] [[Task| ]]`, nil},
		{"escaped closing bracket", `[[Task|\]] [[Task|tasks\]] [[Task\]]`, nil},
		{"escape in the shown text", `[[Task|\*tasks\*x]]`, []TermMark{{Term: "Task", Text: `\*tasks\*x`}}},
		{"escape in the term", `[[done\_state]] [[\*b\*|x]] | [[\*c\|y]] |`, []TermMark{{Term: "done_state", Text: "done_state"}, {Term: "*b*", Text: "x"}, {Term: "*c", Text: "y"}}},
		{"other backslashes in the term", `[[a\b]] [[a\\*b]] [[a\:b]]`, nil},
		{"one line only", "[[Edge\nAgent]]", nil},
	} {
		got := TermMarks(tc.body)
		for i := range got {
			got[i].Start, got[i].End, got[i].TextStart, got[i].TextEnd = 0, 0, 0, 0
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestFindTermMarksOffsets(t *testing.T) {
	text := "é [[Task| tasks]] x"
	m := FindTermMarks(text)
	if len(m) != 1 || text[m[0].Start:m[0].End] != "[[Task| tasks]]" || text[m[0].TextStart:m[0].TextEnd] != "tasks" {
		t.Errorf("offsets: %+v", m)
	}
}
