-- The accepted flags the up migration set stay. Each is proven, and nothing
-- stored tells them from the ones 0147 or an accept set.
BEGIN;

ALTER TABLE rule_versions DROP COLUMN accepted_unrecorded;

COMMIT;
