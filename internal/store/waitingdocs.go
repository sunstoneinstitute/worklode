package store

import (
	"context"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// DocSubmission is who submitted one version of a document, and when.
type DocSubmission struct {
	approval int64
	By       model.ActorSummary
	At       time.Time
}

// DocSubmissions reads, for each approval of a document in ids, the submission
// of the version the approval is about. An approval whose version was never
// submitted has no entry. The external id is the one
// eventbus.DocumentSubmitted gives, recorded from source.
func (s *Store) DocSubmissions(ctx context.Context, source string, ids []int64) (map[int64]DocSubmission, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.id, e.agent, coalesce(act.display_name, ''), e.received_at
		   FROM approvals a
		   JOIN (SELECT 'doc:' || id AS entity_id, `+docIRIExpr+` AS iri FROM docs) d
		     ON a.entity_kind = 'doc' AND d.entity_id = a.entity_id
		   CROSS JOIN LATERAL (
		        SELECT substr(ev.payload->>'prov:wasAssociatedWith', length($3) + 1) AS agent, ev.received_at
		          FROM events ev
		         WHERE ev.source = $2
		           AND ev.external_id = '`+typeDocumentSubmitted+`:' || d.iri || ':' || a.subject_revision) e
		   LEFT JOIN actors act ON act.id = e.agent
		  WHERE a.id = ANY($1)`,
		ids, source, iri.CURIE(iri.Agent("")))
	if err != nil {
		return nil, fmt.Errorf("submissions of approvals %v: %w", ids, err)
	}
	found, err := collectRows(rows, "submissions", func(r rowScanner) (DocSubmission, error) {
		var d DocSubmission
		return d, r.Scan(&d.approval, &d.By.ID, &d.By.Name, &d.At)
	})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]DocSubmission, len(found))
	for _, d := range found {
		out[d.approval] = d
	}
	return out, nil
}
