-- The specDependsOn rule edge of WL-REQ-1901, beside needs until a later
-- migration drops it. Schema only: the needs rows move through the API.
BEGIN;

ALTER TABLE rule_edges DROP CONSTRAINT rule_edges_type_check;
ALTER TABLE rule_edges ADD CONSTRAINT rule_edges_type_check
    CHECK (type IN ('refines', 'needs', 'constrains', 'conflictsWith', 'amends', 'supersedes', 'wasDerivedFrom', 'buildDependsOn', 'specDependsOn'));

COMMIT;
