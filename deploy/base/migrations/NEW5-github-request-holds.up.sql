-- Who asks on GitHub for changes to the pull request of an unattended run holds it at
-- the review gate (WL-REQ-1777). GitHub's review can be dismissed, and only a person
-- who may write to the repository counts.
BEGIN;

-- Whether the reviewer is a person who may write to the repository. Null while nobody
-- has asked GitHub.
ALTER TABLE github_reviews ADD COLUMN writer boolean;
ALTER TABLE github_reviews DROP CONSTRAINT github_reviews_state_check;
ALTER TABLE github_reviews ADD CONSTRAINT github_reviews_state_check
    CHECK (state IN ('approved', 'changes_requested', 'commented', 'dismissed'));

COMMIT;
