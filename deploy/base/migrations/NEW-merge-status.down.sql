BEGIN;
DROP INDEX github_pull_requests_task_id;
DROP TABLE merge_statuses;
DROP TABLE github_merge_groups;
COMMIT;
