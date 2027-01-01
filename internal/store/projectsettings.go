package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/review"
)

// allowedProjectSettings is the server-side allowlist of projects.settings
// keys (increment 3 R9). A key not listed is refused, so a typo cannot land.
// Sibling increments add their keys here; the value validator says what shape
// the key takes.
var allowedProjectSettings = map[string]func(json.RawMessage) error{
	"plan_tokens_soft": positiveInt,
	"plan_tokens_hard": positiveInt,
	"review_gate":      gateMode,
	"review_agent":     actorID,
}

// positiveInt validates a projects.settings value that must be a positive
// integer (plan_tokens_soft, plan_tokens_hard).
func positiveInt(v json.RawMessage) error {
	var n int
	if err := json.Unmarshal(v, &n); err != nil || n <= 0 {
		return fmt.Errorf("want a positive integer, got %s", string(v))
	}
	return nil
}

// gateMode validates review_gate: whether the project's changes need a verdict
// before they merge (WL-REQ-1777). A project without the key has it off.
func gateMode(v json.RawMessage) error {
	var mode string
	if err := json.Unmarshal(v, &mode); err != nil || !slices.Contains(review.GateModes, mode) {
		return fmt.Errorf("want one of %s, got %s", strings.Join(review.GateModes, ", "), string(v))
	}
	return nil
}

// actorID validates the shape of an actor id. SetProjectSettings checks that
// the actor exists.
func actorID(v json.RawMessage) error {
	var id string
	if err := json.Unmarshal(v, &id); err != nil || id == "" {
		return fmt.Errorf("want an actor id, got %s", string(v))
	}
	return nil
}

// SetProjectSettings merges patch into projects.settings. A null value
// removes the key. Unknown keys and values of the wrong shape are refused
// with ErrInvalidInput naming the key, before anything is written. review_agent,
// the actor whose verdict decides the review gate, must be an existing agent.
func (s *Store) SetProjectSettings(ctx context.Context, projectID string, patch map[string]json.RawMessage) error {
	for k, v := range patch {
		check, ok := allowedProjectSettings[k]
		if !ok {
			return fmt.Errorf("unknown project setting %q: %w", k, ErrInvalidInput)
		}
		if string(v) == "null" {
			continue
		}
		if err := check(v); err != nil {
			return fmt.Errorf("project setting %q: %v: %w", k, err, ErrInvalidInput)
		}
	}
	if v, ok := patch["review_agent"]; ok && string(v) != "null" {
		var id string
		if err := json.Unmarshal(v, &id); err != nil {
			return fmt.Errorf("project setting review_agent: %v: %w", err, ErrInvalidInput)
		}
		a, err := s.GetActor(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("project setting \"review_agent\": there is no actor %q: %w", id, ErrInvalidInput)
		}
		if err != nil {
			return err
		}
		if a.Kind != "agent" {
			return fmt.Errorf("project setting \"review_agent\": %s is a %s, not an agent: %w", id, a.Kind, ErrInvalidInput)
		}
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("marshal settings patch: %w", err)
	}
	res, err := s.changeOpenRow(ctx, eventSubject{"project", projectID},
		`UPDATE projects SET settings = jsonb_strip_nulls(settings || $2::jsonb) WHERE id = $1`,
		projectID, raw)
	if err != nil {
		return fmt.Errorf("set settings of project %s: %w", projectID, err)
	}
	return requireOneAffected(res, "set project settings",
		fmt.Errorf("project %s: %w", projectID, ErrNotFound))
}
