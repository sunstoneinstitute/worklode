BEGIN;

-- What closes a task (WL-REQ-133): an ordered list of deliverable ids and the
-- reserved words merge and manual. No CHECK: a deliverable id is valid only in
-- its own project, which the store checks.
ALTER TABLE projects ADD COLUMN default_deliverables text[] NOT NULL DEFAULT '{}';

-- NULL inherits the project's default; '{}' declares nothing (WL-REQ-131).
ALTER TABLE tasks ADD COLUMN deliverables text[];

-- Existing projects declare nothing until somebody sets a default: WL-REQ-132
-- gives one at project creation only, so nothing changes for them.

COMMIT;
