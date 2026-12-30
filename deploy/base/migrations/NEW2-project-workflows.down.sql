-- One transaction per table, as in the up migration.
BEGIN;
ALTER TABLE tasks DROP COLUMN IF EXISTS workflow;
COMMIT;

BEGIN;
ALTER TABLE projects DROP COLUMN IF EXISTS workflows;
COMMIT;

-- The server registers this subscriber when it starts. An older one does not
-- run it, and event retention keeps every event a subscriber has not handled,
-- so a row left behind would stop retention for good.
BEGIN;
DELETE FROM event_subscribers WHERE name = 'workflow-automations';
COMMIT;
