BEGIN;

-- What closes a task (WL-REQ-133): an ordered list of deliverable ids and the
-- reserved words merge and manual. No CHECK: a deliverable id is valid only in
-- its own project, which the store checks.
ALTER TABLE projects ADD COLUMN default_deliverables text[] NOT NULL DEFAULT '{}';

-- NULL inherits the project's default; '{}' declares nothing (WL-REQ-131).
ALTER TABLE tasks ADD COLUMN deliverables text[];

-- The defaults a new project gets (WL-REQ-132), given to the existing ones.
-- Every existing task inherits.
UPDATE projects SET default_deliverables = CASE
    WHEN EXISTS (SELECT 1 FROM project_repos r WHERE r.project_id = projects.id) THEN '{merge}'::text[]
    ELSE '{manual}'::text[]
END;

COMMIT;
