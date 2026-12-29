-- The deployDependsOn dependency kind of WL-REQ-1901, between tasks and between
-- rules. Schema only.
BEGIN;

ALTER TABLE task_edges DROP CONSTRAINT task_edges_type_check;
ALTER TABLE task_edges ADD CONSTRAINT task_edges_type_check
    CHECK (type IN ('childOf','dependsOn','specDependsOn','buildDependsOn','deployDependsOn','followUpTo','duplicateOf'));

ALTER TABLE rule_edges DROP CONSTRAINT rule_edges_type_check;
ALTER TABLE rule_edges ADD CONSTRAINT rule_edges_type_check
    CHECK (type IN ('refines', 'needs', 'constrains', 'conflictsWith', 'amends', 'supersedes', 'wasDerivedFrom', 'buildDependsOn', 'specDependsOn', 'deployDependsOn'));

COMMIT;
