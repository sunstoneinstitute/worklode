-- WL-REQ-279: usage is read from ClickHouse, and each row says at which
-- reasoning effort its tokens were spent. '' means the agent reported none.
BEGIN;

ALTER TABLE agent_session_usage ADD COLUMN effort text NOT NULL DEFAULT '';
ALTER TABLE agent_session_usage DROP CONSTRAINT agent_session_usage_pkey;
ALTER TABLE agent_session_usage ADD CONSTRAINT agent_session_usage_pkey
    PRIMARY KEY (agent_session_id, usage_day, model, speed, effort);

ALTER TABLE project_overhead_usage ADD COLUMN effort text NOT NULL DEFAULT '';
ALTER TABLE project_overhead_usage DROP CONSTRAINT project_overhead_usage_pkey;
ALTER TABLE project_overhead_usage ADD CONSTRAINT project_overhead_usage_pkey
    PRIMARY KEY (project_id, agent, external_session_id, usage_day, model, speed, effort);

-- Telemetry names a session by its own id. Every read of activity or usage
-- starts from there, and the unique key leads with the lease.
CREATE INDEX agent_sessions_external_session_id_idx ON agent_sessions (external_session_id);

-- One row: when the last completed read started. The next read starts from
-- that day, so an outage leaves no gap.
CREATE TABLE usage_sync (
    only_row boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    last_success_at timestamp with time zone NOT NULL
);

COMMIT;
