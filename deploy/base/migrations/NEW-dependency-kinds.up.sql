-- The two dependency kinds of WL-REQ-1901, beside dependsOn until a later
-- migration drops it, and the source of each task edge (WL-REQ-1907). Schema
-- only: the rows move by scripts/migrate-dependency-kinds.py.
BEGIN;

ALTER TABLE task_edges DROP CONSTRAINT task_edges_type_check;
ALTER TABLE task_edges ADD CONSTRAINT task_edges_type_check
    CHECK (type IN ('childOf','dependsOn','specDependsOn','buildDependsOn','followUpTo','duplicateOf'));

ALTER TABLE task_edges
    ADD COLUMN source text NOT NULL DEFAULT 'manual'
        CONSTRAINT task_edges_source_check CHECK (source IN ('manual','plan','derived'));

ALTER TABLE rule_edges DROP CONSTRAINT rule_edges_type_check;
ALTER TABLE rule_edges ADD CONSTRAINT rule_edges_type_check
    CHECK (type IN ('refines', 'needs', 'constrains', 'conflictsWith', 'amends', 'supersedes', 'wasDerivedFrom', 'buildDependsOn'));

COMMIT;
