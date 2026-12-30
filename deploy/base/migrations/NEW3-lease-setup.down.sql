ALTER TABLE leases
    DROP CONSTRAINT leases_setup_whole,
    DROP COLUMN setup_chosen,
    DROP COLUMN setup_effort,
    DROP COLUMN setup_model,
    DROP COLUMN setup_agent;
