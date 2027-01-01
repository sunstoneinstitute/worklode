-- WL-REQ-1916: the events of one project, however far back they lie. Nothing but
-- the payload says what an event is about, so a project whose last event is old
-- was found by reading the log back to it.
BEGIN;

-- What a payload names, as 'kind:id'. It lists every key event attribution
-- looks at, in any of its forms, and leaves choosing between them to it. A rule's
-- ref goes without the word for its kind, which can change after the event.
-- Changing this function takes rebuilding the index below. The cut keeps an odd
-- payload from being refused for its length.
CREATE FUNCTION event_subjects(payload jsonb) RETURNS text[]
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
SELECT array_agg(DISTINCT left(s.kind || ':' || s.id, 200)) FROM (
    SELECT k.kind, payload ->> k.key AS id
      FROM (VALUES ('task', 'task'), ('doc', 'doc'), ('doc', 'wl:subject'), ('idea', 'idea'), ('project', 'project')) AS k(kind, key)
    UNION ALL
    SELECT 'task', jsonb_array_elements_text(CASE jsonb_typeof(payload -> 'tasks') WHEN 'array' THEN payload -> 'tasks' END)
    UNION ALL
    SELECT 'rule', regexp_replace(r.ref, '^([A-Z][A-Z0-9]*)-[A-Z]+-0*([0-9]+)$', '\1-\2')
      FROM (SELECT payload ->> 'rule'
            UNION ALL
            SELECT jsonb_array_elements_text(CASE jsonb_typeof(payload -> 'rules') WHEN 'array' THEN payload -> 'rules' END)) AS r(ref)
) AS s
WHERE s.id <> ''
$$;

CREATE INDEX events_subjects_idx ON events USING gin (event_subjects(payload));

COMMIT;
