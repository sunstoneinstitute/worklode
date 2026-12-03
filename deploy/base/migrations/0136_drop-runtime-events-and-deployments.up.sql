-- The lode-watch pod informer and the Flux handler's deployment-status and
-- runtime-event writes are gone (WL-1532); nothing reads or writes these.
DROP TABLE runtime_events;
DROP TABLE deployments;
