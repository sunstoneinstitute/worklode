BEGIN;

DROP INDEX run_attempts_pull;
ALTER TABLE run_attempts DROP COLUMN needs_person;

COMMIT;
