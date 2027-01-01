package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// crewHistoryLimit is how many changes a history read returns, newest first.
const crewHistoryLimit = 200

// crewChange is one change-log row about a project's Crew, as the functions
// in participants.go, invitations.go and handoffs.go write it.
type crewChange struct {
	Field       string   `json:"field"` // crew or lead_handoff
	Op          string   `json:"op"`
	Actor       string   `json:"actor"`
	Role        string   `json:"role"`
	Roles       []string `json:"roles"`
	Lead        bool     `json:"lead"`
	Deputy      bool     `json:"deputy"`
	DisplayName string   `json:"display_name"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	Completed   bool     `json:"completed"`
	By          string   `json:"by"`
}

// ListCrewHistory tells every change to a project's Crew in a sentence,
// newest first (WL-REQ-1605): members added and removed, invitations, lead
// handoffs, the close. It reads the project's change log rather than the
// crew.* events, because a promotion adds the first Crew and a close cancels
// a handoff inside events of their own. ErrNotFound if the project does not
// exist.
//
// ponytail: the change log has no index on change->>'field'; add one only
// when a project's log makes this reader measurably slow.
func (s *Store) ListCrewHistory(ctx context.Context, projectID string) ([]model.CrewHistoryEntry, error) {
	if _, err := s.GetProject(ctx, projectID); err != nil {
		return nil, err
	}
	// Linking an invitation writes an add row and an invite_link row in one
	// event; the second one says it all.
	rows, err := s.db.QueryContext(ctx,
		`SELECT sl.event_id, sl.at, sl.change,
		        e.source NOT IN ('cli', 'web') OR COALESCE(a.kind = 'service', false)
		   FROM state_log sl
		   JOIN events e ON e.id = sl.event_id
		   LEFT JOIN actors a ON a.id = sl.change->>'by'
		  WHERE sl.entity_kind = 'project' AND sl.entity_id = $1
		    AND sl.change->>'field' IN ('crew', 'lead_handoff')
		    AND NOT (sl.change->>'op' = 'add' AND EXISTS (
		             SELECT 1 FROM state_log l
		              WHERE l.event_id = sl.event_id AND l.entity_kind = 'project' AND l.entity_id = $1
		                AND l.change->>'op' = 'invite_link'))
		  ORDER BY sl.id DESC LIMIT $2`, projectID, crewHistoryLimit)
	if err != nil {
		return nil, fmt.Errorf("crew history of project %s: %w", projectID, err)
	}
	defer rows.Close()
	type row struct {
		change    crewChange
		automatic bool
	}
	out, read, ids := []model.CrewHistoryEntry{}, []row{}, []string{}
	for rows.Next() {
		var h model.CrewHistoryEntry
		var raw []byte
		var r row
		if err := rows.Scan(&h.Event, &h.At, &raw, &r.automatic); err != nil {
			return nil, fmt.Errorf("crew history of project %s: %w", projectID, err)
		}
		if err := json.Unmarshal(raw, &r.change); err != nil {
			return nil, fmt.Errorf("crew history of project %s, event %d: %w", projectID, h.Event, err)
		}
		h.At, h.By = h.At.UTC(), r.change.By
		out, read = append(out, h), append(read, r)
		ids = append(ids, r.change.Actor, r.change.By, r.change.From, r.change.To)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("crew history of project %s: %w", projectID, err)
	}
	rows.Close()
	names, err := s.ActorDisplayNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	name := func(id string) string {
		if names[id] != "" {
			return names[id]
		}
		return id
	}
	for i, r := range read {
		out[i].Text = crewSentence(r.change, name, r.automatic)
	}
	return out, nil
}

// AutomaticActorLabel names an act Worklode took by itself for a person. The
// spelling is WL-REQ-1605's; every surface uses this one function.
func AutomaticActorLabel(user string) string {
	if user == "" {
		return "Worklode"
	}
	return "Worklode, on behalf of " + user
}

// crewSentence tells one change. name turns an actor id into what people call
// them; automatic marks an act nobody signed in took.
func crewSentence(c crewChange, name func(string) string, automatic bool) string {
	who := name(c.By)
	switch {
	case automatic:
		if who = AutomaticActorLabel(who); c.By != "" {
			who += ","
		}
	case who == "":
		who = "Somebody"
	}
	withRole := func(s, role string) string {
		if role == "" {
			return s
		}
		return s + " (" + role + ")"
	}
	from, to := name(c.From), name(c.To)
	moved := fmt.Sprintf("the lead moved from %s to %s", from, to)
	switch c.Field + " " + c.Op {
	case "crew add":
		s := who + " added " + withRole(name(c.Actor), c.Role)
		switch {
		case c.Lead:
			s += " as the lead"
		case c.Deputy:
			s += " as the deputy"
		}
		return s
	case "crew remove":
		return who + " removed " + withRole(name(c.Actor), strings.Join(c.Roles, ", "))
	case "crew invite":
		return who + " invited " + withRole(c.DisplayName, c.Role)
	case "crew invite_link":
		return who + " added " + withRole(name(c.Actor), c.Role) + ", who had been invited"
	case "crew invite_withdraw":
		return who + " withdrew the invitation of " + withRole(c.DisplayName, c.Role)
	case "crew close":
		return who + " closed the project; its Crew stays on record"
	case "lead_handoff request":
		return fmt.Sprintf("%s asked to hand the lead from %s to %s", who, from, to)
	case "lead_handoff accept":
		if c.Completed {
			return who + " accepted the handoff, and " + moved
		}
		return fmt.Sprintf("%s accepted the handoff of the lead from %s to %s", who, from, to)
	case "lead_handoff authorize":
		if c.Completed {
			return fmt.Sprintf("%s stood in for %s, and %s", who, from, moved)
		}
		return fmt.Sprintf("%s stood in for %s in the handoff of the lead to %s", who, from, to)
	case "lead_handoff cancel":
		return fmt.Sprintf("%s cancelled the handoff of the lead from %s to %s", who, from, to)
	}
	return who + " changed the Crew"
}
