-- The agent, model and effort a claim was meant to use: the one recommended
-- at that moment, or the one the claimer stated (setup_chosen). NULL when
-- there was neither, and on every lease from before this migration.
BEGIN;

ALTER TABLE leases
    ADD COLUMN setup_agent text,
    ADD COLUMN setup_model text,
    ADD COLUMN setup_effort text,
    ADD COLUMN setup_chosen boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT leases_setup_whole CHECK (
        (setup_agent IS NULL) = (setup_model IS NULL)
        AND (setup_agent IS NULL) = (setup_effort IS NULL)
        AND (setup_agent IS NOT NULL OR NOT setup_chosen));

COMMIT;
