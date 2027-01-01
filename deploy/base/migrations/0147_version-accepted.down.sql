BEGIN;

ALTER TABLE doc_versions  DROP COLUMN accepted;
ALTER TABLE docs          DROP COLUMN version_accepted;
ALTER TABLE rule_versions DROP COLUMN accepted;

COMMIT;
