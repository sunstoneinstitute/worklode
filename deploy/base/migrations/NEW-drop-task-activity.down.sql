-- Recreates the table empty; the dropped rows are not restored.
CREATE TABLE task_activity (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    task_id text NOT NULL,
    actor_id text NOT NULL,
    agent text NOT NULL,
    session_id text NOT NULL,
    at timestamp with time zone NOT NULL,
    event text NOT NULL,
    attrs jsonb DEFAULT '{}'::jsonb NOT NULL,
    recorded_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT task_activity_task_id_fkey FOREIGN KEY (task_id)
        REFERENCES tasks(id) ON DELETE CASCADE ON UPDATE CASCADE
);
CREATE INDEX task_activity_at_idx ON task_activity (at);
CREATE INDEX task_activity_task_id_idx ON task_activity (task_id, id);
