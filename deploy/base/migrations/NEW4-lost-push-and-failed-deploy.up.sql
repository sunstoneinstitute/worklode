-- Two things GitHub says once (WL-RULE-112): that a change is on the default
-- branch, and how its deployment went.
BEGIN;

-- Since when a merge into the default branch waits for the push that brings its
-- commit. Null for any other pull request, and once the push came or was taken as
-- lost.
ALTER TABLE github_pull_requests ADD COLUMN push_awaited_since timestamptz;
CREATE INDEX github_pull_requests_push_awaited ON github_pull_requests (push_awaited_since)
    WHERE push_awaited_since IS NOT NULL;

-- How the last deployment of each commit went, whether or not the commit is known
-- to be on the default branch yet. env_deploys says how far an environment has come,
-- and never goes back.
CREATE TABLE github_deploy_results (
    repo        text NOT NULL,
    environment text NOT NULL CONSTRAINT github_deploy_results_environment_check
                CHECK (environment IN ('dev', 'prod')),
    sha         text NOT NULL,
    failed      boolean NOT NULL,
    -- When GitHub says it ended.
    at          timestamptz NOT NULL,
    PRIMARY KEY (repo, environment, sha)
);

COMMIT;
