BEGIN;

ALTER TABLE rules DROP CONSTRAINT rules_kind_check;
UPDATE rules SET kind = 'capability' WHERE kind = 'userstory';
ALTER TABLE rules ADD CONSTRAINT rules_kind_check
    CHECK (kind IN ('requirement', 'catalogue', 'invariant', 'definition', 'principle', 'capability', 'informative'));

COMMIT;
