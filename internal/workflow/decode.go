package workflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Decode reads a project's workflows from JSON: what GET and PUT
// /projects/{id}/workflows exchange and `lode project set workflow` takes as a
// file. The author may be nobody's programmer, so a value of the wrong shape or
// an unknown key is refused in the words of the file, with what belongs there.
// An unknown key is an error because a misspelt "transitions" would otherwise
// allow every step. The warnings of a response are skipped. Validate checks the
// rest.
func Decode(raw []byte) (model.ProjectWorkflows, error) {
	var pw model.ProjectWorkflows
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&v); err != nil {
		return pw, notJSON(raw, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return pw, errors.New("text follows the JSON object")
	}
	if err := checkShape(v); err != nil {
		return pw, err
	}
	// What was checked and not raw, in which a key may stand twice.
	checked, err := json.Marshal(v)
	if err != nil {
		return pw, err
	}
	return pw, json.Unmarshal(checked, &pw)
}

func notJSON(raw []byte, err error) error {
	var syntax *json.SyntaxError
	switch {
	case errors.Is(err, io.EOF):
		return errors.New("it is empty")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("not valid JSON: it ends before the object is closed")
	case errors.As(err, &syntax):
		before := raw[:min(int(syntax.Offset), len(raw))]
		return fmt.Errorf("not valid JSON, at line %d: %w", 1+bytes.Count(before, []byte("\n")), err)
	}
	return fmt.Errorf("not valid JSON: %w", err)
}

func checkShape(v any) error {
	top, err := object("the JSON", v, `{"default": "ours", "workflows": {"ours": {"states": [...]}}}`,
		"it takes", "default", "workflows", "automations", "warnings")
	if err != nil {
		return err
	}
	delete(top, "warnings")
	if err := checkString(top, "default", `"ours"`); err != nil {
		return err
	}
	if w, ok := top["workflows"]; ok {
		workflows, ok := w.(map[string]any)
		if !ok {
			return errors.New(`"workflows" must look like {"ours": {"states": [...]}}`)
		}
		for _, name := range slices.Sorted(maps.Keys(workflows)) {
			if err := workflowShape(workflows[name]); err != nil {
				return fmt.Errorf("workflow %s: %w", Quote(name), err)
			}
		}
	}
	if a, ok := top["automations"]; ok {
		list, ok := a.([]any)
		if !ok {
			return errors.New(`"automations" must be a list, such as [{"name": "ship", "on": {"to": "merged"}, "then": {"to": "released"}}]`)
		}
		for i, a := range list {
			if err := automationShape(a); err != nil {
				m, _ := a.(map[string]any)
				name, _ := m["name"].(string)
				return fmt.Errorf("automation %s: %w", automationLabel(i, name), err)
			}
		}
	}
	return nil
}

func workflowShape(v any) error {
	m, err := object("a workflow", v, `{"states": ["draft", "ready", ...]}`, "it takes", "description", "states", "transitions")
	if err != nil {
		return err
	}
	if err := checkString(m, "description", `"reviewed, then released"`); err != nil {
		return err
	}
	if err := checkStrings(m, "states", `["draft", "ready", "in_progress"]`); err != nil {
		return err
	}
	const edge = `["merged", "released"]`
	t, ok := m["transitions"]
	if !ok {
		return nil
	}
	list, ok := t.([]any)
	if !ok {
		return fmt.Errorf(`"transitions" must be a list of steps, such as [%s]`, edge)
	}
	for i, e := range list {
		if pair, ok := stringList(e); !ok || len(pair) != 2 {
			return fmt.Errorf(`step %d of "transitions" must be a pair of states, such as %s`, i+1, edge)
		}
	}
	return nil
}

