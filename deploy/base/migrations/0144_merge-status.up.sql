-- The merge status of WL-REQ-1901, Deploy order.
BEGIN;

-- One row per merge queue entry. head_sha contains base_sha, which is the
-- head_sha of the entry ahead or a commit of the target branch. The row
-- outlives the entry (ended_at), so an entry behind it still finds it.
CREATE TABLE github_merge_groups (
    repo text NOT NULL,
    head_sha text NOT NULL,
    base_sha text NOT NULL,
    pr_number integer NOT NULL,
    created_at timestamp with time zone NOT NULL,
    ended_at timestamp with time zone,
    PRIMARY KEY (repo, head_sha)
);

-- The status last posted on each commit that needs one. waits_for lists the
-- tasks a pending status names, and is empty for success. A commit has no row
-- while what GitHub shows is unknown.
CREATE TABLE merge_statuses (
    repo text NOT NULL,
    sha text NOT NULL,
    waits_for text NOT NULL,
    posted_at timestamp with time zone NOT NULL,
    PRIMARY KEY (repo, sha)
);

-- deploySatisfied looks up a task's pull requests.
CREATE INDEX github_pull_requests_task_id ON github_pull_requests (task_id);

COMMIT;
