-- Whether each version of a rule and of a document was accepted (WL-REQ-1909).
-- A document's current version is on docs, its replaced ones in doc_versions.
BEGIN;

ALTER TABLE rule_versions ADD COLUMN accepted         boolean NOT NULL DEFAULT false;
ALTER TABLE docs          ADD COLUMN version_accepted boolean NOT NULL DEFAULT false;
ALTER TABLE doc_versions  ADD COLUMN accepted         boolean NOT NULL DEFAULT false;

-- An edit adds a rule version only when the newest one is accepted, so every
-- version an edit followed was accepted. A normalize version says nothing about
-- the one before it, so a version followed only by those shares the newest
-- version's value: accepted when the rule is.
UPDATE rule_versions v SET accepted = true
  FROM rules r
 WHERE r.id = v.rule_id
   AND (r.status = 'accepted'
        OR EXISTS (SELECT 1 FROM rule_versions n
                    WHERE n.rule_id = v.rule_id AND n.version > v.version AND n.change <> 'normalize'));

-- Each of these states is reached only through acceptance. Nothing stored says
-- which of a document's replaced versions were accepted, so those stay false.
UPDATE docs SET version_accepted = true
 WHERE status IN ('accepted', 'stale', 'executed', 'withdrawn');

COMMIT;
