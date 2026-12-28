-- Refuses while a row of a new kind exists, so a rollback never drops one.
BEGIN;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM task_edges WHERE type IN ('specDependsOn','buildDependsOn'))
       OR EXISTS (SELECT 1 FROM rule_edges WHERE type = 'buildDependsOn') THEN
        RAISE EXCEPTION 'specDependsOn or buildDependsOn edges exist; move or delete them before rolling back';
    END IF;
END $$;

ALTER TABLE task_edges DROP COLUMN source;

ALTER TABLE task_edges DROP CONSTRAINT task_edges_type_check;
ALTER TABLE task_edges ADD CONSTRAINT task_edges_type_check
    CHECK (type IN ('childOf','dependsOn','followUpTo','duplicateOf'));

ALTER TABLE rule_edges DROP CONSTRAINT rule_edges_type_check;
ALTER TABLE rule_edges ADD CONSTRAINT rule_edges_type_check
    CHECK (type IN ('refines', 'needs', 'constrains', 'conflictsWith', 'amends', 'supersedes', 'wasDerivedFrom'));

COMMIT;
