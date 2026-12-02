-- Recreates both tables empty, as 0100_baseline defined them.
CREATE TABLE deployments (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    artifact_id bigint REFERENCES artifacts(id) ON DELETE RESTRICT,
    environment text NOT NULL,
    target_kind text NOT NULL,
    target_name text NOT NULL,
    status text NOT NULL,
    first_seen timestamp with time zone NOT NULL,
    last_update timestamp with time zone NOT NULL,
    CONSTRAINT deployments_status_check CHECK (status = ANY (ARRAY['pending', 'reconciling', 'deployed', 'failed'])),
    CONSTRAINT deployments_target_kind_check CHECK (target_kind = ANY (ARRAY['flux_kustomization', 'pypi', 'manual'])),
    CONSTRAINT deployments_environment_target_kind_target_name_key UNIQUE (environment, target_kind, target_name)
);

CREATE TABLE runtime_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    cluster text NOT NULL,
    kind text NOT NULL,
    workload text,
    image text,
    artifact_id bigint REFERENCES artifacts(id) ON DELETE RESTRICT,
    message text,
    occurred_at timestamp with time zone NOT NULL,
    CONSTRAINT runtime_events_kind_check CHECK (kind = ANY (ARRAY['crashloop', 'oom', 'flux_failure', 'flux_recovery']))
);
