DROP INDEX events_task_idx;
ALTER TABLE projects
    DROP CONSTRAINT projects_closed_together,
    DROP COLUMN closed_by,
    DROP COLUMN closed_at;
ALTER TABLE milestones DROP COLUMN due_on;
ALTER TABLE approvals DROP COLUMN decision_note;
DROP TABLE deliverable_versions;
ALTER TABLE idea_findings DROP COLUMN round;
ALTER TABLE ideas
    DROP COLUMN round,
    DROP COLUMN proposal;
