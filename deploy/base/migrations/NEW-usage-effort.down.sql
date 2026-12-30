-- Rows that differ in effort alone become one. They share a model, speed and
-- day, so they share a price and a currency, and SUM keeps an unpriced NULL.
BEGIN;

DROP TABLE usage_sync;
DROP INDEX agent_sessions_external_session_id_idx;

CREATE TEMP TABLE session_folded ON COMMIT DROP AS
SELECT agent_session_id, usage_day, model, speed,
       SUM(input_tokens) AS input_tokens,
       SUM(cache_write_5m_tokens) AS cache_write_5m_tokens,
       SUM(cache_write_1h_tokens) AS cache_write_1h_tokens,
       SUM(cache_read_tokens) AS cache_read_tokens,
       SUM(output_tokens) AS output_tokens,
       SUM(cost_amount) AS cost_amount,
       MIN(cost_currency) AS cost_currency
  FROM agent_session_usage GROUP BY 1, 2, 3, 4;
DELETE FROM agent_session_usage;
ALTER TABLE agent_session_usage DROP CONSTRAINT agent_session_usage_pkey;
ALTER TABLE agent_session_usage DROP COLUMN effort;
ALTER TABLE agent_session_usage ADD CONSTRAINT agent_session_usage_pkey
    PRIMARY KEY (agent_session_id, usage_day, model, speed);
INSERT INTO agent_session_usage (agent_session_id, usage_day, model, speed, input_tokens,
    cache_write_5m_tokens, cache_write_1h_tokens, cache_read_tokens, output_tokens, cost_amount, cost_currency)
SELECT * FROM session_folded;

CREATE TEMP TABLE overhead_folded ON COMMIT DROP AS
SELECT project_id, agent, external_session_id, usage_day, model, speed,
       SUM(input_tokens) AS input_tokens,
       SUM(cache_write_5m_tokens) AS cache_write_5m_tokens,
       SUM(cache_write_1h_tokens) AS cache_write_1h_tokens,
       SUM(cache_read_tokens) AS cache_read_tokens,
       SUM(output_tokens) AS output_tokens,
       SUM(cost_amount) AS cost_amount,
       MIN(cost_currency) AS cost_currency
  FROM project_overhead_usage GROUP BY 1, 2, 3, 4, 5, 6;
DELETE FROM project_overhead_usage;
ALTER TABLE project_overhead_usage DROP CONSTRAINT project_overhead_usage_pkey;
ALTER TABLE project_overhead_usage DROP COLUMN effort;
ALTER TABLE project_overhead_usage ADD CONSTRAINT project_overhead_usage_pkey
    PRIMARY KEY (project_id, agent, external_session_id, usage_day, model, speed);
INSERT INTO project_overhead_usage (project_id, agent, external_session_id, usage_day, model, speed, input_tokens,
    cache_write_5m_tokens, cache_write_1h_tokens, cache_read_tokens, output_tokens, cost_amount, cost_currency)
SELECT * FROM overhead_folded;

COMMIT;
