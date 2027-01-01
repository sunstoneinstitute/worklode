BEGIN;

DROP INDEX events_subjects_idx;
DROP FUNCTION event_subjects(jsonb);

COMMIT;
