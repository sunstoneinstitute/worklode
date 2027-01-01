-- Rule kind capability becomes userstory (WL-REQ-1642). A rule keeps its
-- number, text, status, edges and versions; its ref prints as <KEY>-US-<n>.
BEGIN;

ALTER TABLE rules DROP CONSTRAINT rules_kind_check;
UPDATE rules SET kind = 'userstory' WHERE kind = 'capability';
ALTER TABLE rules ADD CONSTRAINT rules_kind_check
    CHECK (kind IN ('requirement', 'catalogue', 'invariant', 'definition', 'principle', 'userstory', 'informative'));

COMMIT;
