-- WL-REQ-1916, WL-REQ-1766: the Activity page's filter, a decision's source and
-- lode event tail --type each read the newest or oldest events of a type.
-- Without this index they read the whole log.
--
-- CONCURRENTLY, so that the running server goes on writing events meanwhile. It
-- does not run in a transaction, so the file holds this one statement.
CREATE INDEX CONCURRENTLY events_type_id ON events (type, id);
