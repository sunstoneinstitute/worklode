-- Refuses while a specDependsOn rule edge exists, so a rollback never drops one.
BEGIN;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM rule_edges WHERE type = 'specDependsOn') THEN
        RAISE EXCEPTION 'specDependsOn rule edges exist; move or delete them before rolling back';
    END IF;
END $$;

ALTER TABLE rule_edges DROP CONSTRAINT rule_edges_type_check;
ALTER TABLE rule_edges ADD CONSTRAINT rule_edges_type_check
    CHECK (type IN ('refines', 'needs', 'constrains', 'conflictsWith', 'amends', 'supersedes', 'wasDerivedFrom', 'buildDependsOn'));

COMMIT;
