BEGIN;

DROP TABLE github_deploy_results;
ALTER TABLE github_pull_requests DROP COLUMN push_awaited_since;

COMMIT;
