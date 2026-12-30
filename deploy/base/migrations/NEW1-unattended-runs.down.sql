BEGIN;

DROP TABLE run_agents;
DROP TABLE run_attempts;
DROP TABLE run_tasks;
DROP TABLE run_projects;
DROP TABLE runs;
ALTER TABLE leases DROP COLUMN released_by_holder;

COMMIT;
