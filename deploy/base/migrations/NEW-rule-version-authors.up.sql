-- Who wrote each rule version (WL-REQ-1924): the actor who created it and
-- everyone who rewrote it while it was a draft, in the order they first did.
BEGIN;

ALTER TABLE rule_versions ADD COLUMN authors text[] NOT NULL DEFAULT '{}';

-- Drafts written before the column get theirs from their add and edit events
-- since the rule was last accepted. An event names the rule by the ref it had
-- then, so a renamed rule is found through ref_aliases. Accepting a document
-- accepts its rules with no event of their own, only a line in state_log.
WITH written AS (
    SELECT e.id, e.type, e.payload->>'actor' AS actor, ref.parts[1] AS key, ref.parts[2]::bigint AS number
      FROM events e
     CROSS JOIN LATERAL (SELECT regexp_match(e.payload->>'rule', '^([A-Z][A-Z0-9]*)-(?:RULE|REQ)-([0-9]{1,15})$') AS parts) ref
     WHERE e.type IN ('rule.added', 'rule.edited', 'rule.accepted') AND ref.parts IS NOT NULL
), named AS (
    SELECT coalesce(a.to_id::bigint, r.id) AS rule_id, w.id, w.type, w.actor
      FROM written w
      LEFT JOIN ref_aliases a ON a.to_kind = 'rule' AND a.old_ref = w.key || '-RULE-' || w.number
      LEFT JOIN projects p ON p.key = w.key
      LEFT JOIN rules r ON r.project_id = p.id AND r.number = w.number
), accepted AS (
    SELECT rule_id, max(id) AS id
      FROM (SELECT rule_id, id FROM named WHERE type = 'rule.accepted'
            UNION ALL
            SELECT entity_id::bigint, event_id FROM state_log
             WHERE entity_kind = 'rule' AND change->>'field' = 'rule_status' AND change->>'new' = 'accepted') a
     GROUP BY rule_id
), wrote AS (
    SELECT n.rule_id, n.actor, min(n.id) AS first
      FROM named n
      LEFT JOIN accepted a ON a.rule_id = n.rule_id
     WHERE n.type <> 'rule.accepted' AND n.actor <> '' AND n.id > coalesce(a.id, 0)
     GROUP BY n.rule_id, n.actor
)
UPDATE rule_versions v SET authors = w.authors
  FROM rules r
  JOIN (SELECT rule_id, array_agg(actor ORDER BY first) AS authors FROM wrote GROUP BY rule_id) w ON w.rule_id = r.id
 WHERE r.status = 'draft' AND v.rule_id = r.id AND v.version = r.version;

COMMIT;
