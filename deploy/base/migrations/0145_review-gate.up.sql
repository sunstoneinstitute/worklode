-- The change review gate of WL-REQ-1777: verdicts bound to pull request heads,
-- a review of a pull request that belongs to no task, the review status last
-- posted on each commit, and what Worklode asked GitHub to land.
BEGIN;

-- base_ref is null until a delivery or a poll brings it. A verdict covers a head
-- and a base branch, so an unknown base branch matches no verdict.
ALTER TABLE github_pull_requests
    ADD COLUMN base_ref text,
    ADD COLUMN draft boolean NOT NULL DEFAULT false;

-- The head the entry's pull request had when the entry was recorded. Null when
-- the pull request was not stored then.
ALTER TABLE github_merge_groups ADD COLUMN pr_head_sha text;

-- A change with no task is one pull request.
ALTER TABLE reviews
    ADD COLUMN pr_repo text,
    ADD COLUMN pr_number integer,
    DROP CONSTRAINT reviews_one_subject,
    DROP CONSTRAINT reviews_subject_matches,
    ADD CONSTRAINT reviews_pr_fkey FOREIGN KEY (pr_repo, pr_number)
        REFERENCES github_pull_requests (repo, number),
    ADD CONSTRAINT reviews_pr_together CHECK ((pr_repo IS NULL) = (pr_number IS NULL)),
    ADD CONSTRAINT reviews_one_subject CHECK (num_nonnulls(task_id, doc_id, rule_id, pr_number) = 1),
    ADD CONSTRAINT reviews_subject_matches CHECK (
        (subject = 'change' AND (task_id IS NOT NULL OR pr_number IS NOT NULL))
        OR (subject = 'doc' AND doc_id IS NOT NULL)
        OR (subject = 'rule' AND rule_id IS NOT NULL));
CREATE UNIQUE INDEX reviews_open_pr ON reviews (pr_repo, pr_number)
    WHERE pr_number IS NOT NULL AND state <> 'closed';

-- needs_person is null when nobody judged the changed files, which is how a
-- round from before this migration, or one from an agent that is not the
-- configured reviewer, stays. person marks a verdict a human cast in their own
-- session, the only kind that counts as a person's. self_review marks one on a
-- change that person's own agent wrote (WL-RULE-1321).
ALTER TABLE review_rounds
    ADD COLUMN needs_person text[],
    ADD COLUMN person boolean NOT NULL DEFAULT false,
    ADD COLUMN self_review boolean NOT NULL DEFAULT false;

-- The pull request heads a verdict covers.
CREATE TABLE review_round_heads (
    review_id bigint NOT NULL,
    round integer NOT NULL,
    repo text NOT NULL,
    pr_number integer NOT NULL,
    head_sha text NOT NULL,
    base_ref text NOT NULL,
    PRIMARY KEY (review_id, round, repo, pr_number),
    FOREIGN KEY (review_id, round) REFERENCES review_rounds (review_id, round)
);

-- A thread on a pull request with no task names no task: its review does.
ALTER TABLE review_threads
    DROP CONSTRAINT review_threads_one_subject,
    ADD CONSTRAINT review_threads_one_subject CHECK (
        num_nonnulls(doc_id, rule_id, task_id) = 1
        OR (num_nonnulls(doc_id, rule_id, task_id) = 0 AND review_id IS NOT NULL AND repo IS NOT NULL));

-- The worklode/review status last posted on each commit. state is empty while
-- what GitHub shows is unknown.
CREATE TABLE review_statuses (
    repo text NOT NULL,
    sha text NOT NULL,
    state text NOT NULL,
    description text NOT NULL,
    posted_at timestamp with time zone NOT NULL,
    PRIMARY KEY (repo, sha),
    CONSTRAINT review_statuses_state_known CHECK (state IN ('', 'success', 'pending', 'failure'))
);

-- What Worklode asked GitHub to land, one row per approved head. op is how:
-- merged now, put in the merge queue, or left for GitHub to merge when its
-- checks pass (auto_merge). outcome is requested while the answer is unknown.
-- dropped is why GitHub stopped on the way, '' while it has not.
CREATE TABLE review_landings (
    repo text NOT NULL,
    pr_number integer NOT NULL,
    head_sha text NOT NULL,
    base_ref text NOT NULL,
    op text NOT NULL,
    outcome text NOT NULL,
    message text NOT NULL DEFAULT '',
    dropped text NOT NULL DEFAULT '',
    attempts integer NOT NULL DEFAULT 1,
    requested_at timestamp with time zone NOT NULL,
    next_try_at timestamp with time zone,
    PRIMARY KEY (repo, pr_number, head_sha),
    CONSTRAINT review_landings_op_known CHECK (op IN ('merge', 'enqueue', 'auto_merge')),
    CONSTRAINT review_landings_outcome_known CHECK (
        outcome IN ('requested', 'ok', 'refused', 'error', 'cancelled'))
);

COMMIT;
