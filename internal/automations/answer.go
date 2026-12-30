package automations

import (
	"errors"
	"regexp"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/llm"
)

// AnswerKind is the form of answer an Ask accepts (WL-REQ-1622).
type AnswerKind int

const (
	// AnswerMatch is {"match": true|false}: one target, confirmed or not.
	AnswerMatch AnswerKind = iota
	// AnswerChoice is {"choice": <index>|null}: one of several targets.
	AnswerChoice
)

func answerKind(targets []string) AnswerKind {
	if len(targets) == 1 {
		return AnswerMatch
	}
	return AnswerChoice
}

// ErrUnparseable is any model output outside the answer space. It never quotes
// the output, which can repeat the task body.
var ErrUnparseable = errors.New("the model's answer is not one of the accepted answers")

// maxAnswerBytes is far past any accepted answer, so a huge one is refused
// without being scanned.
const maxAnswerBytes = 4096

// The accepted answers are few enough to match whole. encoding/json would
// also take a repeated key, a key in another case, and 1.0 or 1e0 for some
// number types.
var (
	matchRE  = regexp.MustCompile(`\A[ \t\r\n]*\{[ \t\r\n]*"match"[ \t\r\n]*:[ \t\r\n]*(true|false)[ \t\r\n]*\}[ \t\r\n]*\z`)
	choiceRE = regexp.MustCompile(`\A[ \t\r\n]*\{[ \t\r\n]*"choice"[ \t\r\n]*:[ \t\r\n]*(null|0|[1-9][0-9]{0,3})[ \t\r\n]*\}[ \t\r\n]*\z`)
)

// Answer is a parsed model answer. Fires is false for {"match": false} and
// {"choice": null}. Index is the target it fires, 0 for {"match": true}.
type Answer struct {
	Fires bool
	Index int
}

// ParseAnswer reads the whole of raw as one accepted answer of the given kind
// over n targets, or returns ErrUnparseable (WL-REQ-1622).
func ParseAnswer(kind AnswerKind, n int, raw string) (Answer, error) {
	if len(raw) > maxAnswerBytes {
		return Answer{}, ErrUnparseable
	}
	switch kind {
	case AnswerMatch:
		if m := matchRE.FindStringSubmatch(raw); m != nil {
			return Answer{Fires: m[1] == "true"}, nil
		}
	case AnswerChoice:
		m := choiceRE.FindStringSubmatch(raw)
		if m == nil {
			break
		}
		if m[1] == "null" {
			return Answer{}, nil
		}
		if i, err := strconv.Atoi(m[1]); err == nil && i < n {
			return Answer{Fires: true, Index: i}, nil
		}
	}
	return Answer{}, ErrUnparseable
}

// Resolve reads the model's answer to a. target is the state to move the task
// to, empty when the automation does not match. outcome is the answer's label
// on worklode_automation_llm_calls_total (WL-REQ-159).
func (a Ask) Resolve(raw string) (target, outcome string) {
	ans, err := ParseAnswer(a.Answer, len(a.Targets), raw)
	switch {
	case err != nil || ans.Fires && ans.Index >= len(a.Targets):
		return "", llm.CallUnparseable
	case a.Answer == AnswerMatch && ans.Fires:
		return a.Targets[0], llm.CallMatch
	case a.Answer == AnswerMatch:
		return "", llm.CallNoMatch
	case ans.Fires:
		return a.Targets[ans.Index], llm.CallChoice
	default:
		return "", llm.CallNoChoice
	}
}
