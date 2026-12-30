package store

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
)

// typeTaskTransitioned is eventbus.TypeTaskTransitioned, which store cannot
// import (eventbus imports store).
const typeTaskTransitioned = "wl:TaskTransitioned"

// recordTaskTransitioned records the wl:TaskTransitioned event of one state
// change (WL-REQ-154), in the change's own transaction. Call it straight after
// the LogChange that wrote the change's state_log row, which it names by
// currval: that row's id makes the external id unique, since one causing event
// can move many tasks, or one task to the same state twice. A retried cause
// needs no dedup here, as RecordEvent skips its apply.
func recordTaskTransitioned(tx *sql.Tx, now time.Time, taskID, from, to string, eventID int64) error {
	var id, logID int64
	var c transitionCause
	err := tx.QueryRow(
		`SELECT nextval(pg_get_serial_sequence('events', 'id')),
		        currval(pg_get_serial_sequence('state_log', 'id')),
		        `+txActor+`, e.source,
		        coalesce(e.payload->>'actor', ''),
		        coalesce(e.payload->>'prov:wasAssociatedWith', ''),
		        coalesce((SELECT a.id FROM actors a
		                   WHERE e.source = 'github'
		                     AND lower(a.github_username) = lower(e.payload->'sender'->>'login')), '')
		   FROM events e WHERE e.id = $1`, eventID,
	).Scan(&id, &logID, &c.txActor, &c.source, &c.payloadActor, &c.payloadAgent, &c.githubSender)
	if err != nil {
		return fmt.Errorf("read cause %d of task %s transition: %w", eventID, taskID, err)
	}

	payload := map[string]any{
		"@context":           "https://worklode.io/ns/ontology#",
		"@type":              typeTaskTransitioned,
		"@id":                iri.CURIE(iri.Event(id)),
		"prov:atTime":        now.UTC().Format(time.RFC3339),
		"prov:wasInformedBy": iri.CURIE(iri.Event(eventID)),
		"wl:subject":         iri.CURIE(iri.Task(taskID)),
		"wl:fromState":       from,
		"wl:toState":         to,
		"task":               taskID,
	}
	if actor := c.actor(); actor != "" {
		payload["prov:wasAssociatedWith"] = iri.CURIE(iri.Agent(actor))
	}
	b, err := EventPayload(payload)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT INTO events (id, source, external_id, type, payload, received_at)
		 OVERRIDING SYSTEM VALUE
		 VALUES ($1, 'system', $2, $3, $4, $5)`,
		id, typeTaskTransitioned+":"+taskID+":"+strconv.FormatInt(logID, 10),
		typeTaskTransitioned, b, now.UTC(),
	); err != nil {
		return fmt.Errorf("record transition of task %s: %w", taskID, err)
	}
	return nil
}

// transitionCause is what the event that caused a transition says about who
// did it.
type transitionCause struct {
	txActor      string // WithActor's, "" when the caller named nobody
	source       string // events.source
	payloadActor string // the payload's "actor"
	payloadAgent string // the payload's prov:wasAssociatedWith
	githubSender string // the actor a GitHub delivery's sender maps to
}

// actor is the actor a transition is attributed to. The authenticated actor of
// the writing transaction comes first. Only Worklode's own producers are
// believed about a payload's actor; a webhook body names a GitHub sender or
// nobody. A move no person made is attributed to the mechanism that made it,
// so the event always says who: "github", "flux", "system" for the lease
// sweeper. "cli" and "web" name a surface and not an agent, so an anonymous
// write on an open instance stays unattributed.
func (c transitionCause) actor() string {
	if c.txActor != "" {
		return c.txActor
	}
	switch c.source {
	case "cli", "web", "watcher", "system":
		if c.payloadActor != "" {
			return c.payloadActor
		}
		if a := strings.TrimPrefix(c.payloadAgent, iri.CURIE(iri.Agent(""))); a != "" {
			return a
		}
		if c.source == "cli" || c.source == "web" {
			return ""
		}
	case "github":
		if c.githubSender != "" {
			return c.githubSender
		}
	}
	return c.source
}
