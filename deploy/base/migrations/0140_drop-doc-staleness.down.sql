-- An event whose key a rule-caused doc.stale has taken since keeps its suffix.
UPDATE events e
   SET external_id = left(e.external_id, -length(':clock'))
 WHERE e.source = 'system' AND e.type = 'doc.stale' AND e.payload->>'cause' = 'clock'
   AND e.external_id LIKE '%:clock'
   AND NOT EXISTS (SELECT 1 FROM events o
                    WHERE o.source = e.source
                      AND o.external_id = left(e.external_id, -length(':clock')));

ALTER TABLE projects
    ADD COLUMN doc_staleness_days integer,
    ADD CONSTRAINT projects_doc_staleness_days_check CHECK (doc_staleness_days > 0);
