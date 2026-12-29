ALTER TABLE projects
    DROP CONSTRAINT projects_key_format,
    ADD CONSTRAINT projects_key_format CHECK (
        key ~ '^[A-Z][A-Z0-9]{1,9}$'
        AND key <> ALL (ARRAY['SPEC', 'ADR'])
    );
