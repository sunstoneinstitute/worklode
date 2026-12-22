-- The rule version a review task judges (WL-REQ-1929), so the doc-lifecycle
-- subscriber can tell when that review is settled. task_targets (WL-REQ-1897)
-- replaces both columns.
ALTER TABLE tasks
    ADD COLUMN about_rule bigint REFERENCES rules(id),
    ADD COLUMN about_rule_version integer,
    ADD CONSTRAINT tasks_about_rule_version_check
        CHECK ((about_rule IS NULL) = (about_rule_version IS NULL));

CREATE INDEX tasks_about_rule ON tasks (about_rule) WHERE about_rule IS NOT NULL;

-- Rule-version reviews were minted about a spec arranging the rule, with the
-- rule and version only in the title. Match the minted title and body, so a
-- hand-written task keeps its link.
UPDATE tasks t
   SET about_rule = r.id, about_rule_version = m.parts[3]::integer, about_doc = NULL
  FROM (SELECT id, regexp_match(title, '^Review ([A-Z][A-Z0-9]*)-(?:REQ|RULE)-([0-9]+) v([0-9]+)$') AS parts
          FROM tasks
         WHERE kind = 'review' AND body LIKE 'Version % was accepted and is substantive (%') m
  JOIN projects p ON p.key = m.parts[1]
  JOIN rules r ON r.project_id = p.id AND r.number = m.parts[2]::bigint
 WHERE t.id = m.id;
