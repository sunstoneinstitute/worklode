-- The commit an open sign-off of a pull request got stays: before, it had none.
ALTER TABLE approvals DROP COLUMN answered_revision;
DROP INDEX tasks_open_idx;
DROP INDEX tasks_project_idx;
DROP INDEX events_task_idx;
ALTER TABLE projects
    DROP CONSTRAINT projects_closed_together,
    DROP COLUMN closed_by,
    DROP COLUMN closed_at;
ALTER TABLE milestones DROP COLUMN due_on;
DROP TABLE deliverable_versions;
ALTER TABLE idea_findings DROP COLUMN round;
ALTER TABLE ideas
    DROP COLUMN round,
    DROP COLUMN proposal;
