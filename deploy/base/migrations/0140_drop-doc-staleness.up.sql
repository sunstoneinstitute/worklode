-- The staleness sweep is gone (WL-REQ-1663, withdrawn), and its threshold with it.
ALTER TABLE projects DROP COLUMN doc_staleness_days;

-- The sweep's events hold the doc.stale:<slug>:<version> key without having
-- marked the plan stale. Free that key, or a withdrawn or changed rule could
-- never mark such a plan stale (WL-REQ-1664).
UPDATE events
   SET external_id = external_id || ':clock'
 WHERE source = 'system' AND type = 'doc.stale' AND payload->>'cause' = 'clock';
