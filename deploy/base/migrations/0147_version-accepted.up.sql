-- Whether each version of a rule and of a document was accepted (WL-REQ-1909).
-- A document's current version is on docs, its replaced ones in doc_versions.
BEGIN;

ALTER TABLE rule_versions ADD COLUMN accepted         boolean NOT NULL DEFAULT false;
ALTER TABLE docs          ADD COLUMN version_accepted boolean NOT NULL DEFAULT false;
ALTER TABLE doc_versions  ADD COLUMN accepted         boolean NOT NULL DEFAULT false;

-- Each of these states is reached only through acceptance. A document could
-- become superseded, a status nothing sets any more, as a draft too, so there
-- the log has to show the accept. Nothing stored says which of a document's
-- replaced versions were accepted, so those stay false.
UPDATE docs SET version_accepted = true
 WHERE status IN ('accepted', 'stale', 'executed', 'withdrawn')
    OR (status = 'superseded'
        AND EXISTS (SELECT 1 FROM state_log l
                     WHERE l.entity_kind = 'doc' AND l.entity_id = docs.id::text
                       AND l.change->>'field' = 'status' AND l.change->>'new' = 'accepted'));

-- An edit adds a rule version only when the newest one is accepted, so every
-- version an edit followed was accepted. A normalize version says nothing about
-- the one before it, so a version followed only by those shares the newest
-- version's value: accepted when the rule is, or was when it left the corpus.
-- Any one of these shows the second:
--  * state_log's line for the withdrawal. An old line there is on a document that
--    arranged the rule and names the rule by the ref it had then, so a renamed
--    rule is found through ref_aliases.
--  * A rule.accepted event since the version was written.
--  * A spec that showed the version once the spec was accepted: accepting a spec
--    accepts the rules it arranges, with no event of their own, and an accepted
--    spec never shows a draft. A replaced spec version keeps in created_at when it
--    was last written, and the accept is such a write, so the versions from the
--    accepted one on are those not older than the accept.
-- Withdrawals were not logged at first, so the last two are all that is left of
-- many. A rule none of them names stays false, which readers show as not recorded.
WITH left_accepted AS (
    SELECT entity_kind, entity_id,
           regexp_match(change->>'rule', '^([A-Z][A-Z0-9]*)-(?:RULE|REQ)-([0-9]{1,15})$') AS ref
      FROM state_log
     WHERE entity_kind IN ('rule', 'doc') AND change->>'field' = 'rule_status'
       AND change->>'old' = 'accepted' AND change->>'new' IN ('withdrawn', 'superseded')
), newest AS (
    -- The version the newest one is, apart from normalizing, and when it was written.
    SELECT DISTINCT ON (rule_id) rule_id, version, created_at
      FROM rule_versions
     ORDER BY rule_id, (change <> 'normalize') DESC,
              CASE WHEN change <> 'normalize' THEN -version ELSE version END
), accept_events AS (
    SELECT regexp_match(payload->>'rule', '^([A-Z][A-Z0-9]*)-(?:RULE|REQ)-([0-9]{1,15})$') AS ref, received_at
      FROM events WHERE type = 'rule.accepted'
), spec_accepts AS (
    SELECT d.id AS doc_id, date_trunc('second', min(e.received_at)) AS at
      FROM docs d
      JOIN state_log l ON l.entity_kind = 'doc' AND l.entity_id = d.id::text
      JOIN events e ON e.id = l.event_id
     WHERE d.kind <> 'plan' AND l.change->>'field' = 'status' AND l.change->>'new' = 'accepted'
     GROUP BY d.id
), shown AS (
    SELECT x.rule_id, x.rule_version
      FROM doc_rules x JOIN docs d ON d.id = x.doc_id
     WHERE d.kind <> 'plan' AND d.version_accepted
    UNION
    SELECT x.rule_id, x.rule_version
      FROM doc_rule_versions x
      JOIN doc_versions v ON v.doc_id = x.doc_id AND v.version = x.version
      JOIN spec_accepts a ON a.doc_id = x.doc_id AND v.created_at >= a.at
), was_accepted AS (
    SELECT id FROM rules WHERE status = 'accepted'
    UNION
    SELECT entity_id::bigint FROM left_accepted WHERE entity_kind = 'rule'
    UNION
    SELECT coalesce(a.to_id::bigint, r.id)
      FROM left_accepted l
      LEFT JOIN ref_aliases a ON a.to_kind = 'rule' AND a.old_ref = l.ref[1] || '-RULE-' || l.ref[2]
      LEFT JOIN projects p ON p.key = l.ref[1]
      LEFT JOIN rules r ON r.project_id = p.id AND r.number = l.ref[2]::bigint
     WHERE l.entity_kind = 'doc'
    UNION
    SELECT n.rule_id
      FROM accept_events e
      LEFT JOIN ref_aliases a ON a.to_kind = 'rule' AND a.old_ref = e.ref[1] || '-RULE-' || e.ref[2]
      LEFT JOIN projects p ON p.key = e.ref[1]
      LEFT JOIN rules r ON r.project_id = p.id AND r.number = e.ref[2]::bigint
      JOIN newest n ON n.rule_id = coalesce(a.to_id::bigint, r.id) AND e.received_at >= n.created_at
    UNION
    SELECT n.rule_id FROM shown s JOIN newest n ON n.rule_id = s.rule_id AND s.rule_version >= n.version
)
UPDATE rule_versions v SET accepted = true
 WHERE EXISTS (SELECT 1 FROM rule_versions n
                WHERE n.rule_id = v.rule_id AND n.version > v.version AND n.change <> 'normalize')
    OR EXISTS (SELECT 1 FROM was_accepted w JOIN rules r ON r.id = w.id
                WHERE w.id = v.rule_id AND r.status <> 'draft');

COMMIT;
