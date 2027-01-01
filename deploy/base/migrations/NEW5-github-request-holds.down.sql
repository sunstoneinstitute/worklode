BEGIN;

UPDATE github_reviews SET state = 'commented' WHERE state = 'dismissed';
ALTER TABLE github_reviews DROP CONSTRAINT github_reviews_state_check;
ALTER TABLE github_reviews ADD CONSTRAINT github_reviews_state_check
    CHECK (state IN ('approved', 'changes_requested', 'commented'));
ALTER TABLE github_reviews DROP COLUMN writer;

COMMIT;
