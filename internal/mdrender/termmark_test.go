package mdrender

import (
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
)

func TestTermMarks(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []designdoc.TermMark
	}{
		{"plain and shown text", "A [[Task]] and [[Edge Agent|agents]].", []designdoc.TermMark{{Term: "Task", Text: "Task"}, {Term: "Edge Agent", Text: "agents"}}},
		{"unmarked words", "A task, [Task] and [Task](/x).", nil},
		{"spaces are trimmed", "[[ Task | tasks ]]", []designdoc.TermMark{{Term: "Task", Text: "tasks"}}},
		{"code span", "`[[Task]]` and ``[[Plan]] ` `` but [[Rule]]", []designdoc.TermMark{{Term: "Rule", Text: "Rule"}}},
		{"code span over two lines", "a `b\n[[Task]]` c", nil},
		{"fenced block", "```bash\nif [[ -f x ]]\n```\n\n~~~\n[[Task]]\n~~~\n[[Rule]]", []designdoc.TermMark{{Term: "Rule", Text: "Rule"}}},
		{"table cell pipe", `| [[Task\|tasks]] |`, []designdoc.TermMark{{Term: "Task", Text: "tasks"}}},
		{"escaped, link text and empty", `\[[Task]] [[Task]](/x) [[]] [[ ]] [[Task|]] [[Task| ]]`, nil},
		{"escaped closing bracket", `[[Task|\]] [[Task|tasks\]] [[Task\]]`, nil},
		{"escape in the shown text", `[[Task|\*tasks\*x]]`, []designdoc.TermMark{{Term: "Task", Text: `\*tasks\*x`}}},
		{"escape in the term", `[[done\_state]] [[\*b\*|x]] | [[\*c\|y]] |`, []designdoc.TermMark{{Term: "done_state", Text: "done_state"}, {Term: "*b*", Text: "x"}, {Term: "*c", Text: "y"}}},
		{"other backslashes in the term", `[[a\b]] [[a\\*b]] [[a\:b]]`, nil},
		{"one line only", "[[Edge\nAgent]]", nil},
		{"escaped backticks", "\\`[[Task]]\\` and [[a\\`b\\`c]]", []designdoc.TermMark{{Term: "Task", Text: "Task"}, {Term: "a`b`c", Text: "a`b`c"}}},
		{"a backtick in each of two list items", "- a ` [[Task]]\n- b ` c", []designdoc.TermMark{{Term: "Task", Text: "Task"}}},
		{"a parenthesis that makes no link", `[[Task]]\(x) [[Plan]](x y`, []designdoc.TermMark{{Term: "Task", Text: "Task"}, {Term: "Plan", Text: "Plan"}}},
		{"link text, caption and HTML", "[a [[Task]]](/x) ![b [[Plan]]](/y) <b>[[Rule]]</b>\n\n<div>\n[[Spec]]\n</div>", []designdoc.TermMark{{Term: "Task", Text: "Task"}, {Term: "Plan", Text: "Plan"}, {Term: "Rule", Text: "Rule"}, {Term: "Spec", Text: "Spec"}}},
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
