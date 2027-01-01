-- Whether the last version of each withdrawn or superseded rule was accepted
-- (WL-REQ-1909). Migration 0147 could say so only where state_log holds the
-- withdrawal, and withdrawals were not logged there at first, so many accepted
-- versions got accepted = false. This sets the flag where something else stored
-- proves the accept, and marks the versions nothing proves anything about as not
-- recorded. It also flags what a server from before 0147 accepted while that ran.
-- It never clears the flag.
BEGIN;

ALTER TABLE rule_versions ADD COLUMN accepted_unrecorded boolean NOT NULL DEFAULT false;

-- The newest version of an accepted rule is accepted.
UPDATE rule_versions v SET accepted = true FROM rules r
 WHERE r.id = v.rule_id AND NOT v.accepted
   AND r.status = 'accepted' AND v.version = r.version;

-- retired is each such rule whose newest version is not flagged, with the first
-- of its unflagged versions. Only a normalize version can follow that one, and a
-- draft never gets one: it is normalized in place.
WITH retired AS MATERIALIZED (
    SELECT r.id AS rule_id, min(v.version) AS version, min(v.created_at) AS written,
           bool_or(v.change = 'normalize') AS normalized
      FROM rules r JOIN rule_versions v ON v.rule_id = r.id AND NOT v.accepted
     WHERE r.status IN ('withdrawn', 'superseded')
     GROUP BY r.id
), acts AS (
    SELECT 'accept' AS act, NULL::bigint AS rule_id, payload->>'rule' AS ref, received_at AS at
      FROM events WHERE type = 'rule.accepted'
    UNION ALL
    SELECT 'withdraw', NULL, line->>'old', received_at
      FROM events
     CROSS JOIN LATERAL jsonb_array_elements(
           CASE jsonb_typeof(payload->'resolved') WHEN 'array' THEN payload->'resolved' ELSE '[]' END) AS line
     WHERE type IN ('rule.superseded', 'clause.superseded')
    UNION ALL
    SELECT CASE change->>'old' WHEN 'draft' THEN 'withdraw a draft' ELSE 'withdraw an accepted' END,
           CASE entity_kind WHEN 'rule' THEN entity_id::bigint END, change->>'rule', at
      FROM state_log
     WHERE entity_kind IN ('rule', 'doc') AND change->>'field' = 'rule_status'
       AND change->>'old' IN ('draft', 'accepted') AND change->>'new' IN ('withdrawn', 'superseded')
), rule_acts AS MATERIALIZED (
    -- An act names the rule by the ref it had then, so one renamed since is found
    -- through ref_aliases.
    SELECT a.act, a.at, coalesce(a.rule_id, al.to_id::bigint, r.id) AS rule_id
      FROM (SELECT act, at, rule_id,
                   regexp_match(ref, '^([A-Z][A-Z0-9]*)-(?:CL|RULE|REQ|US)-([0-9]{1,15})$') AS ref FROM acts) a
      LEFT JOIN ref_aliases al ON al.to_kind = 'rule' AND al.old_ref = a.ref[1] || '-RULE-' || a.ref[2]
      LEFT JOIN projects p ON p.key = a.ref[1]
      LEFT JOIN rules r ON r.project_id = p.id AND r.number = a.ref[2]::bigint
), withdrawals AS MATERIALIZED (
    -- Document times are whole seconds, so these are too.
    SELECT rule_id, date_trunc('second', min(at)) AS at FROM rule_acts WHERE act = 'withdraw' GROUP BY rule_id
), spec_accepts AS MATERIALIZED (
    -- The first accept of each spec. accepted is the version it put into force: 1
    -- for a spec created as accepted, else the one its event names.
    SELECT DISTINCT ON (d.id) d.id AS doc_id, d.version, d.updated_at,
           l.at AS logged_at, date_trunc('second', e.received_at) AS at, l.change ? 'old' AS later,
           CASE WHEN l.change ? 'old' THEN substring(e.external_id FROM '^wl:DocumentAccepted:.*:([0-9]{1,9})$')::integer
                ELSE 1 END AS accepted
      FROM docs d
      JOIN state_log l ON l.entity_kind = 'doc' AND l.entity_id = d.id::text
      JOIN events e ON e.id = l.event_id
     WHERE d.kind = 'spec' AND l.change->>'field' = 'status' AND l.change->>'new' = 'accepted'
     ORDER BY d.id, l.id
), publications AS MATERIALIZED (
    -- Each spec version that was accepted as a whole: the first one, and those a
    -- revision or a patch landed as. The event names the version read just before
    -- the accept. Document times are whole seconds, so where the next version was
    -- written in that second too, nothing tells which of them was accepted.
    SELECT s.doc_id, s.logged_at AS at, s.accepted AS version
      FROM spec_accepts s
     WHERE s.accepted IS NOT NULL
       AND NOT (s.later AND s.accepted + 1 = s.version AND s.updated_at < s.at + interval '1 second')
       AND NOT (s.later AND EXISTS (SELECT 1 FROM doc_versions v
                                     WHERE v.doc_id = s.doc_id AND v.version = s.accepted + 1 AND v.created_at < s.at + interval '1 second'))
    UNION ALL
    SELECT s.doc_id, l.at, (l.change->>'new')::integer
      FROM spec_accepts s
      JOIN state_log l ON l.entity_kind = 'doc' AND l.entity_id = s.doc_id::text
     WHERE l.change->>'field' = 'version'
), arrangements AS MATERIALIZED (
    -- Every spec version that arranged such a rule, the current one included.
    SELECT x.doc_id, x.version, x.rule_id FROM doc_rule_versions x JOIN retired USING (rule_id)
    UNION ALL
    SELECT x.doc_id, d.version, x.rule_id FROM doc_rules x JOIN docs d ON d.id = x.doc_id JOIN retired USING (rule_id)
), proven AS (
    SELECT rule_id FROM retired WHERE normalized
    UNION
    SELECT t.rule_id FROM retired t JOIN rule_acts a ON a.rule_id = t.rule_id AND a.act = 'accept' AND a.at >= t.written
    UNION
    SELECT rule_id FROM rule_acts WHERE act = 'withdraw an accepted'
    UNION
    -- A publication accepted the newest version of every rule the spec arranged and
    -- that was not withdrawn yet, also where the spec showed an older one.
    SELECT t.rule_id
      FROM retired t
      JOIN withdrawals w ON w.rule_id = t.rule_id
      JOIN arrangements x ON x.rule_id = t.rule_id
      JOIN publications p ON p.doc_id = x.doc_id AND p.version = x.version
     WHERE p.at >= t.written AND p.at < w.at
    UNION
    -- An accepted spec shows a live rule only at an accepted version. So a version
    -- it showed before the rule was withdrawn was accepted, also where nothing
    -- above says when. A spec version's time is when it was last written.
    SELECT t.rule_id
      FROM retired t
      JOIN withdrawals w ON w.rule_id = t.rule_id
      JOIN doc_rule_versions x ON x.rule_id = t.rule_id AND x.rule_version >= t.version
      JOIN doc_versions v ON v.doc_id = x.doc_id AND v.version = x.version
      JOIN spec_accepts s ON s.doc_id = x.doc_id
     WHERE v.created_at >= s.at + interval '1 second' AND v.created_at < w.at
    UNION
    SELECT t.rule_id
      FROM retired t
      JOIN withdrawals w ON w.rule_id = t.rule_id
      JOIN doc_rules x ON x.rule_id = t.rule_id AND x.rule_version >= t.version
      JOIN spec_accepts s ON s.doc_id = x.doc_id
     WHERE s.at < w.at AND s.updated_at < w.at
)
UPDATE rule_versions v SET accepted = k.accepted, accepted_unrecorded = NOT k.accepted
  FROM (SELECT t.rule_id, p.rule_id IS NOT NULL AS accepted
          FROM retired t
          LEFT JOIN proven p ON p.rule_id = t.rule_id
          LEFT JOIN rule_acts d ON d.rule_id = t.rule_id AND d.act = 'withdraw a draft'
         WHERE d.rule_id IS NULL) k
 WHERE v.rule_id = k.rule_id AND NOT v.accepted;

COMMIT;
