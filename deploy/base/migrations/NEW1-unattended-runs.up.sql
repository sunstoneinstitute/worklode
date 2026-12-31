-- Unattended runs (WL-SPEC-86): a run, the tasks it worked on, and the agents
-- it launched. The limits a person set are constraints here, so no path
-- through the code can pass them.
BEGIN;

-- Whether the holder ended the lease itself. False after an expiry, and when
-- the lease was closed for it: its work may then still be on its machine. NULL
-- while the lease is open, and for leases that ended before this column.
ALTER TABLE leases ADD COLUMN released_by_holder boolean;

CREATE TABLE runs (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    state            text NOT NULL DEFAULT 'active'
                     CONSTRAINT runs_state_check CHECK (state IN ('active', 'ended')),
    -- live is state in the form run_projects can point a foreign key at.
    live             boolean NOT NULL GENERATED ALWAYS AS (state <> 'ended') STORED,
    kinds            text[] NOT NULL
                     CONSTRAINT runs_kinds_check CHECK (cardinality(kinds) > 0
                         AND NOT kinds && ARRAY['decision', 'rally', 'review', 'design']),
    max_agents       integer NOT NULL CONSTRAINT runs_max_agents_check CHECK (max_agents BETWEEN 1 AND 20),
    budget_micros    bigint NOT NULL CONSTRAINT runs_budget_check CHECK (budget_micros > 0),
    task_micros      bigint NOT NULL CONSTRAINT runs_task_budget_check CHECK (task_micros > 0),
    expires_at       timestamptz NOT NULL,
    max_restarts     integer NOT NULL CHECK (max_restarts >= 0),
    max_repairs      integer NOT NULL CHECK (max_repairs >= 0),
    may_merge        boolean NOT NULL,
    -- Whether its agents draw on the subscription of authorized_by, at list
    -- price, in place of a key that is billed per token.
    on_plan          boolean NOT NULL DEFAULT false,
    authorized_by    text NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    policy_version   text NOT NULL,
    created_at       timestamptz NOT NULL,
    ended_at         timestamptz,
    end_reason       text CONSTRAINT runs_end_reason_check
                     CHECK (end_reason IN ('stopped', 'budget', 'expired', 'idle', 'replaced')),
    end_note         text NOT NULL DEFAULT '',
    spent_micros     bigint NOT NULL DEFAULT 0 CHECK (spent_micros >= 0),
    reserved_micros  bigint NOT NULL DEFAULT 0 CHECK (reserved_micros >= 0),
    -- What agents reported beyond their reservations. spent_micros cannot
    -- hold it, so it is kept apart, and counts against what is left.
    overspent_micros bigint NOT NULL DEFAULT 0 CHECK (overspent_micros >= 0),
    -- The part of spent_micros that nobody could confirm (run_agents).
    unconfirmed_micros bigint NOT NULL DEFAULT 0,
    runner           text NOT NULL DEFAULT '',
    epoch            bigint NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    runner_seen_at   timestamptz,
    CONSTRAINT runs_within_budget CHECK (spent_micros + reserved_micros <= budget_micros),
    CONSTRAINT runs_unconfirmed_check CHECK (unconfirmed_micros BETWEEN 0 AND spent_micros),
    CONSTRAINT runs_time_check CHECK (expires_at > created_at AND expires_at <= created_at + interval '24 hours'),
    CONSTRAINT runs_ended_check CHECK ((state = 'ended') = (ended_at IS NOT NULL)
                                   AND (state = 'ended') = (end_reason IS NOT NULL)),
    CONSTRAINT runs_id_live_key UNIQUE (id, live)
);

-- live follows runs.live through the foreign key, so the index below holds
-- without any code keeping the copy true.
CREATE TABLE run_projects (
    run_id     bigint NOT NULL,
    project_id text NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    live       boolean NOT NULL DEFAULT true,
    PRIMARY KEY (run_id, project_id),
    FOREIGN KEY (run_id, live) REFERENCES runs (id, live) ON UPDATE CASCADE
);
-- At most one run that has not ended per project.
CREATE UNIQUE INDEX run_projects_one_live ON run_projects (project_id) WHERE live;

-- The tasks a person named, when the run is narrowed to some.
CREATE TABLE run_tasks (
    run_id  bigint NOT NULL REFERENCES runs (id),
    task_id text NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT ON UPDATE CASCADE,
    PRIMARY KEY (run_id, task_id)
);

