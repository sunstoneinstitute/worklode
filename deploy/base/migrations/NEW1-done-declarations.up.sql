-- What closes a task (WL-REQ-133): an ordered list of deliverable ids and the
-- reserved words merge and manual. No CHECK: a deliverable id is valid only in
-- its own project, which the store checks.
--
-- One transaction per table: waiting for the lock on tasks must not hold up
-- everything that reads projects. IF NOT EXISTS lets a run that stopped between
-- them be repeated.
BEGIN;
ALTER TABLE projects ADD COLUMN IF NOT EXISTS default_deliverables text[] NOT NULL DEFAULT '{}';
COMMIT;

-- NULL inherits the project's default; '{}' declares nothing (WL-REQ-131).
BEGIN;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS deliverables text[];
COMMIT;

-- Existing projects declare nothing until somebody sets a default: WL-REQ-132
-- gives one at project creation only, so nothing changes for them.
