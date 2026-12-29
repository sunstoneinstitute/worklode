-- Every ref type is a reserved project key (WL-REQ-1654). Fails if a project
-- already uses one.
ALTER TABLE projects
    DROP CONSTRAINT projects_key_format,
    ADD CONSTRAINT projects_key_format CHECK (
        key ~ '^[A-Z][A-Z0-9]{1,9}$'
        AND key <> ALL (ARRAY['SPEC', 'ADR', 'PLAN', 'REQ', 'RULE', 'US', 'MILE', 'DEL'])
    );
