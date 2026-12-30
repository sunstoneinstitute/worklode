BEGIN;

ALTER TABLE tasks DROP COLUMN deliverables;
ALTER TABLE projects DROP COLUMN default_deliverables;

COMMIT;
