-- The path from an approved idea to a closed project (WL-REQ-1609,
-- WL-REQ-1610, WL-REQ-1602, WL-REQ-124).

-- The project an idea would become, written at Gate 2. round counts passes
-- through Selection; a finding belongs to the round it was recorded in.
ALTER TABLE ideas
    ADD COLUMN proposal jsonb,
    ADD COLUMN round    integer NOT NULL DEFAULT 1;
ALTER TABLE idea_findings
    ADD COLUMN round integer NOT NULL DEFAULT 1;

-- One exact version of a deliverable put up for sign-off. approvals names it
-- as subject_revision 'v<n>'. Rows are never updated.
CREATE TABLE deliverable_versions (
    deliverable_id text NOT NULL REFERENCES deliverables (id) ON UPDATE CASCADE ON DELETE CASCADE,
    n              integer NOT NULL CHECK (n > 0),
    ref            text NOT NULL CHECK (ref <> ''),
    url            text NOT NULL DEFAULT '',
    note           text NOT NULL DEFAULT '',
    created_by     text REFERENCES actors (id) ON DELETE RESTRICT,
    created_at     timestamptz NOT NULL,
    event_id       bigint NOT NULL REFERENCES events (id),
    PRIMARY KEY (deliverable_id, n)
);

-- WL-REQ-1872: a milestone carries its date. NULL on rows older than this.
ALTER TABLE milestones ADD COLUMN due_on date;

-- Closing is the lead's explicit act (WL-REQ-1602).
ALTER TABLE projects
    ADD COLUMN closed_at timestamptz,
    ADD COLUMN closed_by text REFERENCES actors (id) ON DELETE RESTRICT,
    ADD CONSTRAINT projects_closed_together CHECK ((closed_at IS NULL) = (closed_by IS NULL));

-- The dossier revision is the newest fact recorded on an intake task.
CREATE INDEX events_task_idx ON events ((payload ->> 'task'), id) WHERE payload ? 'task';

-- Where a project stands, and the approvals it holds, start from its tasks.
CREATE INDEX tasks_project_idx ON tasks (project_id);

-- The intake list opens on the ideas whose task has not ended.
CREATE INDEX tasks_open_idx ON tasks (id)
    WHERE deleted_at IS NULL
      AND state NOT IN ('merged', 'deployed_dev', 'deployed_prod', 'released', 'abandoned', 'completed');

-- The commit on which changes were last asked for, once a push has moved the
-- open review to a newer one: nobody has answered on that yet (WL-REQ-1607).
ALTER TABLE approvals ADD COLUMN answered_revision text;

-- A sign-off somebody asked for on a pull request without naming a commit was
-- stored at none, so nobody could give it. An open one is about the head
-- commit, in the lane such a sign-off now has beside the pull request's own
-- review (WL-REQ-124).
UPDATE approvals a
   SET subject_revision = pr.head_sha, lane = CASE a.lane WHEN '' THEN 'by-hand' ELSE a.lane END
  FROM github_pull_requests pr
 WHERE a.entity_kind = 'pr' AND a.entity_id = pr.repo || '#' || pr.number
   AND a.review_kind = 'review' AND a.subject_revision = '' AND a.created_by IS NOT NULL
   AND a.state IN ('awaiting', 'changes_requested') AND pr.head_sha <> ''
   AND NOT EXISTS (
       SELECT 1 FROM approvals o
        WHERE o.id <> a.id AND o.entity_kind = 'pr' AND o.entity_id = a.entity_id AND o.review_kind = 'review'
          AND o.lane = CASE a.lane WHEN '' THEN 'by-hand' ELSE a.lane END
          AND o.subject_revision IN ('', pr.head_sha));
