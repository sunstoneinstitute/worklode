-- Whether each version of a rule and of a document was accepted (WL-REQ-1909).
-- A document's current version is on docs, its replaced ones in doc_versions.
BEGIN;

ALTER TABLE rule_versions ADD COLUMN accepted         boolean NOT NULL DEFAULT false;
ALTER TABLE docs          ADD COLUMN version_accepted boolean NOT NULL DEFAULT false;
ALTER TABLE doc_versions  ADD COLUMN accepted         boolean NOT NULL DEFAULT false;

-- An edit adds a rule version only when the newest one is accepted, so every
-- version an edit followed was accepted. A normalize version says nothing about
-- the one before it, so a version followed only by those shares the newest
-- version's value: accepted when the rule is, or was when it left the corpus.
-- state_log says so. An old line there is on a document that arranged the rule
-- and names the rule by the ref it had then, so a renamed rule is found through
-- ref_aliases.
WITH left_accepted AS (
    SELECT entity_kind, entity_id,
           regexp_match(change->>'rule', '^([A-Z][A-Z0-9]*)-(?:RULE|REQ)-([0-9]{1,15})$') AS ref
      FROM state_log
     WHERE entity_kind IN ('rule', 'doc') AND change->>'field' = 'rule_status'
       AND change->>'old' = 'accepted' AND change->>'new' IN ('withdrawn', 'superseded')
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
)
UPDATE rule_versions v SET accepted = true
 WHERE EXISTS (SELECT 1 FROM rule_versions n
                WHERE n.rule_id = v.rule_id AND n.version > v.version AND n.change <> 'normalize')
    OR EXISTS (SELECT 1 FROM was_accepted w JOIN rules r ON r.id = w.id
                WHERE w.id = v.rule_id AND r.status <> 'draft');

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

COMMIT;
