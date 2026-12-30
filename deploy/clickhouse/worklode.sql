-- The worklode database: the only agent telemetry Worklode can read
-- (WL-REQ-279, WL-REQ-1234, WL-REQ-1235).
--
-- The otel database holds everything the agents export, prompts and user
-- identities included. Views copy the few columns Worklode needs into the
-- three tables here as records arrive, and Worklode's account gets SELECT on
-- this database alone. Whoever takes that account sees session ids, repository
-- names, models, token counts, and command, tool and skill names. Never add a
-- user.* attribute, a Body, or prompt, response or tool content.
--
-- An administrator applies this file, and every statement can run again:
--
--   clickhouse-client --multiquery < worklode.sql
--
-- The views copy what arrives from then on. To copy what the otel tables
-- already hold, run each view's own query once. Running it again adds nothing:
--
--   for v in token_points_claude_mv token_points_codex_mv requests_mv activity_mv; do
--     t=${v%_mv}; t=${t%_claude}; t=${t%_codex}
--     clickhouse-client -q "INSERT INTO worklode.$t $(clickhouse-client -q \
--       "SELECT as_select FROM system.tables WHERE database = 'worklode' AND name = '$v' FORMAT TSVRaw")"
--   done
--
-- The account is not created here, because it has a password. It needs
-- readonly = 1 and one grant: SELECT ON worklode.*
--
-- The views run inside every insert into the otel tables, so a view that fails
-- stops telemetry for everyone. Their expressions must not throw. Before a
-- column of an otel table is renamed or removed, drop the views, and create
-- them again after an otel table was recreated.
--
-- A record exported twice has the same key both times. Read with FINAL, which
-- counts it once.

CREATE DATABASE IF NOT EXISTS worklode ON CLUSTER default;

-- What usage is billed from: one row per token count an agent reported. started
-- and at bound the interval it covers.
CREATE TABLE IF NOT EXISTS worklode.token_points ON CLUSTER default
(
    at      DateTime64(9, 'UTC'),
    started DateTime64(9, 'UTC'),
    session String,
    id      UInt64 COMMENT 'Tells apart the points of one session and time',
    service LowCardinality(String) COMMENT 'service.name of the agent',
    repo    LowCardinality(String) COMMENT 'owner/name, empty when the record names none',
    model   LowCardinality(String),
    effort  LowCardinality(String),
    speed   LowCardinality(String),
    source  LowCardinality(String) COMMENT 'main, subagent or auxiliary',
    class   LowCardinality(String) COMMENT 'input, output, cacheRead or cacheCreation',
    delta   Bool COMMENT 'False for a running total, which must not be summed',
    tokens  Int64
)
ENGINE = ReplicatedReplacingMergeTree
PARTITION BY toDate(at)
ORDER BY (session, at, id)
TTL toDateTime(at) + INTERVAL 30 DAY
SETTINGS ttl_only_drop_parts = 1;

-- Claude Code's requests to the model. They say what the token counts do not:
-- how long a cache write is kept, and the speed.
CREATE TABLE IF NOT EXISTS worklode.requests ON CLUSTER default
(
    at          DateTime64(9, 'UTC'),
    session     String,
    id          UInt64 COMMENT 'Hash of the request id',
    model       LowCardinality(String),
    source      LowCardinality(String) COMMENT 'main, subagent or auxiliary',
    speed       LowCardinality(String),
    input       Int64,
    output      Int64,
    cache_read  Int64,
    cache_write Int64,
    write_5m    Int64,
    write_1h    Int64
)
ENGINE = ReplicatedReplacingMergeTree
PARTITION BY toDate(at)
ORDER BY (session, id)
TTL toDateTime(at) + INTERVAL 30 DAY
SETTINGS ttl_only_drop_parts = 1;

-- The events of the task page's Activity card.
CREATE TABLE IF NOT EXISTS worklode.activity ON CLUSTER default
(
    at      DateTime64(9, 'UTC'),
    session String,
    id      UInt64,
    service LowCardinality(String) COMMENT 'service.name of the agent',
    event   LowCardinality(String),
    attrs   Map(LowCardinality(String), String) COMMENT 'Only the attributes WL-REQ-1235 lists'
)
ENGINE = ReplicatedReplacingMergeTree
PARTITION BY toDate(at)
ORDER BY (session, at, id)
TTL toDateTime(at) + INTERVAL 30 DAY
SETTINGS ttl_only_drop_parts = 1;

-- Claude Code's token counter. Two points that differ in any attribute, for
-- example skill.name, are two points, so the id covers all of them except who
-- the user is.
CREATE MATERIALIZED VIEW IF NOT EXISTS worklode.token_points_claude_mv ON CLUSTER default
TO worklode.token_points
DEFINER = default SQL SECURITY DEFINER
AS WITH
    if(Attributes['vcs.owner.name'] != '', Attributes['vcs.owner.name'], ResourceAttributes['vcs.owner.name']) AS repo_owner,
    if(Attributes['vcs.repository.name'] != '', Attributes['vcs.repository.name'], ResourceAttributes['vcs.repository.name']) AS repo_name,
    mapFilter((k, v) -> NOT startsWith(k, 'user.') AND k != 'organization.id', Attributes) AS anonymous
SELECT
    TimeUnix AS at,
    StartTimeUnix AS started,
    if(Attributes['session.id'] != '', Attributes['session.id'], ResourceAttributes['session.id']) AS session,
    cityHash64(session, StartTimeUnix, TimeUnix, mapSort(anonymous)) AS id,
    ServiceName AS service,
    if(repo_owner != '' AND repo_name != '', concat(repo_owner, '/', repo_name), '') AS repo,
    Attributes['model'] AS model,
    Attributes['effort'] AS effort,
    Attributes['speed'] AS speed,
    Attributes['query_source'] AS source,
    Attributes['type'] AS class,
    CAST(AggregationTemporality = 1, 'Bool') AS delta,
    accurateCastOrDefault(round(Value), 'Int64') AS tokens