CREATE TABLE run_attempts (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id          bigint NOT NULL REFERENCES runs (id),
    task_id         text NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT ON UPDATE CASCADE,
    request_id      text NOT NULL CHECK (request_id <> ''),
    lease_id        bigint NOT NULL REFERENCES leases (id) ON DELETE RESTRICT,
    state           text NOT NULL DEFAULT 'working' CONSTRAINT run_attempts_state_check
                    CHECK (state IN ('working', 'waiting', 'merging', 'merged', 'landed', 'parked')),
    park_reason     text CONSTRAINT run_attempts_park_reason_check
                    CHECK (park_reason IN ('review', 'merge-off', 'checks', 'conflict', 'crashed',
                                           'task-budget', 'budget', 'blocked', 'closed', 'taken',
                                           'deploy', 'stopped', 'no-change', 'outage', 'unsaved',
                                           'waits')),
    note            text NOT NULL DEFAULT '',
    repo            text NOT NULL,
    branch          text NOT NULL,
    worktree        text NOT NULL,
    head_sha        text NOT NULL DEFAULT '',
    pr_number       bigint NOT NULL DEFAULT 0 CHECK (pr_number >= 0),
    merge_sha       text NOT NULL DEFAULT '',
    saved_at        text NOT NULL DEFAULT '',
    restarts        integer NOT NULL DEFAULT 0 CHECK (restarts >= 0),
    repairs         integer NOT NULL DEFAULT 0 CHECK (repairs >= 0),
    reruns          integer NOT NULL DEFAULT 0 CHECK (reruns >= 0),
    -- A copy of the run's task_micros, so the row can hold its own limit.
    budget_micros   bigint NOT NULL CHECK (budget_micros > 0),
    spent_micros    bigint NOT NULL DEFAULT 0 CHECK (spent_micros >= 0),
    reserved_micros bigint NOT NULL DEFAULT 0 CHECK (reserved_micros >= 0),
    unconfirmed_micros bigint NOT NULL DEFAULT 0,
    -- The part of unconfirmed_micros that no agent can have spent
    -- (run_agents.ceiling_micros). The run paid it, and the task's limit
    -- leaves it out.
    unspent_micros  bigint NOT NULL DEFAULT 0,
    started_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    ended_at        timestamptz,
    CONSTRAINT run_attempts_within_budget CHECK (spent_micros - unspent_micros + reserved_micros <= budget_micros),
    CONSTRAINT run_attempts_unspent_check CHECK (unspent_micros BETWEEN 0 AND unconfirmed_micros),
    CONSTRAINT run_attempts_unconfirmed_check CHECK (unconfirmed_micros BETWEEN 0 AND spent_micros),
    CONSTRAINT run_attempts_parked_check CHECK ((state = 'parked') = (park_reason IS NOT NULL)),
    CONSTRAINT run_attempts_ended_check CHECK ((state IN ('landed', 'parked')) = (ended_at IS NOT NULL)),
    -- An attempt ends only when its last agent is settled.
    CONSTRAINT run_attempts_settled_check CHECK (ended_at IS NULL OR reserved_micros = 0),
    CONSTRAINT run_attempts_one_per_task UNIQUE (run_id, task_id),
    CONSTRAINT run_attempts_request UNIQUE (run_id, request_id)
);
-- A task is held by one run at a time.
CREATE UNIQUE INDEX run_attempts_one_open ON run_attempts (task_id) WHERE ended_at IS NULL;
CREATE UNIQUE INDEX run_attempts_open_lease ON run_attempts (lease_id) WHERE ended_at IS NULL;
-- What earlier runs did with a task.
CREATE INDEX run_attempts_task ON run_attempts (task_id, id);

CREATE TABLE run_agents (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    attempt_id      bigint NOT NULL REFERENCES run_attempts (id),
    request_id      text NOT NULL CHECK (request_id <> ''),
    purpose         text NOT NULL CONSTRAINT run_agents_purpose_check
                    CHECK (purpose IN ('build', 'resume', 'repair', 'rebase')),
    outcome         text CONSTRAINT run_agents_outcome_check
                    CHECK (outcome IN ('done', 'blocked', 'crashed', 'hung', 'budget', 'killed')),
    reserved_micros bigint NOT NULL CHECK (reserved_micros > 0),
    spent_micros    bigint NOT NULL DEFAULT 0,
    overspent_micros bigint NOT NULL DEFAULT 0 CHECK (overspent_micros >= 0),
    -- What it has spent for certain. An agent whose final cost is not known
    -- is charged its whole reservation, and this stays below spent_micros.
    confirmed_micros bigint NOT NULL DEFAULT 0,
    -- The most it can have spent, as its runner's meter holds it to. NULL when
    -- the runner has not said: then it is reserved_micros.
    ceiling_micros  bigint CHECK (ceiling_micros BETWEEN 0 AND reserved_micros),
    -- The hash of the launch's task token: a repeat of the request replaces
    -- that token, and ending the launch revokes it.
    token_hash      text NOT NULL,
    started_at      timestamptz NOT NULL,
    ended_at        timestamptz,
    CONSTRAINT run_agents_within_reservation CHECK (spent_micros BETWEEN 0 AND reserved_micros),
    CONSTRAINT run_agents_confirmed_check CHECK (confirmed_micros BETWEEN 0 AND spent_micros),
    CONSTRAINT run_agents_ended_check CHECK ((outcome IS NULL) = (ended_at IS NULL)),
    CONSTRAINT run_agents_request UNIQUE (attempt_id, request_id)
);
-- A new agent starts only after the last one is settled.
CREATE UNIQUE INDEX run_agents_one_open ON run_agents (attempt_id) WHERE ended_at IS NULL;
-- Every request with a task token asks whether the token is a run's.
CREATE INDEX run_agents_token ON run_agents (token_hash);

COMMIT;
