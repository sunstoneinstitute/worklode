-- WL-REQ-1916, WL-REQ-1766: the Activity page's filter, a decision's source and
-- lode event tail --type each read the newest or oldest events of a type.
-- Without this index they read the whole log.
BEGIN;

CREATE INDEX events_type_id ON events (type, id);

COMMIT;
