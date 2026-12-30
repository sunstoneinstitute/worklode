-- One transaction per table, as in the up migration.
BEGIN;
ALTER TABLE tasks DROP COLUMN IF EXISTS deliverables;
COMMIT;

BEGIN;
ALTER TABLE projects DROP COLUMN IF EXISTS default_deliverables;
COMMIT;
