-- Per-project workflows (WL-REQ-148). NULL in projects.workflows means the
-- built-in default workflow and no automations; NULL in tasks.workflow means
-- the project's default. No backfill: every project starts where it was.
BEGIN;
ALTER TABLE projects ADD COLUMN workflows jsonb;
ALTER TABLE tasks ADD COLUMN workflow text;
COMMIT;
