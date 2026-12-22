-- Point rule-version reviews back at the lowest-id spec arranging the rule,
-- which is where they were minted.
UPDATE tasks t
   SET about_doc = (SELECT min(dr.doc_id) FROM doc_rules dr JOIN docs d ON d.id = dr.doc_id
                     WHERE dr.rule_id = t.about_rule AND d.kind = 'spec')
 WHERE t.about_rule IS NOT NULL AND t.about_doc IS NULL;

DROP INDEX tasks_about_rule;
ALTER TABLE tasks
    DROP CONSTRAINT tasks_about_rule_version_check,
    DROP COLUMN about_rule_version,
    DROP COLUMN about_rule;
