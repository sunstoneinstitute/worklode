package automations

import (
	"errors"
	"strings"
	"testing"
)

func TestParseAnswerAccepts(t *testing.T) {
	for _, tc := range []struct {
		kind AnswerKind
		raw  string
		want Answer
	}{
		{AnswerMatch, `{"match": true}`, Answer{Fires: true}},
		{AnswerMatch, `{"match":false}`, Answer{}},
		{AnswerMatch, " \r\n{\t\"match\" :\n true }\n", Answer{Fires: true}},
		{AnswerChoice, `{"choice": 0}`, Answer{Fires: true, Index: 0}},
		{AnswerChoice, `{"choice": 2}`, Answer{Fires: true, Index: 2}},
		{AnswerChoice, `{"choice": null}`, Answer{}},
	} {
		got, err := ParseAnswer(tc.kind, 3, tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("ParseAnswer(%v, 3, %q) = %+v, %v; want %+v", tc.kind, tc.raw, got, err, tc.want)
		}
	}
}

func TestParseAnswerRejects(t *testing.T) {
	both := []string{
		"", " ", "null", "true", "1", "[]", "{}", `""`, "released", "yes",
		"\ufeff{\"match\": true}",
		"{\"match\": true}\x00",
		"\u00a0{\"choice\": 1}",
		"{'match': true}",
		"{match: true}",
		`[{"match": true}]`, `[{"choice": 1}]`,
		strings.Repeat("[", 1<<20),
		strings.Repeat(" ", 10<<20) + `{"match": true}`,
		strings.Repeat(" ", 10<<20) + `{"choice": 1}`,
	}
	for _, s := range []string{`{"match": true}`, `{"choice": 1}`} {
		both = append(both,
			"```json\n"+s+"\n```", "```\n"+s+"\n```",
			"Sure: "+s, s+" is my answer", s+s, s+"\n"+s, s+",", s+"}",
			s[:len(s)-1], strings.Replace(s, "}", ",}", 1),
			strings.Replace(s, "}", `, "why": "because"}`, 1),
			"/* hi */"+s, `{"answer": `+s+`}`)
	}
	match := []string{
		`{"match": "true"}`, `{"match": 1}`, `{"match": null}`, `{"match": True}`, `{"match": "released"}`,
		`{"Match": true}`, `{"MATCH": true}`, `{"match ": true}`,
		`{"match": false, "match": true}`, `{"match": true, "Match": true}`,
		`{"choice": 0}`, `{"match": true, "choice": 0}`,
	}
	choice := []string{
		`{"choice": 3}`, `{"choice": -1}`, `{"choice": -0}`, `{"choice": +1}`, `{"choice": 01}`,
		`{"choice": 1.0}`, `{"choice": 1e0}`, `{"choice": 0.5}`, `{"choice": 0x1}`,
		`{"choice": "1"}`, `{"choice": "released"}`, `{"choice": released}`,
		`{"choice": [1]}`, `{"choice": true}`, `{"choice": NULL}`,
		`{"choice": 99999999999999999999}`, `{"choice": 18446744073709551617}`, `{"choice": 4294967296}`,
		`{"Choice": 1}`, `{"choice": 1, "choice": 2}`, `{"choice": 1, "Choice": 1}`,
		`{"match": true}`, `{"choice": 1, "match": true}`, `{"choice": ١}`,
	}
	check := func(kind AnswerKind, raws []string) {
		for _, raw := range raws {
			got, err := ParseAnswer(kind, 3, raw)
			if !errors.Is(err, ErrUnparseable) || got != (Answer{}) {
				t.Errorf("ParseAnswer(%v, 3, %.60q) = %+v, %v; want ErrUnparseable", kind, raw, got, err)
			}
			if err != nil && err.Error() != ErrUnparseable.Error() {
				t.Errorf("the error quotes the model: %v", err)
			}
		}
	}
	check(AnswerMatch, append(both, match...))
	check(AnswerChoice, append(both, choice...))
	check(AnswerKind(9), []string{`{"match": true}`, `{"choice": 1}`})
}

// TestResolveStaysInsideTargets walks every index around every legal number of
// targets: the state fired is the listed one or none.
func TestResolveStaysInsideTargets(t *testing.T) {
	all := []string{"a", "b", "c", "d", "e"}
	for n := 1; n <= len(all); n++ {
		ask := Ask{Answer: answerKind(all[:n]), Targets: all[:n]}
		cases := map[string][2]string{
			`{"match": true}`:   {"", "unparseable"},
			`{"match": false}`:  {"", "unparseable"},
			`{"choice": null}`:  {"", "no_choice"},
			`{"choice": "a"}`:   {"", "unparseable"},
			`{"match": "true"}`: {"", "unparseable"},
		}
		for i, raw := range []string{`{"choice": 0}`, `{"choice": 1}`, `{"choice": 2}`, `{"choice": 3}`, `{"choice": 4}`, `{"choice": 5}`} {
			cases[raw] = [2]string{"", "unparseable"}
			if i < n {
				cases[raw] = [2]string{all[i], "choice"}
			}
		}
		if n == 1 {
			for raw := range cases {
				cases[raw] = [2]string{"", "unparseable"}
			}
			cases[`{"match": true}`] = [2]string{"a", "match"}
			cases[`{"match": false}`] = [2]string{"", "no_match"}
		}
		for raw, want := range cases {
			if target, outcome := ask.Resolve(raw); target != want[0] || outcome != want[1] {
				t.Errorf("%d targets, %s: Resolve = %q, %q; want %q, %q", n, raw, target, outcome, want[0], want[1])
			}
		}
	}
	if target, outcome := (Ask{}).Resolve(`{"match": true}`); target != "" || outcome != "unparseable" {
		t.Errorf("no targets: Resolve = %q, %q", target, outcome)
	}
}