func automationShape(v any) error {
	m, err := object("an automation", v, `{"name": "ship", "on": {"to": "merged"}, "then": {"to": "released"}}`,
		"it takes", "name", "on", "when", "prompt", "then")
	if err != nil {
		return err
	}
	if err := checkString(m, "name", `"ship"`); err != nil {
		return err
	}
	if err := checkString(m, "prompt", `"the task needs no release notes"`); err != nil {
		return err
	}
	if v, ok := m["on"]; ok {
		on, err := object(`"on"`, v, `{"to": "merged"}`, "it takes", "to", "from", "actor")
		if err != nil {
			return err
		}
		if err := checkString(on, "to", `"merged"`); err != nil {
			return fmt.Errorf(`in "on", %w`, err)
		}
		if err := checkString(on, "from", `"in_review"`); err != nil {
			return fmt.Errorf(`in "on", %w`, err)
		}
		if err := checkString(on, "actor", `"ada"`); err != nil {
			return fmt.Errorf(`in "on", %w`, err)
		}
	}
	if v, ok := m["when"]; ok {
		when, err := object(`"when"`, v, `{"kind": ["bug"]}`, "it can filter by", "kind", "workflow")
		if err != nil {
			return err
		}
		if err := checkStrings(when, "kind", `["bug"]`); err != nil {
			return fmt.Errorf(`in "when", %w`, err)
		}
		if err := checkStrings(when, "workflow", `["ours"]`); err != nil {
			return fmt.Errorf(`in "when", %w`, err)
		}
	}
	if v, ok := m["then"]; ok {
		then, err := object(`"then"`, v, `{"to": "released"}`, "it takes one of", "to", "choose")
		if err != nil {
			return err
		}
		if err := checkString(then, "to", `"released"`); err != nil {
			return fmt.Errorf(`in "then", %w`, err)
		}
		if err := checkStrings(then, "choose", `["released", "completed"]`); err != nil {
			return fmt.Errorf(`in "then", %w`, err)
		}
	}
	return nil
}

// object reads v as an object whose keys are all in known, and drops the null
// ones: a null value is an absent one.
func object(what string, v any, like, takes string, known ...string) (map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must look like %s", what, like)
	}
	for _, key := range slices.Sorted(maps.Keys(m)) {
		if !slices.Contains(known, key) {
			quoted := make([]string, len(known))
			for i, k := range known {
				quoted[i] = strconv.Quote(k)
			}
			last := len(quoted) - 1
			return nil, fmt.Errorf("%s has no %s; %s %s and %s", what, Quote(key), takes,
				strings.Join(quoted[:last], ", "), quoted[last])
		}
		if m[key] == nil {
			delete(m, key)
		}
	}
	return m, nil
}

func checkString(m map[string]any, key, like string) error {
	if v, ok := m[key]; ok {
		if _, ok := v.(string); !ok {
			return fmt.Errorf("%q must be a string, such as %s", key, like)
		}
	}
	return nil
}

func checkStrings(m map[string]any, key, like string) error {
	if v, ok := m[key]; ok {
		if _, ok := stringList(v); !ok {
			return fmt.Errorf("%q must be a list of strings, such as %s", key, like)
		}
	}
	return nil
}

func stringList(v any) ([]string, bool) {
	list, ok := v.([]any)
	out := make([]string, 0, len(list))
	for _, e := range list {
		s, isString := e.(string)
		ok = ok && isString
		out = append(out, s)
	}
	return out, ok
}

// automationLabel is how an error refers to the automation at index i.
func automationLabel(i int, name string) string {
	if name == "" {
		return strconv.Itoa(i + 1)
	}
	return Quote(name)
}

// maxQuotedRunes is longer than any valid name, so a cut one is always invalid.
const maxQuotedRunes = 60

// Quote quotes what a caller sent for an error text, cut so that the text does
// not repeat a document sent where a name belongs.
func Quote(s string) string {
	if utf8.RuneCountInString(s) > maxQuotedRunes {
		s = string([]rune(s)[:maxQuotedRunes]) + "..."
	}
	return strconv.Quote(s)
}
