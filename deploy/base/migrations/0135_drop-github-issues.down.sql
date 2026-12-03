-- Restores the table's shape only; the dropped rows are gone.
CREATE TABLE github_issues (
    repo text NOT NULL,
    number integer NOT NULL,
    title text,
    state text,
    triage_state text DEFAULT 'new'::text NOT NULL,
    task_id text,
    applies_to_versions text,
    url text,
    updated_at timestamp with time zone,
    CONSTRAINT github_issues_pkey PRIMARY KEY (repo, number),
    CONSTRAINT github_issues_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT,
    CONSTRAINT github_issues_triage_state_check CHECK ((triage_state = ANY (ARRAY['new'::text, 'promoted'::text, 'dismissed'::text])))
);
