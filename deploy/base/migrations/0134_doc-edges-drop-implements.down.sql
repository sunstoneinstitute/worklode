ALTER TABLE doc_revision_edges DROP CONSTRAINT doc_revision_edges_type_check;
ALTER TABLE doc_revision_edges ADD CONSTRAINT doc_revision_edges_type_check
    CHECK (type = ANY (ARRAY['covers', 'implements', 'requires', 'wasDerivedFrom', 'blockedBy', 'defers']));
ALTER TABLE doc_edges DROP CONSTRAINT doc_edges_type_check;
ALTER TABLE doc_edges ADD CONSTRAINT doc_edges_type_check
    CHECK (type = ANY (ARRAY['covers', 'implements', 'requires', 'wasDerivedFrom', 'blockedBy', 'defers']));
