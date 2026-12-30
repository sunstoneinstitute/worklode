-- Per-project workflows (WL-REQ-148). NULL in projects.workflows means the
-- built-in default workflow and no automations; NULL in tasks.workflow means
-- the project's default. No backfill: every project starts where it was.
--
-- One transaction per table: waiting for the lock on tasks must not hold up
-- everything that reads projects. IF NOT EXISTS lets a run that stopped between
-- them be repeated.
BEGIN;
ALTER TABLE projects ADD COLUMN IF NOT EXISTS workflows jsonb;
COMMIT;

BEGIN;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS workflow text;
COMMIT;
