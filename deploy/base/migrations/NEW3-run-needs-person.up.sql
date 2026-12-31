-- What an unattended run's rules leave to a person has to need one at the review
-- gate as well (WL-REQ-1325, WL-REQ-1777). needs_person is why, for the commit in
-- head_sha: null while the runner has not said, and empty when its rules let the
-- commit merge.
BEGIN;

ALTER TABLE run_attempts ADD COLUMN needs_person text[];
-- What the runs said of a pull request.
CREATE INDEX run_attempts_pull ON run_attempts (repo, pr_number);

COMMIT;
