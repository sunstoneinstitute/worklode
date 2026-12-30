BEGIN;

DROP TABLE review_landings;
DROP TABLE review_statuses;
DROP TABLE review_round_heads;

-- A review of a pull request with no task has no subject left, so it goes.
CREATE TEMP TABLE gone_reviews ON COMMIT DROP AS SELECT id FROM reviews WHERE pr_number IS NOT NULL;
DELETE FROM review_messages WHERE thread_id IN (
    SELECT id FROM review_threads WHERE review_id IN (SELECT id FROM gone_reviews));
DELETE FROM review_threads WHERE review_id IN (SELECT id FROM gone_reviews);
DELETE FROM review_rounds WHERE review_id IN (SELECT id FROM gone_reviews);
DELETE FROM review_guides WHERE review_id IN (SELECT id FROM gone_reviews);
DELETE FROM reviews WHERE id IN (SELECT id FROM gone_reviews);

ALTER TABLE review_threads
    DROP CONSTRAINT review_threads_one_subject,
    ADD CONSTRAINT review_threads_one_subject CHECK (num_nonnulls(doc_id, rule_id, task_id) = 1);

ALTER TABLE review_rounds
    DROP COLUMN self_review,
    DROP COLUMN person,
    DROP COLUMN needs_person;

DROP INDEX reviews_open_pr;
ALTER TABLE reviews
    DROP CONSTRAINT reviews_subject_matches,
    DROP CONSTRAINT reviews_one_subject,
    DROP CONSTRAINT reviews_pr_together,
    DROP CONSTRAINT reviews_pr_fkey,
    DROP COLUMN pr_number,
    DROP COLUMN pr_repo,
    ADD CONSTRAINT reviews_one_subject CHECK (num_nonnulls(task_id, doc_id, rule_id) = 1),
    ADD CONSTRAINT reviews_subject_matches CHECK (
        (subject = 'change' AND task_id IS NOT NULL)
        OR (subject = 'doc' AND doc_id IS NOT NULL)
        OR (subject = 'rule' AND rule_id IS NOT NULL));

ALTER TABLE github_merge_groups DROP COLUMN pr_head_sha;
ALTER TABLE github_pull_requests DROP COLUMN draft, DROP COLUMN base_ref;

COMMIT;
