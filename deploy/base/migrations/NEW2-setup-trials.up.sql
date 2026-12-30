-- One row per replay of a finished task on one agent setup, scored by the
-- tests that shipped with the original change. The recommended setup per task
-- kind is computed from these rows on read. task_id has no foreign key: a
-- replay may come from another instance, and only equality between rows counts.
BEGIN;

CREATE TABLE setup_trials (
    project_id text NOT NULL REFERENCES projects(id) ON UPDATE CASCADE ON DELETE CASCADE,
    batch text NOT NULL,
    task_id text NOT NULL,
    agent text NOT NULL,
    model text NOT NULL,
    effort text NOT NULL DEFAULT '',
    run integer NOT NULL DEFAULT 1,
    kind text NOT NULL,
    outcome text NOT NULL,
    cost_amount numeric(14,6) NOT NULL,
    cost_currency text NOT NULL DEFAULT 'USD',
    ran_at timestamp with time zone,
    recorded_at timestamp with time zone NOT NULL,
    PRIMARY KEY (project_id, batch, task_id, agent, model, effort, run),
    CONSTRAINT setup_trials_run_positive CHECK (run > 0),
    CONSTRAINT setup_trials_outcome_check CHECK (outcome IN ('pass', 'different', 'wrong', 'capped')),
    CONSTRAINT setup_trials_cost_nonnegative CHECK (cost_amount >= 0),
    CONSTRAINT setup_trials_currency_format CHECK (cost_currency ~ '^[A-Z]{3}$')
);

COMMIT;
