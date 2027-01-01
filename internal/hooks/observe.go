package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// Observe applies something read from GitHub as the delivery that should have
// brought it: event and action name that delivery, object is what it is about
// (its pull_request or merge_group, or the review and pull_request of a
// pull_request_review), and id is the unique id of this reading. The event is
// recorded as Worklode's own, since GitHub sent none (WL-REQ-1777).
func Observe(ctx context.Context, st *store.Store, log *slog.Logger, m *Metrics, id, repo, event, action string, object any) error {
	payload, ok := object.(map[string]any)
	if event != "pull_request_review" || !ok {
		payload = map[string]any{event: object}
	}
	payload["action"], payload["repository"] = action, map[string]any{"full_name": repo}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode observed %s: %w", event, err)
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("decode observed %s: %w", event, err)
	}
	a := &applier{st: st, log: log, metrics: m}
	_, _, err = st.RecordEvent(ctx, "system", id, event+"."+action, body, markApplied(st, a.applyFunc(event, env, body, "")))
	return err
}