FROM otel.otel_metrics_sum
WHERE MetricName = 'claude_code.token.usage';

-- Codex has no token counter with a session on it, so its rows come from the
-- log record of each completed response. Its input count includes the cached
-- part. The names are from Codex's published telemetry reference: no real
-- Codex record has been checked against them.
CREATE MATERIALIZED VIEW IF NOT EXISTS worklode.token_points_codex_mv ON CLUSTER default
TO worklode.token_points
DEFINER = default SQL SECURITY DEFINER
AS WITH
    if(LogAttributes['vcs.owner.name'] != '', LogAttributes['vcs.owner.name'], ResourceAttributes['vcs.owner.name']) AS repo_owner,
    if(LogAttributes['vcs.repository.name'] != '', LogAttributes['vcs.repository.name'], ResourceAttributes['vcs.repository.name']) AS repo_name,
    mapFilter((k, v) -> NOT startsWith(k, 'user.') AND k != 'organization.id', LogAttributes) AS anonymous,
    toInt64OrZero(LogAttributes['input_token_count']) AS prompt,
    toInt64OrZero(LogAttributes['cached_token_count']) AS cached,
    arrayJoin([('input', greatest(prompt - cached, 0)), ('cacheRead', cached),
               ('output', toInt64OrZero(LogAttributes['output_token_count']))]) AS part
SELECT
    Timestamp AS at,
    Timestamp AS started,
    multiIf(LogAttributes['session.id'] != '', LogAttributes['session.id'],
            ResourceAttributes['session.id'] != '', ResourceAttributes['session.id'],
            LogAttributes['conversation.id']) AS session,
    cityHash64(session, Timestamp, part.1, mapSort(anonymous)) AS id,
    'codex' AS service,
    if(repo_owner != '' AND repo_name != '', concat(repo_owner, '/', repo_name), '') AS repo,
    LogAttributes['model'] AS model,
    '' AS effort,
    'standard' AS speed,
    '' AS source,
    part.1 AS class,
    true AS delta,
    part.2 AS tokens
FROM otel.otel_logs
WHERE LogAttributes['event.name'] = 'codex.sse_event' AND LogAttributes['event.kind'] = 'response.completed';

-- The token counter names a request's source in three words, this event in
-- detail.
CREATE MATERIALIZED VIEW IF NOT EXISTS worklode.requests_mv ON CLUSTER default
TO worklode.requests
DEFINER = default SQL SECURITY DEFINER
AS WITH
    LogAttributes['query_source'] AS detail,
    mapFilter((k, v) -> NOT startsWith(k, 'user.') AND k != 'organization.id', LogAttributes) AS anonymous
SELECT
    Timestamp AS at,
    if(LogAttributes['session.id'] != '', LogAttributes['session.id'], ResourceAttributes['session.id']) AS session,
    if(LogAttributes['request_id'] != '', cityHash64(LogAttributes['request_id']),
       cityHash64(Timestamp, mapSort(anonymous))) AS id,
    LogAttributes['model'] AS model,
    multiIf(detail = '', '',
            detail = 'main' OR detail = 'sdk' OR startsWith(detail, 'repl_main_thread'), 'main',
            detail = 'subagent' OR startsWith(detail, 'agent:'), 'subagent',
            'auxiliary') AS source,
    LogAttributes['speed'] AS speed,
    toInt64OrZero(LogAttributes['input_tokens']) AS input,
    toInt64OrZero(LogAttributes['output_tokens']) AS output,
    toInt64OrZero(LogAttributes['cache_read_tokens']) AS cache_read,
    toInt64OrZero(LogAttributes['cache_creation_tokens']) AS cache_write,
    toInt64OrZero(LogAttributes['cache_creation_5m_tokens']) AS write_5m,
    toInt64OrZero(LogAttributes['cache_creation_1h_tokens']) AS write_1h
FROM otel.otel_logs
WHERE ScopeName = 'com.anthropic.claude_code.events' AND LogAttributes['event.name'] = 'api_request';

-- The only attributes that may leave otel_logs, per event (WL-REQ-1235).
CREATE MATERIALIZED VIEW IF NOT EXISTS worklode.activity_mv ON CLUSTER default
TO worklode.activity
DEFINER = default SQL SECURITY DEFINER
AS WITH
    multiIf(
        event = 'user_prompt', ['command_name'],
        event = 'subagent_completed', ['agent_type', 'total_tool_uses', 'duration_ms', 'total_tokens'],
        event = 'skill_activated', ['skill.name'],
        event = 'compaction', ['trigger', 'pre_tokens', 'post_tokens'],
        event = 'tool_decision' AND LogAttributes['decision'] = 'reject', ['tool_name', 'source'],
        event = 'permission_mode_changed', ['from_mode', 'to_mode'],
        event = 'api_retries_exhausted', ['status_code', 'total_attempts'],
        emptyArrayString()) AS allowed
SELECT
    Timestamp AS at,
    if(LogAttributes['session.id'] != '', LogAttributes['session.id'], ResourceAttributes['session.id']) AS session,
    cityHash64(session, service, event, attrs, LogAttributes['event.sequence']) AS id,
    ServiceName AS service,
    LogAttributes['event.name'] AS event,
    mapSort(mapFilter((k, v) -> has(allowed, k), LogAttributes)) AS attrs
FROM otel.otel_logs
WHERE ScopeName = 'com.anthropic.claude_code.events' AND notEmpty(allowed);
