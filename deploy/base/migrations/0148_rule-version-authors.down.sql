BEGIN;

ALTER TABLE rule_versions DROP COLUMN authors;

COMMIT;
