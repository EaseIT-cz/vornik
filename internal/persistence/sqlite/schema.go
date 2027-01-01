package sqlite

// schemaSQL is the consolidated SQLite schema for the five
// design-doc starter tables. Idempotent via CREATE TABLE IF NOT
// EXISTS — multiple Connect/Migrate calls converge on the same
// shape without ordering concerns.
//
// Translation notes (Postgres → SQLite):
//
//   - Enum types (task_status, execution_status, etc.) → TEXT
//     columns. The CHECK constraints below validate values at write
//     time so a typo lands as an error rather than a silent garbage
//     row. The set of allowed values mirrors models.go constants;
//     keep them in sync when adding new statuses.
//   - TIMESTAMP WITH TIME ZONE → TEXT (ISO 8601). SQLite has no
//     dedicated time type. Go's `time.Time.Scan` round-trips through
//     ISO 8601 cleanly when the column is TEXT.
//   - TEXT[] (Postgres arrays) → TEXT (JSON-encoded). The repos use
//     sqliteStringArray helpers to marshal/unmarshal.
//   - JSONB → BLOB. SQLite has no JSON column type; the repos store
//     bytes verbatim and parse on read.
//   - GIN indexes → omitted. SQLite has no analog; queries that
//     touch JSON fields scan instead. Acceptable at the dev/test
//     scale this backend targets.
//   - `NOW()` defaults → omitted at the schema layer; repos pass an
//     explicit `time.Now()` value on every INSERT, matching the
//     Postgres-side pattern that already populates these defensively.
//   - Foreign keys live on tasks/executions/artifacts to catch
//     orphaned rows during integration tests. ON DELETE rules mirror
//     the Postgres bootstrap.
const schemaSQL = `

-- ============================================================
-- tasks
-- ============================================================
` + tasksTableSQL + `;
CREATE INDEX IF NOT EXISTS idx_tasks_project    ON tasks(project_id);
CREATE INDEX IF NOT EXISTS idx_tasks_project_status ON tasks(project_id, status);
CREATE INDEX IF NOT EXISTS idx_tasks_status     ON tasks(status);
CREATE INDEX IF NOT EXISTS idx_tasks_parent     ON tasks(parent_task_id);
CREATE INDEX IF NOT EXISTS idx_tasks_lease_exp  ON tasks(lease_expires_at);
CREATE INDEX IF NOT EXISTS idx_tasks_created    ON tasks(created_at);
CREATE INDEX IF NOT EXISTS idx_tasks_chat_turn  ON tasks(chat_turn_id) WHERE chat_turn_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_created_by_api_key ON tasks(created_by_api_key_id) WHERE created_by_api_key_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_mission ON tasks(mission_id, status) WHERE mission_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_created_by_actor ON tasks(created_by_actor, created_at DESC) WHERE created_by_actor IS NOT NULL;

-- ============================================================
-- executions
-- ============================================================
CREATE TABLE IF NOT EXISTS executions (
    id                     TEXT PRIMARY KEY,
    task_id                TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    project_id             TEXT NOT NULL,
    workflow_id            TEXT NOT NULL,
    workflow_revision      TEXT NOT NULL,
    workflow_snapshot      BLOB,
    status                 TEXT NOT NULL DEFAULT 'PENDING'
                           CHECK (status IN ('PENDING','RUNNING','COMPLETED','FAILED','CANCELLED','PAUSED')),
    current_step_id        TEXT,
    completed_steps        TEXT NOT NULL DEFAULT '[]', -- JSON array
    state_snapshot         BLOB,
    result                 BLOB,
    error_message          TEXT,
    error_code             TEXT,
    started_at             TEXT,
    completed_at           TEXT,
    created_at             TEXT NOT NULL,
    updated_at             TEXT NOT NULL,
    -- Migration 48 (failure-forensics fork lineage). All nullable;
    -- only set on executions that are forks of an earlier run.
    parent_execution_id    TEXT,
    forked_from_step_id    TEXT,
    forked_prompt_override TEXT,
    -- Migration 283 (#1069; written as 276): the commit the execution's worktree started at.
    base_commit            TEXT
);
CREATE INDEX IF NOT EXISTS idx_executions_task    ON executions(task_id);
CREATE INDEX IF NOT EXISTS idx_executions_project ON executions(project_id);
CREATE INDEX IF NOT EXISTS idx_executions_status  ON executions(status);
CREATE INDEX IF NOT EXISTS idx_executions_parent  ON executions(parent_execution_id) WHERE parent_execution_id IS NOT NULL;

-- ============================================================
-- artifacts
-- ============================================================
CREATE TABLE IF NOT EXISTS artifacts (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL,
    execution_id        TEXT REFERENCES executions(id) ON DELETE CASCADE,
    task_id             TEXT REFERENCES tasks(id) ON DELETE SET NULL,
    name                TEXT NOT NULL,
    artifact_class      TEXT NOT NULL
                        CHECK (artifact_class IN ('INPUT','OUTPUT','INTERMEDIATE','LOG')),
    storage_path        TEXT NOT NULL,
    size_bytes          INTEGER,
    content_hash_sha256 TEXT,
    mime_type           TEXT,
    created_at          TEXT NOT NULL,
    origin              TEXT NOT NULL DEFAULT 'unknown',
    producing_step_id   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_artifacts_project   ON artifacts(project_id);
CREATE INDEX IF NOT EXISTS idx_artifacts_execution ON artifacts(execution_id);
CREATE INDEX IF NOT EXISTS idx_artifacts_task      ON artifacts(task_id);
CREATE INDEX IF NOT EXISTS idx_artifacts_hash      ON artifacts(content_hash_sha256);

-- ============================================================
-- tool_audit_log
-- ============================================================
CREATE TABLE IF NOT EXISTS tool_audit_log (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL,
    task_id             TEXT NOT NULL,
    execution_id        TEXT NOT NULL,
    step_id             TEXT NOT NULL DEFAULT '',
    tool_name           TEXT NOT NULL,
    tool_input          TEXT NOT NULL DEFAULT '',
    tool_output         TEXT NOT NULL DEFAULT '',
    duration_ms         INTEGER NOT NULL DEFAULT 0,
    -- Typed outcome (migration 168). Both default to '' = UNKNOWN, never 'ok':
    -- a pre-migration row must not read as a success. See
    -- https://docs.vornik.io §3.2
    outcome             TEXT NOT NULL DEFAULT '',
    outcome_class       TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tool_audit_project   ON tool_audit_log(project_id);
CREATE INDEX IF NOT EXISTS idx_tool_audit_task      ON tool_audit_log(task_id);
CREATE INDEX IF NOT EXISTS idx_tool_audit_execution ON tool_audit_log(execution_id);
CREATE INDEX IF NOT EXISTS idx_tool_audit_tool_name ON tool_audit_log(tool_name);
CREATE INDEX IF NOT EXISTS idx_tool_audit_created   ON tool_audit_log(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_tool_audit_outcome_class ON tool_audit_log(outcome_class, created_at DESC);

-- ============================================================
-- task_watchers
-- ============================================================
CREATE TABLE IF NOT EXISTS task_watchers (
    task_id    TEXT NOT NULL,
    chat_id    INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (task_id, chat_id)
);
CREATE INDEX IF NOT EXISTS idx_task_watchers_task ON task_watchers(task_id);

-- ============================================================
-- api_keys
-- ============================================================
CREATE TABLE IF NOT EXISTS api_keys (
    id                TEXT PRIMARY KEY,
    project_id        TEXT NOT NULL,
    name              TEXT NOT NULL,
    key_hash          TEXT NOT NULL UNIQUE,
    key_prefix        TEXT NOT NULL,
    created_at        TEXT NOT NULL,
    last_used_at      TEXT,
    expires_at        TEXT,
    revoked_at        TEXT,
    created_by        TEXT,
    rate_limit_rps    INTEGER,
    rate_limit_burst  INTEGER,
    -- Companion-plugin scope (LLD 21). All four are nullable;
    -- only set when a companion grant handler mints the key.
    allowed_workflows TEXT,        -- JSON array of workflow IDs; NULL = all project workflows
    budget_cap_usd    REAL,        -- lifetime USD cap for this key; NULL = uncapped
    client_kind       TEXT,        -- "claude-code", "codex", "opencode", "gemini-cli"; NULL = non-companion
    session_label     TEXT,        -- operator-friendly session marker
    default_repo_scope TEXT,       -- migration 110: repo_scope stamped on memory calls that omit it; NULL = none. Rollback (ALTER TABLE ... DROP COLUMN) needs SQLite >= 3.35.0 (2021); older builds reject DROP COLUMN and must recreate the table instead.
    -- Companion RAG capabilities (LLD 22). Default 0 so existing
    -- keys can't read or write project memory until explicitly granted.
    memory_read       INTEGER NOT NULL DEFAULT 0,
    memory_write      INTEGER NOT NULL DEFAULT 0,
    skill_read        INTEGER NOT NULL DEFAULT 0,
    skill_write       INTEGER NOT NULL DEFAULT 0,
    skill_admin       INTEGER NOT NULL DEFAULT 0,
    -- git-over-HTTPS push gate (LLD slice 2). Default 0 = read-only.
    allow_push        INTEGER NOT NULL DEFAULT 0,
    -- migration 201: refuse every companion task tool (broker design §8). Default 0.
    delegate_disabled INTEGER NOT NULL DEFAULT 0,
    -- migration 208: the agent admin key (agent-administered Vornik design §5)
    agent_admin       INTEGER NOT NULL DEFAULT 0,
    agent_namespace   TEXT NOT NULL DEFAULT '',
    allowed_tools     TEXT,
    remember_default_ttl_days INTEGER -- migration 278 (#1109): remember expiry when a call passes no ttl_days; NULL = class default
);
CREATE INDEX IF NOT EXISTS idx_api_keys_project   ON api_keys(project_id);
-- migration 210: one live agent admin key per namespace (review 20261002-f66a F1)
CREATE UNIQUE INDEX IF NOT EXISTS api_keys_one_agent_admin_per_namespace
    ON api_keys (agent_namespace) WHERE agent_admin = 1 AND revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_api_keys_active    ON api_keys(key_hash) WHERE revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_api_keys_client_kind ON api_keys(client_kind) WHERE client_kind IS NOT NULL;

-- ============================================================
-- webhook_events
-- ============================================================
CREATE TABLE IF NOT EXISTS webhook_events (
    id            TEXT PRIMARY KEY,
    project_id    TEXT NOT NULL,
    source        TEXT NOT NULL,
    event_id      TEXT NOT NULL DEFAULT '',
    payload_hash  TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL,
    task_id       TEXT,
    error_code    TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_webhook_events_project ON webhook_events(project_id);
CREATE INDEX IF NOT EXISTS idx_webhook_events_status  ON webhook_events(status);
CREATE INDEX IF NOT EXISTS idx_webhook_events_created ON webhook_events(created_at DESC);

-- ============================================================
-- task_messages
-- ============================================================
CREATE TABLE IF NOT EXISTS task_messages (
    id           TEXT PRIMARY KEY,
    task_id      TEXT NOT NULL,
    execution_id TEXT,
    parent_id    TEXT,
    author_kind  TEXT NOT NULL,
    author_id    TEXT,
    message_kind TEXT NOT NULL,
    content      TEXT NOT NULL DEFAULT '',
    metadata     BLOB,
    created_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_task_messages_task    ON task_messages(task_id, created_at);
CREATE INDEX IF NOT EXISTS idx_task_messages_parent  ON task_messages(parent_id);

-- ============================================================
-- task_scratchpads
-- ============================================================
CREATE TABLE IF NOT EXISTS task_scratchpads (
    task_id            TEXT PRIMARY KEY,
    summary            TEXT NOT NULL DEFAULT '',
    facts              BLOB,
    open_questions     BLOB,
    current_phase      TEXT,
    phase_history      BLOB,
    last_execution_id  TEXT,
    updated_at         TEXT NOT NULL
);

-- ============================================================
-- telegram_task_threads
-- ============================================================
CREATE TABLE IF NOT EXISTS telegram_task_threads (
    id         TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL,
    chat_id    INTEGER NOT NULL,
    thread_id  INTEGER NOT NULL,
    topic_name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    closed_at  TEXT,
    UNIQUE (chat_id, thread_id)
);
CREATE INDEX IF NOT EXISTS idx_telegram_threads_task ON telegram_task_threads(task_id);

-- ============================================================
-- autonomy_evaluations
-- ============================================================
CREATE TABLE IF NOT EXISTS autonomy_evaluations (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL,
    outcome     TEXT NOT NULL,
    reason      TEXT NOT NULL DEFAULT '',
    task_id     TEXT,
    task_type   TEXT NOT NULL DEFAULT '',
    workflow_id TEXT NOT NULL DEFAULT '',
    prompt_hash TEXT NOT NULL DEFAULT '',
    duration_ms INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL,
    proposed_prompt TEXT -- migration 261 (#602): set only on WOULD_START
);
CREATE INDEX IF NOT EXISTS idx_autonomy_eval_project_created ON autonomy_evaluations(project_id, created_at DESC);

-- ============================================================
-- intent_verdicts
-- ============================================================
CREATE TABLE IF NOT EXISTS intent_verdicts (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL,
    task_id          TEXT,
    execution_id     TEXT,
    chat_id          INTEGER,
    tool_name        TEXT NOT NULL,
    tool_args        TEXT NOT NULL DEFAULT '',
    heuristic_risk   TEXT NOT NULL,
    heuristic_conf   REAL NOT NULL DEFAULT 0,
    heuristic_rec    TEXT NOT NULL,
    heuristic_reason TEXT NOT NULL DEFAULT '',
    heuristic_lat_ms INTEGER NOT NULL DEFAULT 0,
    llm_risk         TEXT,
    llm_conf         REAL,
    llm_rec          TEXT,
    llm_reason       TEXT,
    llm_lat_ms       INTEGER,
    llm_model        TEXT,
    final_risk       TEXT NOT NULL,
    final_rec        TEXT NOT NULL,
    created_at       TEXT NOT NULL,
    refined_at       TEXT
);
CREATE INDEX IF NOT EXISTS idx_intent_verdicts_project_created ON intent_verdicts(project_id, created_at DESC);

-- ============================================================
-- task_judge_verdicts
-- ============================================================
CREATE TABLE IF NOT EXISTS task_judge_verdicts (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL,
    task_id     TEXT NOT NULL UNIQUE,
    role        TEXT NOT NULL,
    model       TEXT NOT NULL,
    verdict     TEXT NOT NULL,
    confidence  REAL NOT NULL DEFAULT 0,
    signals     BLOB,
    summary     TEXT NOT NULL DEFAULT '',
    cost_usd    REAL NOT NULL DEFAULT 0,
    recorded_at TEXT NOT NULL,
    failure_class TEXT
);
CREATE INDEX IF NOT EXISTS idx_judge_verdicts_project_recorded ON task_judge_verdicts(project_id, recorded_at DESC);

-- ============================================================
-- task_post_mortems
-- ============================================================
CREATE TABLE IF NOT EXISTS task_post_mortems (
    task_id           TEXT PRIMARY KEY,
    project_id        TEXT NOT NULL,
    summary           TEXT NOT NULL,
    model             TEXT NOT NULL,
    prompt_tokens     INTEGER NOT NULL DEFAULT 0,
    completion_tokens INTEGER NOT NULL DEFAULT 0,
    cost_usd          REAL NOT NULL DEFAULT 0,
    recorded_at       TEXT NOT NULL
);

-- ============================================================
-- memory_retrieval_audit
-- ============================================================
CREATE TABLE IF NOT EXISTS memory_retrieval_audit (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL,
    task_id      TEXT,
    execution_id TEXT,
    step_id      TEXT,
    role         TEXT,
    query        TEXT NOT NULL DEFAULT '',
    chunk_ids    TEXT NOT NULL DEFAULT '[]',
    retrieved_at TEXT NOT NULL,
    -- Companion RAG (LLD 22): structured agent-vs-companion split.
    -- actor_kind ∈ {"agent","companion"}; actor_id is role name for
    -- agents, key.ID for companion calls. Nullable so legacy rows
    -- read back cleanly.
    actor_kind   TEXT,
    actor_id     TEXT,
    -- Migration 75: per-deposit repo partitioning.
    repo_scope   TEXT
);
CREATE INDEX IF NOT EXISTS idx_memory_audit_project_scope ON memory_retrieval_audit(project_id, repo_scope, retrieved_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_audit_project_time ON memory_retrieval_audit(project_id, retrieved_at DESC);

-- ============================================================
-- memory_search_stages (P3 routing trace sink; mirrors Postgres migration 135)
-- ============================================================
CREATE TABLE IF NOT EXISTS memory_search_stages (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL,
    trace_id    TEXT,
    stage       TEXT NOT NULL,
    parameters  TEXT NOT NULL DEFAULT '{}',
    created_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memory_search_stages_project_time ON memory_search_stages(project_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_search_stages_stage ON memory_search_stages(stage);

-- ============================================================
-- memory_ingest_audit — per-call ingest record (migration 74 in postgres).
-- Companion-direct deposits via IngestCompanionNote bypass
-- project_ingest_queue, so the queue's per-row producer_role + state
-- don't see them. This table captures one row per attempt regardless
-- of gate decision, indexed on (project_id, ingested_at DESC) for the
-- dashboard query and on actor_id for "what did key X deposit".
-- ============================================================
CREATE TABLE IF NOT EXISTS memory_ingest_audit (
    id              TEXT PRIMARY KEY,
    project_id      TEXT NOT NULL,
    actor_kind      TEXT,
    actor_id        TEXT,
    source_name     TEXT NOT NULL,
    content_hash    TEXT NOT NULL,
    content_bytes   INTEGER NOT NULL,
    proposed_class  TEXT,
    decision        TEXT NOT NULL CHECK (decision IN ('admitted','quarantined','rejected')),
    gate_failed     TEXT,
    chunks_admitted INTEGER NOT NULL DEFAULT 0,
    ingested_at     TEXT NOT NULL,
    -- LLD: repo_scope partitions deposits within a single project so
    -- the operator's many repos don't pollute each other's RAG.
    -- NULL = uncategorized; "*" = cross-cutting (surfaces in every
    -- scoped query); any other string = repo token. Migration 75
    -- in postgres; SQLite mirror landed in the same release.
    repo_scope      TEXT,
    -- Migration 218 parity: the refuted Hermes-mirrored chunk a reinstate
    -- brought back (GitHub #76). NULL on every other row.
    reinstated_chunk_id TEXT
);
CREATE INDEX IF NOT EXISTS idx_memory_ingest_audit_project_time ON memory_ingest_audit(project_id, ingested_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_ingest_audit_actor ON memory_ingest_audit(actor_id) WHERE actor_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_memory_ingest_audit_project_scope ON memory_ingest_audit(project_id, repo_scope, ingested_at DESC);

-- ============================================================
-- task_llm_usage — round 2 (financial)
-- ============================================================
CREATE TABLE IF NOT EXISTS task_llm_usage (
    id                    TEXT PRIMARY KEY,
    project_id            TEXT NOT NULL,
    task_id               TEXT,
    execution_id          TEXT,
    step_id               TEXT NOT NULL DEFAULT '',
    role                  TEXT NOT NULL,
    model                 TEXT NOT NULL,
    prompt_tokens         INTEGER NOT NULL DEFAULT 0,
    completion_tokens     INTEGER NOT NULL DEFAULT 0,
    iterations            INTEGER NOT NULL DEFAULT 1,
    cost_usd              REAL NOT NULL DEFAULT 0,
    source                TEXT NOT NULL DEFAULT 'workflow_step',
    session_id            TEXT,
    recorded_at           TEXT NOT NULL,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
    -- Migration 149 parity: API key attributed to this usage row (copied
    -- from the recording task's created_by_api_key_id, or resolved from
    -- context for task-less external_api calls). NULL = unattributed.
    api_key_id            TEXT,
    -- Migration 152 parity: the stage was served from the LLM RESPONSE cache,
    -- so cost and tokens are zero and the row exists only to keep the stage
    -- visible. Distinct from cache_*_tokens, which is the provider's prompt
    -- cache on a call that did happen.
    cache_hit             INTEGER NOT NULL DEFAULT 0,
    -- Migration 267 parity (#473, GDPR design §4.24): who received the prompt.
    recipient             TEXT NOT NULL DEFAULT '',
    -- Migration 288 parity (#1240): the calculated cost, what the provider said
    -- it charged, and which of them cost_usd is. NULL / '' = from before it.
    computed_cost_usd     REAL,
    provider_cost_usd     REAL,
    cost_source           TEXT NOT NULL DEFAULT '',
    -- Migration 159 parity: the token counts were DERIVED, not reported by the
    -- provider (some embedding backends return none). Qualifies the token
    -- columns only; cost_usd is unaffected.
    tokens_estimated      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_llm_usage_project_time ON task_llm_usage(project_id, recorded_at DESC);
CREATE INDEX IF NOT EXISTS idx_llm_usage_task        ON task_llm_usage(task_id);
-- Postgres migration 254: the instance-wide SumCost filters on recorded_at
-- alone (ui-design-refresh-design.md §20).
CREATE INDEX IF NOT EXISTS idx_task_llm_usage_recorded_at ON task_llm_usage(recorded_at);
CREATE INDEX IF NOT EXISTS idx_llm_usage_api_key     ON task_llm_usage(api_key_id) WHERE api_key_id IS NOT NULL;

-- ============================================================
-- budget_reservations — in-flight claims on the LLM hard-cap
-- budget (trading-hardening §1). Inserted at task admission,
-- settled at task termination; the admission txn sums unsettled
-- rows so concurrent admissions can't overshoot the cap. No FK on
-- task_id — the gate runs before the task row exists (see the
-- Postgres migration 103 comment).
-- ============================================================
CREATE TABLE IF NOT EXISTS budget_reservations (
    id            TEXT PRIMARY KEY,
    project_id    TEXT NOT NULL,
    task_id       TEXT NOT NULL,
    estimated_usd REAL NOT NULL,
    reserved_at   TEXT NOT NULL,
    settled_at    TEXT
);
CREATE INDEX IF NOT EXISTS idx_budget_reservations_unsettled ON budget_reservations(project_id) WHERE settled_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_budget_reservations_task      ON budget_reservations(task_id);

-- ============================================================
-- a2a_push_configs — per-task A2A webhook push-notification
-- config (url + optional bearer token the caller wants echoed).
-- Lets the daemon POST task-state updates to an A2A caller that
-- isn't holding an open SSE stream. Keyed by task_id.
-- ============================================================
CREATE TABLE IF NOT EXISTS a2a_push_configs (
    task_id      TEXT PRIMARY KEY,
    url          TEXT NOT NULL,
    token        TEXT,
    created_at   TEXT NOT NULL,
    -- the task status last pushed by the companion outbox (migration 203)
    pushed_state TEXT
);

-- ============================================================
-- recovery_events — append-only marker for graceful-recovery exits
-- (execution reached a Recovery:true terminal). See
-- https://docs.vornik.io
-- ============================================================
CREATE TABLE IF NOT EXISTS recovery_events (
    id            TEXT PRIMARY KEY,
    project_id    TEXT NOT NULL,
    task_id       TEXT NOT NULL,
    execution_id  TEXT NOT NULL,
    workflow_id   TEXT NOT NULL DEFAULT '',
    terminal_id   TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_recovery_events_created ON recovery_events(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_recovery_events_project ON recovery_events(project_id);

-- ============================================================
-- trading_orders — round 2 (financial)
-- ============================================================
CREATE TABLE IF NOT EXISTS trading_orders (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL,
    task_id             TEXT,
    execution_id        TEXT,
    broker_order_id     TEXT,
    idempotency_key     TEXT NOT NULL,
    mode                TEXT NOT NULL,
    symbol              TEXT NOT NULL,
    action              TEXT NOT NULL,
    order_type          TEXT NOT NULL,
    qty                 REAL NOT NULL,
    filled_qty          REAL NOT NULL DEFAULT 0,
    limit_price         REAL,
    stop_price          REAL,
    time_in_force       TEXT NOT NULL DEFAULT 'DAY',
    status              TEXT NOT NULL,
    last_status_reason  TEXT NOT NULL DEFAULT '',
    submitted_at        TEXT NOT NULL,
    terminal_at         TEXT,
    UNIQUE (project_id, idempotency_key)
);
CREATE INDEX IF NOT EXISTS idx_trading_orders_project_submitted ON trading_orders(project_id, submitted_at DESC);
CREATE INDEX IF NOT EXISTS idx_trading_orders_status            ON trading_orders(status);
CREATE INDEX IF NOT EXISTS idx_trading_orders_symbol            ON trading_orders(project_id, symbol);

-- ============================================================
-- trading_fills — round 2 (financial)
-- ============================================================
CREATE TABLE IF NOT EXISTS trading_fills (
    id             TEXT PRIMARY KEY,
    order_id       TEXT NOT NULL,
    project_id     TEXT NOT NULL,
    symbol         TEXT NOT NULL,
    qty            REAL NOT NULL,
    price          REAL NOT NULL,
    commission_usd REAL,
    exec_id        TEXT,
    account_id     TEXT,
    source         TEXT NOT NULL DEFAULT 'reconcile',
    source_detail  TEXT,
    filled_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_trading_fills_project_time ON trading_fills(project_id, filled_at DESC);
CREATE INDEX IF NOT EXISTS idx_trading_fills_order        ON trading_fills(order_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_trading_fills_exec  ON trading_fills(account_id, exec_id) WHERE exec_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_trading_fills_filled_at    ON trading_fills(filled_at);

-- ============================================================
-- trading_fills_shadow — reconcile-side fill ledger (2026-06-26)
-- ============================================================
CREATE TABLE IF NOT EXISTS trading_fills_shadow (
    id             TEXT PRIMARY KEY,
    order_id       TEXT,
    project_id     TEXT NOT NULL,
    symbol         TEXT NOT NULL,
    qty            REAL NOT NULL,
    price          REAL NOT NULL,
    commission_usd REAL,
    exec_id        TEXT,
    account_id     TEXT,
    source         TEXT NOT NULL DEFAULT 'reconcile',
    source_detail  TEXT,
    filled_at      TEXT NOT NULL,
    recorded_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_trading_fills_shadow_project_time ON trading_fills_shadow(project_id, filled_at DESC);

-- ============================================================
-- trading_safety_events — round 2 (financial)
-- ============================================================
CREATE TABLE IF NOT EXISTS trading_safety_events (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL,
    recorded_at TEXT NOT NULL,
    kind        TEXT NOT NULL,
    severity    TEXT NOT NULL DEFAULT 'warn',
    symbol      TEXT,
    detail      BLOB
);
CREATE INDEX IF NOT EXISTS idx_trading_safety_project_time ON trading_safety_events(project_id, recorded_at DESC);
CREATE INDEX IF NOT EXISTS idx_trading_safety_kind         ON trading_safety_events(kind);

-- ============================================================
-- trading_positions_snapshots — round 2 (financial)
-- ============================================================
CREATE TABLE IF NOT EXISTS trading_positions_snapshots (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL,
    recorded_at         TEXT NOT NULL,
    cash_usd            REAL NOT NULL DEFAULT 0,
    equity_usd          REAL NOT NULL DEFAULT 0,
    unrealised_pl_usd   REAL NOT NULL DEFAULT 0,
    realised_pl_day_usd REAL NOT NULL DEFAULT 0,
    positions_json      BLOB
);
CREATE INDEX IF NOT EXISTS idx_trading_snapshots_project_time ON trading_positions_snapshots(project_id, recorded_at DESC);

-- ============================================================
-- execution_step_outcomes — round 3 (memory/KG)
-- ============================================================
CREATE TABLE IF NOT EXISTS execution_step_outcomes (
    id                    TEXT PRIMARY KEY,
    project_id            TEXT NOT NULL,
    task_id               TEXT NOT NULL,
    execution_id          TEXT NOT NULL,
    step_id               TEXT NOT NULL,
    role                  TEXT NOT NULL DEFAULT '',
    model                 TEXT NOT NULL DEFAULT '',
    agent_image_id        TEXT,
    outcome               TEXT NOT NULL,
    attributed_to_step_id TEXT,
    error_class           TEXT NOT NULL DEFAULT '',
    error_detail          TEXT NOT NULL DEFAULT '',
    duration_ms           INTEGER,
    finalized_at          TEXT,
    recorded_at           TEXT NOT NULL,
    hallucination_signals BLOB,
    -- migration 106 parity: budget-stamp columns for the instinct ↔ tool-budget seam
    complexity_tier       TEXT,
    effective_tool_budget INTEGER,
    tool_calls_used       INTEGER,
    -- migration 137 parity: taint-lineage tracking columns
    untrusted_content_used BOOLEAN NOT NULL DEFAULT 0,
    untrusted_sources      BLOB,
    requires_review        BOOLEAN NOT NULL DEFAULT 0,
    -- migration 169 parity: the container's exit status. NULL = no container
    -- ran, which is NOT the same as exiting 0.
    container_exit_code    INTEGER,
    -- migration 204 parity: the agent container's reported cgroup memory
    -- high-water mark; NULL = not reported (agent container memory limits §2.3a).
    container_memory_peak_bytes INTEGER,
    -- migration 175 parity: what the step was TOLD at its first model request,
    -- as hashes into step_prompts. '' = not recorded.
    prompt_system_hash     TEXT NOT NULL DEFAULT '',
    prompt_user_hash       TEXT NOT NULL DEFAULT '',
    prompt_tools_hash      TEXT NOT NULL DEFAULT '',
    -- migration 178 parity: the two files at the container boundary
    -- (task.json in, result.json out) as hashes into step_prompts.
    input_hash             TEXT NOT NULL DEFAULT '',
    result_hash            TEXT NOT NULL DEFAULT '',
    -- migration 266 parity (GitHub #954): the step's own test verdict and
    -- its workflow; NULL on rows written before.
    test_verdict           TEXT CHECK (test_verdict IS NULL OR test_verdict IN ('passed', 'failed')),
    workflow_id            TEXT
);
CREATE INDEX IF NOT EXISTS idx_step_outcomes_execution ON execution_step_outcomes(execution_id);
CREATE INDEX IF NOT EXISTS idx_step_outcomes_prompt_system ON execution_step_outcomes(prompt_system_hash) WHERE prompt_system_hash <> '';
CREATE INDEX IF NOT EXISTS idx_step_outcomes_prompt_user   ON execution_step_outcomes(prompt_user_hash)   WHERE prompt_user_hash <> '';
CREATE INDEX IF NOT EXISTS idx_step_outcomes_prompt_tools  ON execution_step_outcomes(prompt_tools_hash)  WHERE prompt_tools_hash <> '';
CREATE INDEX IF NOT EXISTS idx_step_outcomes_input  ON execution_step_outcomes(input_hash)  WHERE input_hash <> '';
CREATE INDEX IF NOT EXISTS idx_step_outcomes_result ON execution_step_outcomes(result_hash) WHERE result_hash <> '';

-- migration 175 parity: content-addressed parts of a step's first model
-- request, redacted at write, pruned when no outcome row references them.
-- ============================================================
-- agent_secrets — migration 205 (agent-administered Vornik design §8.1)
CREATE TABLE IF NOT EXISTS agent_secrets (
    namespace          TEXT NOT NULL,
    name               TEXT NOT NULL,
    kind               TEXT NOT NULL CHECK (kind IN ('secret','oauth_token')),
    ciphertext         BLOB NOT NULL,
    nonce              BLOB NOT NULL,
    created_by_device  TEXT NOT NULL DEFAULT '',
    created_at         TEXT NOT NULL,
    updated_at         TEXT NOT NULL,
    key_version        INTEGER NOT NULL DEFAULT 0, -- migration 235 (#571 A4)
    PRIMARY KEY (namespace, name)
);

-- approver devices, pairings, approval requests — migration 206
-- (agent-administered Vornik design §9)
CREATE TABLE IF NOT EXISTS approver_devices (
    id            TEXT PRIMARY KEY,
    label         TEXT NOT NULL,
    token_hash    TEXT NOT NULL UNIQUE,
    paired_at     TEXT        NOT NULL,
    paired_by     TEXT NOT NULL,
    last_used_at  TEXT        NOT NULL,
    revoked_at    TEXT       ,
    -- migration 215: rotation sharing and dead-value recognition (design
    -- §9.2, amendment 2026-10-05 "Rotation must survive a lost response")
    prev_token_hash  TEXT,
    rotation_nonce   TEXT,
    share_until      TEXT,
    dead_token_hash  TEXT,
    dead_reason      TEXT,
    share_admitted   INTEGER NOT NULL DEFAULT 0,
    share_streak     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_approver_devices_prev_token ON approver_devices (prev_token_hash);
CREATE INDEX IF NOT EXISTS idx_approver_devices_dead_token ON approver_devices (dead_token_hash);
-- Postgres migration 255: acknowledged approver notices (GitHub #806,
-- agent-administered design part 06 §6.5 amendment 2026-11-17).
CREATE TABLE IF NOT EXISTS approver_notice_acks (
    notice_key TEXT PRIMARY KEY,
    acked_at   TEXT NOT NULL,
    acked_by   TEXT NOT NULL
);

-- Postgres migration 260: companion keys bound to a GitHub Actions workflow
-- (GitHub #792, design 27). The claim set is unique; event_names is stored
-- sorted. Reads join api_keys, since foreign keys are off here.
CREATE TABLE IF NOT EXISTS companion_key_oidc_trusts (
    id               TEXT PRIMARY KEY,
    key_id           TEXT NOT NULL,
    issuer           TEXT NOT NULL,
    audience         TEXT NOT NULL,
    repository_id    INTEGER NOT NULL,
    repository       TEXT NOT NULL,
    ref              TEXT NOT NULL,
    job_workflow_ref TEXT NOT NULL,
    event_names      TEXT NOT NULL,
    created_at       TEXT NOT NULL,
    created_by       TEXT NOT NULL,
    last_used_at     TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_companion_key_oidc_trusts_claims ON companion_key_oidc_trusts
    (issuer, audience, repository_id, repository, ref, job_workflow_ref, event_names);
CREATE INDEX IF NOT EXISTS idx_companion_key_oidc_trusts_key ON companion_key_oidc_trusts (key_id);

-- Postgres migration 270: the companion OAuth surface (GitHub #673, LLD 25
-- F2). Codes and tokens are stored as SHA-256 hashes only.
CREATE TABLE IF NOT EXISTS companion_oauth_clients (
    id            TEXT PRIMARY KEY,
    client_name   TEXT NOT NULL,
    redirect_uris TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    last_used_at  TEXT,
    fetched_at    TEXT
);
CREATE TABLE IF NOT EXISTS companion_oauth_codes (
    id             TEXT PRIMARY KEY,
    code_hash      TEXT NOT NULL UNIQUE,
    client_id      TEXT NOT NULL,
    key_id         TEXT NOT NULL,
    user_id        TEXT NOT NULL DEFAULT '',
    redirect_uri   TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    resource       TEXT NOT NULL,
    family_id      TEXT NOT NULL,
    expires_at     TEXT NOT NULL,
    created_at     TEXT NOT NULL,
    consumed_at    TEXT
);
CREATE INDEX IF NOT EXISTS idx_companion_oauth_codes_client ON companion_oauth_codes (client_id);
CREATE INDEX IF NOT EXISTS idx_companion_oauth_codes_key ON companion_oauth_codes (key_id);
-- GitHub #1026 (LLD 25): a family revocation's mark, written before the token UPDATE.
CREATE TABLE IF NOT EXISTS companion_oauth_revoked_families (
    family_id  TEXT PRIMARY KEY,
    revoked_at TEXT NOT NULL
);
-- GitHub #1024 (LLD 25 F4.1 A): device authorizations; codes hashed.
CREATE TABLE IF NOT EXISTS companion_oauth_device_codes (
    id               TEXT PRIMARY KEY,
    device_code_hash TEXT NOT NULL UNIQUE,
    user_code_hash   TEXT NOT NULL UNIQUE,
    client_id        TEXT NOT NULL,
    resource         TEXT NOT NULL,
    family_id        TEXT NOT NULL,
    status           TEXT NOT NULL,
    key_id           TEXT NOT NULL DEFAULT '',
    user_id          TEXT NOT NULL DEFAULT '',
    interval_seconds INTEGER NOT NULL,
    last_polled_at   TEXT,
    expires_at       TEXT NOT NULL,
    created_at       TEXT NOT NULL,
    decided_at       TEXT,
    consumed_at      TEXT
);
CREATE INDEX IF NOT EXISTS idx_companion_oauth_device_codes_client ON companion_oauth_device_codes (client_id);
CREATE INDEX IF NOT EXISTS idx_companion_oauth_device_codes_key ON companion_oauth_device_codes (key_id);
CREATE TABLE IF NOT EXISTS companion_oauth_tokens (
    id                TEXT PRIMARY KEY,
    token_hash        TEXT NOT NULL UNIQUE,
    kind              TEXT NOT NULL CHECK (kind IN ('access', 'refresh')),
    client_id         TEXT NOT NULL,
    key_id            TEXT NOT NULL,
    user_id           TEXT NOT NULL DEFAULT '',
    resource          TEXT NOT NULL,
    family_id         TEXT NOT NULL,
    family_started_at TEXT NOT NULL,
    expires_at        TEXT NOT NULL,
    created_at        TEXT NOT NULL,
    consumed_at       TEXT,
    revoked_at        TEXT
);
CREATE INDEX IF NOT EXISTS idx_companion_oauth_tokens_family ON companion_oauth_tokens (family_id);
CREATE INDEX IF NOT EXISTS idx_companion_oauth_tokens_client ON companion_oauth_tokens (client_id);
CREATE INDEX IF NOT EXISTS idx_companion_oauth_tokens_key ON companion_oauth_tokens (key_id);
-- GitHub #1227: companion call tickets (migration 285).
CREATE TABLE IF NOT EXISTS companion_call_tickets (
    ticket_hash TEXT PRIMARY KEY,
    key_id      TEXT NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
    tool        TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    expires_at  TEXT NOT NULL,
    used_at     TEXT
);
CREATE TABLE IF NOT EXISTS broker_key_schedules (
    id                 TEXT PRIMARY KEY,
    project_id         TEXT NOT NULL,
    api_key_id         TEXT NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
    workflow_id        TEXT NOT NULL,
    request_id         TEXT NOT NULL,
    doc                TEXT NOT NULL,
    doc_sha256         TEXT NOT NULL,
    state              TEXT NOT NULL CHECK (state IN ('pending', 'active', 'stopped')),
    created_at         TEXT NOT NULL,
    approved_at        TEXT,
    approved_by_device TEXT NOT NULL DEFAULT '',
    stopped_at         TEXT,
    stopped_by         TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_broker_key_schedules_key ON broker_key_schedules (api_key_id, created_at);
CREATE INDEX IF NOT EXISTS idx_broker_key_schedules_active ON broker_key_schedules (created_at) WHERE state = 'active';
CREATE TABLE IF NOT EXISTS agent_workflow_previews (
    id              TEXT PRIMARY KEY,
    request_id      TEXT NOT NULL UNIQUE,
    rendered_sha256 TEXT NOT NULL,
    namespace       TEXT NOT NULL,
    project_id      TEXT NOT NULL,
    workflow_id     TEXT NOT NULL,
    device_id       TEXT NOT NULL,
    state           TEXT NOT NULL CHECK (state IN ('running', 'completed', 'stopped', 'failed')),
    cost_usd        REAL NOT NULL DEFAULT 0,
    started_at      TEXT NOT NULL,
    finished_at     TEXT
);
CREATE INDEX IF NOT EXISTS idx_agent_workflow_previews_ns ON agent_workflow_previews (namespace, started_at);
CREATE INDEX IF NOT EXISTS idx_companion_call_tickets_key ON companion_call_tickets (key_id, expires_at);

-- Postgres migration 289: missions (GitHub #1230).
CREATE TABLE IF NOT EXISTS missions (
    id                TEXT PRIMARY KEY,
    project_id        TEXT NOT NULL,
    charter           TEXT NOT NULL,
    model             TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL CHECK (status IN ('ACTIVE', 'WAITING_OPERATOR', 'PAUSED', 'STOPPED')),
    turn_no           INTEGER NOT NULL DEFAULT 0,
    lease_expires_at  TEXT,
    next_wake_at      TEXT,
    not_before        TEXT,
    daily_token_limit INTEGER NOT NULL,
    tasks_created     INTEGER NOT NULL DEFAULT 0,
    idle_turns        INTEGER NOT NULL DEFAULT 0,
    failed_turns      INTEGER NOT NULL DEFAULT 0,
    notice            TEXT NOT NULL DEFAULT '',
    notice_sent_at    TEXT,
    limit_notice_day  TEXT NOT NULL DEFAULT '',
    created_by        TEXT NOT NULL DEFAULT '',
    summary           TEXT NOT NULL DEFAULT '',
    summary_seq       INTEGER NOT NULL DEFAULT 0,
    summary_failures  INTEGER NOT NULL DEFAULT 0,
    report_mode       TEXT NOT NULL DEFAULT 'none',
    notify_needs      INTEGER NOT NULL DEFAULT 1,
    notify_jobs       INTEGER NOT NULL DEFAULT 0,
    notify_status     INTEGER NOT NULL DEFAULT 0,
    notice_type       TEXT NOT NULL DEFAULT 'needs',
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_missions_project ON missions (project_id, created_at);
CREATE TABLE IF NOT EXISTS mission_events (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    mission_id    TEXT NOT NULL REFERENCES missions(id) ON DELETE CASCADE,
    kind          TEXT NOT NULL CHECK (kind IN ('task', 'operator')),
    reference     TEXT NOT NULL,
    task_id       TEXT NOT NULL DEFAULT '',
    task_status   TEXT NOT NULL DEFAULT '',
    body          TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL,
    consumed_turn INTEGER,
    delivery      TEXT NOT NULL DEFAULT 'off',
    UNIQUE (mission_id, kind, reference)
);
CREATE INDEX IF NOT EXISTS idx_mission_events_waiting ON mission_events (created_at) WHERE delivery = 'waiting';
CREATE INDEX IF NOT EXISTS idx_mission_events_pending ON mission_events (mission_id) WHERE consumed_turn IS NULL;
CREATE TABLE IF NOT EXISTS mission_messages (
    mission_id   TEXT NOT NULL REFERENCES missions(id) ON DELETE CASCADE,
    seq          INTEGER NOT NULL,
    turn_no      INTEGER NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('operator', 'event', 'assistant', 'tool', 'judge')),
    content      TEXT NOT NULL,
    tool_calls   TEXT NOT NULL DEFAULT '',
    tool_call_id TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    PRIMARY KEY (mission_id, seq)
);

-- Postgres migration 290: what a mission has read (GitHub #1230).
CREATE TABLE IF NOT EXISTS mission_sources (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    mission_id      TEXT NOT NULL REFERENCES missions(id) ON DELETE CASCADE,
    source_hash     TEXT NOT NULL,
    requires_review BOOLEAN NOT NULL,
    sources         TEXT,
    created_at      TEXT NOT NULL,
    cleared_at      TEXT,
    cleared_by      TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_mission_sources_uncleared ON mission_sources (mission_id, source_hash) WHERE cleared_at IS NULL;
CREATE TABLE IF NOT EXISTS mission_reports (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    mission_id  TEXT NOT NULL REFERENCES missions(id) ON DELETE CASCADE,
    report_hash TEXT NOT NULL,
    body        TEXT NOT NULL,
    outside     BOOLEAN NOT NULL,
    message_seq INTEGER NOT NULL,
    delivery    TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    UNIQUE (mission_id, report_hash)
);
CREATE INDEX IF NOT EXISTS idx_mission_reports_waiting ON mission_reports (created_at) WHERE delivery = 'waiting';
CREATE TABLE IF NOT EXISTS mission_chats (
    channel    TEXT NOT NULL,
    session_id TEXT NOT NULL,
    mission_id TEXT NOT NULL REFERENCES missions(id) ON DELETE CASCADE,
    bound_by   TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (channel, session_id)
);
CREATE INDEX IF NOT EXISTS idx_mission_chats_mission ON mission_chats (mission_id);
CREATE TABLE IF NOT EXISTS mission_chat_messages (
    channel    TEXT NOT NULL,
    chat       TEXT NOT NULL,
    message_id TEXT NOT NULL,
    mission_id TEXT NOT NULL REFERENCES missions(id) ON DELETE CASCADE,
    question   TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (channel, chat, message_id)
);
CREATE INDEX IF NOT EXISTS idx_mission_chat_messages_mission ON mission_chat_messages (mission_id);
CREATE TABLE IF NOT EXISTS mission_chat_replies (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    mission_id   TEXT NOT NULL REFERENCES missions(id) ON DELETE CASCADE,
    reference    TEXT NOT NULL,
    channel      TEXT NOT NULL,
    session_id   TEXT NOT NULL,
    speaker      TEXT NOT NULL,
    author       TEXT NOT NULL,
    told         BOOLEAN NOT NULL,
    ready_seq    INTEGER,
    delivered_at TEXT,
    created_at   TEXT NOT NULL,
    UNIQUE (mission_id, reference)
);
CREATE INDEX IF NOT EXISTS idx_mission_chat_replies_open ON mission_chat_replies (id) WHERE delivered_at IS NULL;
CREATE TABLE IF NOT EXISTS task_chat_messages (
    channel       TEXT NOT NULL,
    chat          TEXT NOT NULL,
    message_id    TEXT NOT NULL,
    thread        TEXT NOT NULL,
    task_id       TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    checkpoint_id TEXT NOT NULL,
    to_task       BOOLEAN NOT NULL,
    created_at    TEXT NOT NULL,
    PRIMARY KEY (channel, chat, message_id)
);
CREATE INDEX IF NOT EXISTS idx_task_chat_messages_task ON task_chat_messages (task_id);
CREATE INDEX IF NOT EXISTS idx_task_chat_messages_thread ON task_chat_messages (channel, chat, thread, message_id) WHERE thread <> '';
CREATE TABLE IF NOT EXISTS task_end_notices (
    task_id  TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    told_end TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS task_inherited_sources (
    task_id         TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    source_hash     TEXT NOT NULL,
    requires_review BOOLEAN NOT NULL,
    sources         TEXT,
    PRIMARY KEY (task_id, source_hash)
);
CREATE TABLE IF NOT EXISTS task_observed_sources (
    task_id     TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    source_hash TEXT NOT NULL,
    sources     TEXT NOT NULL,
    PRIMARY KEY (task_id, source_hash)
);
CREATE TABLE IF NOT EXISTS task_outside_texts (
    task_id    TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    text_hash  TEXT NOT NULL,
    source     TEXT NOT NULL,
    body       TEXT NOT NULL,
    is_cut     INTEGER NOT NULL,
    PRIMARY KEY (task_id, text_hash)
);
CREATE TABLE IF NOT EXISTS write_decisions (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL,
    task_id     TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    mission_id  TEXT NOT NULL DEFAULT '',
    surface     TEXT NOT NULL,
    action_hash TEXT NOT NULL,
    texts_hash  TEXT NOT NULL,
    action      TEXT NOT NULL,
    answer      TEXT NOT NULL DEFAULT '',
    cause       TEXT NOT NULL DEFAULT '',
    reason      TEXT NOT NULL DEFAULT '',
    model       TEXT NOT NULL DEFAULT '',
    tokens      INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_write_decisions_task ON write_decisions (task_id);
CREATE INDEX IF NOT EXISTS idx_write_decisions_mission ON write_decisions (mission_id, created_at) WHERE mission_id <> '';

-- Postgres migration 256: GitHub App-manifest states (GitHub #802,
-- github-app-channel design, "One-click App creation", Data).
CREATE TABLE IF NOT EXISTS github_app_manifest_states (
    state_hash   TEXT PRIMARY KEY,
    session_hash TEXT NOT NULL,
    api_base     TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    expires_at   TEXT NOT NULL,
    used_at      TEXT
);
CREATE INDEX IF NOT EXISTS idx_github_app_manifest_states_session ON github_app_manifest_states (session_hash);

-- Postgres migration 257: GitHub App bindings (GitHub #800,
-- github-app-channel design, "Install-to-onboard").
CREATE TABLE IF NOT EXISTS github_app_deliveries (
    delivery_id TEXT PRIMARY KEY,
    received_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_github_app_deliveries_received ON github_app_deliveries (received_at);
CREATE TABLE IF NOT EXISTS github_app_repositories (
    repo            TEXT PRIMARY KEY,
    installation_id INTEGER NOT NULL,
    project_id      TEXT NOT NULL,
    state           TEXT NOT NULL,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    app_id          INTEGER
);
CREATE INDEX IF NOT EXISTS idx_github_app_repositories_installation ON github_app_repositories (installation_id);
CREATE TABLE IF NOT EXISTS github_app_installations (
    installation_id INTEGER PRIMARY KEY,
    suspended       INTEGER NOT NULL DEFAULT 0,
    updated_at      TEXT NOT NULL,
    app_id          INTEGER
);

CREATE TABLE IF NOT EXISTS approver_pairings (
    code_hash    TEXT PRIMARY KEY,
    label        TEXT NOT NULL,
    created_at   TEXT        NOT NULL,
    expires_at   TEXT        NOT NULL,
    redeemed_at  TEXT       ,
    claim_hash   TEXT UNIQUE,
    request_id   TEXT,
    device_id    TEXT
);
` + agentApprovalRequestsTableSQL + `;
CREATE INDEX IF NOT EXISTS agent_approval_requests_pending ON agent_approval_requests (status, created_at);

-- agent approval grants — migration 209 (agent-administered Vornik design §7)
CREATE TABLE IF NOT EXISTS agent_account_transitions (
 scope TEXT PRIMARY KEY, epoch BIGINT NOT NULL DEFAULT 0 CHECK(epoch >= 0),
 busy BOOLEAN NOT NULL DEFAULT FALSE, owner TEXT NOT NULL DEFAULT '',
 operation TEXT NOT NULL DEFAULT '', started_at TEXT NOT NULL DEFAULT ''
);

` + agentIntegrationApprovalsTableSQL + `;
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_integration_approvals_shared
    ON agent_integration_approvals (project_id, integration) WHERE owner_user_id IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_integration_approvals_owned
    ON agent_integration_approvals (project_id, integration, owner_user_id) WHERE owner_user_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS agent_integration_approvals_ns ON agent_integration_approvals (namespace);
CREATE TABLE IF NOT EXISTS agent_workflow_approvals (
    workflow_id         TEXT PRIMARY KEY,
    namespace           TEXT NOT NULL,
    project_id          TEXT NOT NULL,
    reach_hash          TEXT NOT NULL,
    approved_by_device  TEXT NOT NULL,
    approved_at         TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS agent_workflow_approvals_ns ON agent_workflow_approvals (namespace);
CREATE TABLE IF NOT EXISTS agent_namespace_budgets (
    namespace           TEXT PRIMARY KEY,
    ceiling_usd         REAL NOT NULL,
    approved_by_device  TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);

-- refused agent-admin calls — migration 229 (agent-administered design
-- §23.2, GitHub #172): who, what, which rule; never the input.
CREATE TABLE IF NOT EXISTS agent_admin_refusals (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL,
    namespace   TEXT NOT NULL,
    key_id      TEXT NOT NULL,
    verb        TEXT NOT NULL,
    rule        TEXT NOT NULL,
    created_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agent_admin_refusals_ns_created ON agent_admin_refusals (namespace, created_at);
CREATE INDEX IF NOT EXISTS idx_agent_admin_refusals_project_created ON agent_admin_refusals (project_id, created_at);

-- agent model destination approvals — migration 214 (agent-administered
-- design §18.6 item 2 in detail)
CREATE TABLE IF NOT EXISTS agent_model_provider_approvals (
    namespace           TEXT NOT NULL,
    destination         TEXT NOT NULL,
    approved_by_device  TEXT NOT NULL,
    approved_at         TEXT NOT NULL,
    removed_at          TEXT,
    PRIMARY KEY (namespace, destination)
);

-- agent connector installs — migration 226 (agent-administered design
-- §19.14.8 item 6; GitHub #314)
CREATE TABLE IF NOT EXISTS agent_connector_installs (
    workflow_id    TEXT PRIMARY KEY,
    namespace      TEXT NOT NULL,
    project_id     TEXT NOT NULL,
    connector      TEXT NOT NULL,
    account_label  TEXT NOT NULL DEFAULT 'default',
    device_id      TEXT NOT NULL,
    installed_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agent_connector_installs_ns ON agent_connector_installs (namespace);

-- broker_actions — migration 202 (broker write-actions design §5.2)
-- ============================================================
CREATE TABLE IF NOT EXISTS broker_actions (
 account_ns_epoch INTEGER CHECK(account_ns_epoch >= 0),
 account_daemon_epoch INTEGER CHECK(account_daemon_epoch >= 0),
    action_id     TEXT PRIMARY KEY,
    project_id    TEXT NOT NULL,
    task_id       TEXT NOT NULL,
    api_key_id    TEXT,
    workflow_id   TEXT NOT NULL,
    action_kind   TEXT NOT NULL,
    tool          TEXT NOT NULL,
    args_json     BLOB NOT NULL,
    args_sha256   TEXT NOT NULL,
    status        TEXT NOT NULL CHECK (status IN ('staged','pending','approved','executing','executed','failed','rejected','expired','unknown','discarded','proposal_missing','proposal_invalid')),
    approver      TEXT,
    outcome_json  BLOB,
    outcome_class TEXT CHECK (outcome_class IS NULL OR outcome_class IN ('ok','tool_error','pre_send_error','timeout','transport_error','operator_resolved')),
    created_at    TEXT NOT NULL,
    expires_at    TEXT NOT NULL,
    decided_at    TEXT,
    executed_at   TEXT,
    -- the §6 front state last pushed to the companion (Postgres migration 203)
    pushed_state  TEXT,
    UNIQUE (task_id, action_kind)
);
CREATE INDEX IF NOT EXISTS idx_broker_actions_status ON broker_actions (status, project_id, created_at);

-- broker_standing_grants — migration 213 (broker write-actions design,
-- tier 2 standing grants, item 10 and round 4's key_hash)
-- ============================================================
CREATE TABLE IF NOT EXISTS broker_standing_grants (
    id                     TEXT PRIMARY KEY,
    project_id             TEXT NOT NULL,
    namespace              TEXT NOT NULL DEFAULT '',
    workflow_id            TEXT NOT NULL,
    action                 TEXT NOT NULL,
    key_paths              TEXT NOT NULL,
    key_values             TEXT NOT NULL,
    key_hash               TEXT NOT NULL,
    max_uses               INTEGER NOT NULL CHECK (max_uses BETWEEN 1 AND 20),
    uses_left              INTEGER NOT NULL CHECK (uses_left >= 0 AND uses_left <= max_uses),
    expires_at             TEXT NOT NULL,
    created_at             TEXT NOT NULL,
    created_by             TEXT NOT NULL,
    seed_action_id         TEXT NOT NULL,
    reach_hash_at_creation TEXT NOT NULL,
    active                 INTEGER NOT NULL DEFAULT 1,
    paused                 INTEGER NOT NULL DEFAULT 0,
    suspended_at           TEXT,
    revoked_at             TEXT,
    digest_through         TEXT NOT NULL,
    -- migration 220 (design §22.2.16); also in sqliteAdditiveColumns.
    account_label          TEXT NOT NULL DEFAULT '',
    account_identity       TEXT NOT NULL DEFAULT '',
    key_version            INTEGER NOT NULL DEFAULT 0 -- migration 236 (#571 A4)
);
CREATE INDEX IF NOT EXISTS idx_broker_standing_grants_class ON broker_standing_grants (project_id, workflow_id, action);
CREATE INDEX IF NOT EXISTS idx_broker_standing_grants_ns ON broker_standing_grants (namespace);
CREATE INDEX IF NOT EXISTS idx_broker_actions_approver ON broker_actions (approver);

CREATE TABLE IF NOT EXISTS step_prompts (
    hash       TEXT PRIMARY KEY,
    part       TEXT NOT NULL,
    body       TEXT NOT NULL,
    bytes      INTEGER NOT NULL,
    created_at TEXT NOT NULL
);
-- llm_exchanges — migration 177 parity (llm-exchange record/replay design §3).
-- The REFERENCES clause is documentation here: this backend runs with
-- foreign_keys OFF, and retention step 5e is what removes rows.
CREATE TABLE IF NOT EXISTS llm_exchanges (
    id                TEXT PRIMARY KEY,
    execution_id      TEXT NOT NULL REFERENCES executions(id) ON DELETE CASCADE,
    step_id           TEXT NOT NULL,
    iteration         INTEGER,
    seq               INTEGER NOT NULL,
    request_hash      TEXT NOT NULL,
    request_json      TEXT NOT NULL,
    response_json     TEXT NOT NULL,
    model             TEXT NOT NULL DEFAULT '',
    prompt_tokens     INTEGER NOT NULL DEFAULT 0,
    completion_tokens INTEGER NOT NULL DEFAULT 0,
    duration_ms       INTEGER NOT NULL DEFAULT 0,
    redactions        INTEGER NOT NULL DEFAULT 0,
    recorded_at       TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_llm_exchanges_exec_step ON llm_exchanges (execution_id, step_id, seq);

-- Migration 269 parity (GitHub #996): one row per failed model call of an
-- execution, code and step only. Retention step 5f deletes orphans.
CREATE TABLE IF NOT EXISTS llm_call_failures (
    id           TEXT PRIMARY KEY,
    execution_id TEXT NOT NULL REFERENCES executions(id) ON DELETE CASCADE,
    step_id      TEXT NOT NULL DEFAULT '',
    error_code   TEXT NOT NULL,
    recorded_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_llm_call_failures_exec ON llm_call_failures (execution_id);
CREATE INDEX IF NOT EXISTS idx_step_outcomes_project_time ON execution_step_outcomes(project_id, recorded_at DESC);
CREATE INDEX IF NOT EXISTS idx_step_outcomes_pending
  ON execution_step_outcomes(execution_id, step_id) WHERE outcome = 'pending_validation';
CREATE INDEX IF NOT EXISTS idx_step_outcomes_task_taint
  ON execution_step_outcomes(task_id) WHERE untrusted_content_used = 1;

-- ============================================================
-- knowledge_entities — round 3 (memory/KG)
-- ============================================================
CREATE TABLE IF NOT EXISTS knowledge_entities (
    id                TEXT PRIMARY KEY,
    project_id        TEXT NOT NULL,
    type              TEXT NOT NULL,
    canonical_name    TEXT NOT NULL,
    aliases           BLOB,
    description       TEXT NOT NULL DEFAULT '',
    properties        BLOB,
    embedding         BLOB,
    extracted_by      TEXT NOT NULL DEFAULT '',
    resolved_by       TEXT NOT NULL DEFAULT '',
    confidence        REAL NOT NULL DEFAULT 0,
    lifecycle_state   TEXT NOT NULL DEFAULT 'pending',
    validation_status TEXT NOT NULL DEFAULT 'pending',
    epoch_id          TEXT,
    expires_at        TEXT,
    supersedes_id     TEXT,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL,
    UNIQUE (project_id, type, canonical_name)
);
CREATE INDEX IF NOT EXISTS idx_kg_entities_project_type ON knowledge_entities(project_id, type);

-- ============================================================
-- knowledge_edges — round 3 (memory/KG)
-- ============================================================
CREATE TABLE IF NOT EXISTS knowledge_edges (
    id              TEXT PRIMARY KEY,
    project_id      TEXT NOT NULL,
    from_entity     TEXT NOT NULL,
    to_entity       TEXT NOT NULL,
    predicate       TEXT NOT NULL,
    properties      BLOB,
    source_chunks   TEXT NOT NULL DEFAULT '[]',
    extracted_by    TEXT NOT NULL DEFAULT '',
    confidence      REAL NOT NULL DEFAULT 0,
    faithfulness    REAL,
    lifecycle_state TEXT NOT NULL DEFAULT 'pending',
    epoch_id        TEXT,
    created_at      TEXT NOT NULL,
    UNIQUE (project_id, from_entity, predicate, to_entity),
    -- No self-loops: a relationship from an entity to itself is
    -- meaningless and pollutes graph walks (mirrors postgres migration
    -- 98's knowledge_edges_no_self_loop CHECK).
    CHECK (from_entity <> to_entity)
);
CREATE INDEX IF NOT EXISTS idx_kg_edges_from ON knowledge_edges(from_entity);
CREATE INDEX IF NOT EXISTS idx_kg_edges_to   ON knowledge_edges(to_entity);
-- from/to entities must belong to the edge's project (write-time
-- enforcement; mirrors postgres migration 98's same-project trigger).
CREATE TRIGGER IF NOT EXISTS knowledge_edges_same_project_ins
BEFORE INSERT ON knowledge_edges
WHEN EXISTS (SELECT 1 FROM knowledge_entities WHERE id = NEW.from_entity AND project_id <> NEW.project_id)
   OR EXISTS (SELECT 1 FROM knowledge_entities WHERE id = NEW.to_entity AND project_id <> NEW.project_id)
BEGIN
    SELECT RAISE(ABORT, 'knowledge_edges: from/to entity must belong to edge project');
END;
CREATE TRIGGER IF NOT EXISTS knowledge_edges_same_project_upd
BEFORE UPDATE ON knowledge_edges
WHEN EXISTS (SELECT 1 FROM knowledge_entities WHERE id = NEW.from_entity AND project_id <> NEW.project_id)
   OR EXISTS (SELECT 1 FROM knowledge_entities WHERE id = NEW.to_entity AND project_id <> NEW.project_id)
BEGIN
    SELECT RAISE(ABORT, 'knowledge_edges: from/to entity must belong to edge project');
END;

-- ============================================================
-- entity_mentions — round 3 (memory/KG)
-- ============================================================
CREATE TABLE IF NOT EXISTS entity_mentions (
    chunk_id   TEXT NOT NULL,
    entity_id  TEXT NOT NULL,
    char_start INTEGER NOT NULL,
    char_end   INTEGER,
    surface    TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (chunk_id, entity_id, char_start)
);
CREATE INDEX IF NOT EXISTS idx_entity_mentions_entity ON entity_mentions(entity_id);

-- ============================================================
-- GDPR Art 18 restriction (postgres migrations 141 + 224; design
-- 2026-07-29-gdpr-data-subject-rights-design.md §4.16.6). [Stale 2026-10-13:
-- SQLite now has the subject writer and the whole store, below — §4.19,
-- GitHub #355.] The SQLite driver has no subject-axis WRITER; these two
-- tables exist so the ONE shared
-- restriction predicate (persistence.ChunkNotRestrictedSQL) runs identically
-- on both drivers in every chunk read that both drivers serve
-- (graph-extraction FetchUnextracted). Empty unless something links a
-- subject; then the predicate withholds exactly what it does on Postgres.
-- ============================================================
CREATE TABLE IF NOT EXISTS data_subject_links (
    subject_id  TEXT NOT NULL,
    table_name  TEXT NOT NULL,
    row_id      TEXT NOT NULL,
    project_id  TEXT,
    source      TEXT NOT NULL,
    confidence  TEXT NOT NULL,
    exclusivity TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    PRIMARY KEY (subject_id, table_name, row_id)
);
CREATE INDEX IF NOT EXISTS idx_ds_links_row ON data_subject_links(table_name, row_id);

CREATE TABLE IF NOT EXISTS data_subject_restrictions (
    id                  TEXT PRIMARY KEY,
    subject_id          TEXT NOT NULL,
    request_id          TEXT NOT NULL,
    ground              TEXT NOT NULL
        CHECK (ground IN ('art18_1_a','art18_1_b','art18_1_c','art18_1_d')),
    restricted_by       TEXT NOT NULL,
    restricted_at       TEXT NOT NULL,
    lifted_at           TEXT,
    lifted_by           TEXT,
    lift_reason         TEXT,
    lift_request_id     TEXT,
    subject_informed_at TEXT,
    CHECK (lifted_at IS NULL OR (lifted_by IS NOT NULL AND lift_reason IS NOT NULL
                                 AND subject_informed_at IS NOT NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_ds_restrictions_one_active
    ON data_subject_restrictions(subject_id) WHERE lifted_at IS NULL;

-- ============================================================
-- The rest of the GDPR subject store and the rights ledger (postgres
-- migrations 141, 142, 144, 145; GitHub #355, design
-- 2026-07-29-gdpr-data-subject-rights-design.md §4.19). Column-for-column with
-- Postgres, timestamps as TEXT in the fixed-width form. No foreign keys: the
-- DSN runs foreign_keys(OFF), so the cascade from a subject to its identifiers
-- and links, the retention of a subject the ledger names, and the refusal of a
-- child naming an unknown parent are stated by subjectstore.Repository, the one
-- implementation both drivers run.
-- ============================================================
CREATE TABLE IF NOT EXISTS data_subjects (
    id                TEXT PRIMARY KEY,
    display_name      TEXT NOT NULL,
    request_state     TEXT,
    request_opened_at TEXT,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_data_subjects_open_request
    ON data_subjects(request_opened_at) WHERE request_state IS NOT NULL;

CREATE TABLE IF NOT EXISTS data_subject_identifiers (
    subject_id TEXT NOT NULL,
    kind       TEXT NOT NULL,
    value      TEXT NOT NULL,
    source     TEXT NOT NULL,
    confidence TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (subject_id, kind, value)
);
CREATE INDEX IF NOT EXISTS idx_ds_identifiers_lookup ON data_subject_identifiers(kind, value);

CREATE TABLE IF NOT EXISTS data_subject_requests (
    id              TEXT PRIMARY KEY,
    subject_id      TEXT NOT NULL,
    kind            TEXT NOT NULL,
    state           TEXT NOT NULL,
    opened_at       TEXT NOT NULL,
    verified_by     TEXT,
    verified_how    TEXT,
    verified_at     TEXT,
    extended        INTEGER NOT NULL DEFAULT 0,
    extended_reason TEXT,
    report_hash     TEXT,
    refused_reason  TEXT,
    updated_at      TEXT NOT NULL,
    erasure_ground  TEXT,
    report_json     TEXT,
    extension_notified_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_ds_requests_live
    ON data_subject_requests(opened_at) WHERE state IN ('open', 'verified');
CREATE INDEX IF NOT EXISTS idx_ds_requests_subject ON data_subject_requests(subject_id);

-- ============================================================
-- security_incidents — the GDPR Art 33/34 breach ledger (postgres migration
-- 143; GitHub #475). Column for column with Postgres; no CHECK, because
-- Postgres has none (state and the risk answers are validated in
-- internal/incident). created_at/updated_at carry no default: the repository
-- binds both in the fixed-width sqliteTime form.
-- see LLD § https://docs.vornik.io §4.21
-- ============================================================
CREATE TABLE IF NOT EXISTS security_incidents (
    id                    TEXT PRIMARY KEY,
    state                 TEXT NOT NULL,
    occurred_at           TEXT,
    became_aware_at       TEXT NOT NULL,
    facts                 TEXT NOT NULL DEFAULT '',
    effects               TEXT NOT NULL DEFAULT '',
    remedial              TEXT NOT NULL DEFAULT '',
    authority_risk        TEXT NOT NULL DEFAULT '',
    authority_risk_reason TEXT NOT NULL DEFAULT '',
    notified_authority_at TEXT,
    authority_reference   TEXT NOT NULL DEFAULT '',
    subject_risk          TEXT NOT NULL DEFAULT '',
    subject_risk_reason   TEXT NOT NULL DEFAULT '',
    notified_subjects_at  TEXT,
    subject_exemption     TEXT NOT NULL DEFAULT '',
    assessed_by           TEXT NOT NULL DEFAULT '',
    closed_at             TEXT,
    created_at            TEXT NOT NULL,
    updated_at            TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_incidents_live
    ON security_incidents(became_aware_at) WHERE state IN ('detected', 'assessed');

-- ============================================================
-- memory_policy_evaluations — the memory firewall's evaluation audit
-- (postgres migrations 80 + 102; GitHub #355). Until 2026-10-13 the SQLite
-- repository was a stub that discarded every row.
-- ============================================================
CREATE TABLE IF NOT EXISTS memory_policy_evaluations (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL,
    tenant_id        TEXT,
    chunk_id         TEXT NOT NULL,
    request_role     TEXT,
    request_purpose  TEXT,
    request_operator TEXT,
    trace_id         TEXT,
    decision         TEXT NOT NULL,
    policy_digest    TEXT,
    reason_detail    TEXT,
    evaluated_at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_policy_eval_project_recent
    ON memory_policy_evaluations(project_id, evaluated_at DESC);
CREATE INDEX IF NOT EXISTS idx_policy_eval_decision_recent
    ON memory_policy_evaluations(decision, evaluated_at DESC) WHERE decision <> 'allow';
CREATE INDEX IF NOT EXISTS idx_policy_eval_trace
    ON memory_policy_evaluations(trace_id) WHERE trace_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_policy_eval_evaluated_at_allow
    ON memory_policy_evaluations(evaluated_at) WHERE decision = 'allow';
CREATE INDEX IF NOT EXISTS idx_policy_eval_chunk
    ON memory_policy_evaluations(chunk_id, evaluated_at DESC);

-- ============================================================
-- project_memory_chunks — needed by ChunkGraphExtractionRepository
-- + the round-1 MemoryRetrievalAudit gap. Slim schema (real
-- daemon uses pgvector + full-text indexes; for tests we just
-- need rows the worker can drain).
-- ============================================================
CREATE TABLE IF NOT EXISTS project_memory_chunks (
    id                                 TEXT PRIMARY KEY,
    project_id                         TEXT NOT NULL,
    content                            TEXT NOT NULL DEFAULT '',
    -- Postgres parity (GitHub #355): the Art 15 collector reads it. Nullable;
    -- NULL reads as empty through the collector's COALESCE.
    content_title                      TEXT,
    content_hash                       TEXT,
    -- Migration 150 parity: the embedding_cache key the embed actually used
    -- (hash of the CONTEXTUALISED input, not of content). Recorded so erasure
    -- need not recompute the prefix — see memory.EmbedInputHash.
    embed_input_hash                   TEXT,
    needs_graph_extraction             INTEGER NOT NULL DEFAULT 0,
    -- Migration 153 parity: consecutive-failure counter bounding extraction
    -- retries, and the reason the last attempt failed. Without the bound,
    -- treating a truncated completion as the error it is would re-attempt the
    -- same chunks every tick at a full token budget.
    graph_extraction_attempts          INTEGER NOT NULL DEFAULT 0,
    graph_extraction_error             TEXT NOT NULL DEFAULT '',
    graph_transient_failures           INTEGER NOT NULL DEFAULT 0,
    derived_from_extracted_document_id TEXT,
    derived_from_section_id            TEXT,
    created_at                         TEXT NOT NULL,
    -- event_time is when the chunk's CONTENT pertains to, as distinct from
    -- created_at, which is when we wrote it. NULL = unknown, and the read
    -- path falls back via COALESCE(event_time, created_at) so a chunk stored
    -- without one behaves exactly as it did before the column existed.
    -- Mirrors postgres migration 157; see
    -- 2026-08-10-memory-benchmark-harness-design.md §4.1. Carried here for
    -- column-shape parity: UpsertChunks writes this column unconditionally,
    -- so omitting it would break every sqlite-backed insert.
    event_time                         TEXT,
    -- repo_scope partitions deposits within a single project so the
    -- operator's many repos don't pollute each other's RAG. NULL =
    -- uncategorized; "*" = cross-cutting; any other string = repo
    -- token. See migration 75.
    repo_scope                         TEXT,
    -- Rollback x supersession provenance (postgres migration 89; see
    -- memory-rollback-supersession-design.md). Carried here so the
    -- sqlite CorpusEpochRepository's rollback restore pass runs
    -- against the same column shape.
    validation_status                  TEXT NOT NULL DEFAULT 'unverified',
    -- Migration 23 parity (GitHub #349): the chunk lifecycle. Nothing on this
    -- driver writes another value, which is exactly the Postgres state of a
    -- never-transitioned chunk. Carried because graph.SQLChunkLookup runs on
    -- both drivers and filters lifecycle_state = 'published'; without it every
    -- graph ChunksMentioning errored here. Also in sqliteAdditiveColumns.
    lifecycle_state                    TEXT NOT NULL DEFAULT 'published'
        CHECK (lifecycle_state IN ('raw','staged','validated','published','quarantined','superseded')),
    -- Migration 218 parity: who refuted the row (mirror_forget,
    -- forget_command, chat_forget, memory_correct); NULL = not recorded.
    refute_route                       TEXT,
    superseded_in_epoch                TEXT,
    pre_supersede_status               TEXT,
    -- Recurring-series membership: the feed slug a digest belongs to, so
    -- "a newer one of these exists" is answerable at query time. NULL =
    -- not part of a series, which is what every pre-existing row is.
    -- Mirrors postgres migration 190; see
    -- 2026-09-16-retrieval-recency-design.md §6. Carried here because the
    -- recency re-rank's EXISTS runs on BOTH drivers and a column the
    -- sqlite lane lacks is a query that only fails in the pgvector lane.
    -- NOTE: also registered in sqliteAdditiveColumns — the index below
    -- references it, so on an existing database the column must land
    -- before schemaSQL runs or CREATE INDEX fails and the daemon will not
    -- start at all.
    series_key                         TEXT,
    -- MEMBER IDENTITY for the recency re-rank's series predicate, which
    -- compares COALESCE(artifact_id, source_name) rather than chunk ids.
    -- Carried here for the same reason series_key is, and the reason is not
    -- hypothetical: a series member is an ARTIFACT, and one ingest emits many
    -- chunks whose created_at differ by microseconds, so a predicate that
    -- cannot name the artifact supersedes the current digest with its own
    -- siblings (production, 2026-09-16). Without these two columns the
    -- cross-driver suite that pins that bug has no sqlite half, and a
    -- sqlite-only half is the shape of failure the pgvector lane exists to
    -- catch. Both nullable: artifact_id is NULL on rows that predate the
    -- column, which is exactly what the COALESCE covers.
    source_name                        TEXT,
    artifact_id                        TEXT,
    -- The chunk's TTL expiry, and the recency curve's ONLY half-life input:
    -- the half-life is expires_at - created_at, read per row. NULL means no
    -- TTL, which means NO DECAY — the property that keeps 51.5% of the store
    -- (specs, rulings, designs) un-demoted. Carried here so the shared suite
    -- reads that NULL back through a real driver instead of trusting a
    -- fixture: "absent TTL" and "zero time" are the same bits to a careless
    -- scanner, and they mean opposite things to the curve.
    expires_at                         TEXT,
    -- Postgres parity (design 22, amendment #482): the producer, the
    -- validator and the task, read by the verification repository. Also in
    -- sqliteAdditiveColumns.
    producer_role                      TEXT,
    validator_role                     TEXT,
    task_id                            TEXT,
    -- Postgres parity (migration 23; design 22, amendment 2026-11-15, GitHub
    -- #550): the demote caps it and the restore puts it back. Same default
    -- as Postgres. Also in sqliteAdditiveColumns.
    confidence                         REAL NOT NULL DEFAULT 0.5,
    -- A recorded supersession epoch only makes sense on a superseded
    -- chunk (the restore pass keys on both). The reverse is NOT an
    -- invariant: a chunk superseded with no tracked epoch (empty epochID,
    -- or pre-migration history) is legitimately status='superseded' with
    -- a NULL epoch. Mirrors postgres migration 100.
    CHECK (superseded_in_epoch IS NULL OR validation_status = 'superseded')
);
CREATE INDEX IF NOT EXISTS idx_chunks_project_needs ON project_memory_chunks(project_id, needs_graph_extraction);

-- Postgres migration 234 (design 22, amendment #482): provenance records and
-- the audited, recoverable changes of chunk verification state.
CREATE TABLE IF NOT EXISTS memory_chunk_provenance (
    project_id       TEXT NOT NULL,
    artifact_id      TEXT NOT NULL,
    repo_scope       TEXT NOT NULL DEFAULT '',
    document_path    TEXT NOT NULL DEFAULT '',
    commit_sha       TEXT NOT NULL DEFAULT '',
    content_blob_sha TEXT NOT NULL DEFAULT '',
    origin_blob_sha  TEXT NOT NULL DEFAULT '',
    state            TEXT NOT NULL CHECK (state IN ('verified','stale','unverified')),
    reason           TEXT NOT NULL DEFAULT '',
    checked_at       TEXT NOT NULL,
    verified_at      TEXT,
    created_at       TEXT NOT NULL,
    PRIMARY KEY (project_id, artifact_id),
    CHECK (state <> 'verified' OR (
        reason = '' AND verified_at IS NOT NULL AND commit_sha <> ''
        AND content_blob_sha <> '' AND content_blob_sha = origin_blob_sha))
);
` + memoryVerificationEventsTableSQL + `;
CREATE INDEX IF NOT EXISTS idx_memory_verification_events_project
    ON memory_verification_events (project_id, created_at DESC);
CREATE TABLE IF NOT EXISTS memory_verification_backup (
    event_id             TEXT NOT NULL REFERENCES memory_verification_events(id) ON DELETE CASCADE,
    chunk_id             TEXT NOT NULL,
    project_id           TEXT NOT NULL,
    prior_status         TEXT NOT NULL,
    prior_validator_role TEXT,
    new_status           TEXT NOT NULL,
    new_validator_role   TEXT,
    -- Migration 253 parity (GitHub #550): set by a demote; NULL means the
    -- event recorded no confidence. Also in sqliteAdditiveColumns.
    prior_confidence     REAL,
    new_confidence       REAL,
    PRIMARY KEY (event_id, chunk_id)
);
CREATE INDEX IF NOT EXISTS idx_memory_verification_backup_project
    ON memory_verification_backup (project_id);
CREATE INDEX IF NOT EXISTS idx_chunks_project_time ON project_memory_chunks(project_id, created_at);
-- Migration 200: SupersedeDocument filters one document's chunks by
-- (project, scope, source_name).
CREATE INDEX IF NOT EXISTS idx_memory_chunks_document ON project_memory_chunks(project_id, repo_scope, source_name);
CREATE INDEX IF NOT EXISTS idx_chunks_project_scope ON project_memory_chunks(project_id, repo_scope, created_at DESC);
-- Partial, and carrying id as its last key, because the recency re-rank's
-- EXISTS compares the row-value tuple (created_at, id) so that two members
-- ingested in the same second still order deterministically. Postgres
-- migration 190 creates the identical shape; keeping them byte-comparable is
-- what makes the EXPLAIN assertions on the two drivers mean the same thing.
CREATE INDEX IF NOT EXISTS idx_memory_chunks_series
    ON project_memory_chunks(project_id, series_key, created_at DESC, id DESC)
    WHERE series_key IS NOT NULL;

-- ============================================================
-- extracted_documents — Phase 0 of document-extraction pipeline.
-- See https://docs.vornik.io §5.
-- Test-fidelity slim schema (production runs on PostgreSQL with
-- richer JSONB + index types).
-- ============================================================
CREATE TABLE IF NOT EXISTS extracted_documents (
    id                     TEXT PRIMARY KEY,
    project_id             TEXT NOT NULL,
    source_artifact_id     TEXT NOT NULL,
    extractor_name         TEXT NOT NULL,
    extractor_version      TEXT NOT NULL,
    mime_type              TEXT NOT NULL,
    storage_path           TEXT NOT NULL,
    metadata_blob          TEXT NOT NULL DEFAULT '{}',
    outline_blob           TEXT NOT NULL DEFAULT '[]',
    section_count          INTEGER NOT NULL DEFAULT 0,
    total_text_bytes       INTEGER NOT NULL DEFAULT 0,
    extraction_duration_ms INTEGER,
    status                 TEXT NOT NULL DEFAULT 'OK',
    extracted_at           TEXT NOT NULL,
    UNIQUE (source_artifact_id, extractor_name, extractor_version)
);
CREATE INDEX IF NOT EXISTS idx_extdoc_project ON extracted_documents(project_id, extracted_at);
CREATE INDEX IF NOT EXISTS idx_extdoc_source ON extracted_documents(source_artifact_id);

-- ============================================================
-- corpus_epochs — round 3 (memory/KG)
-- ============================================================
CREATE TABLE IF NOT EXISTS corpus_epochs (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL,
    ingest_execution_id TEXT,
    created_at          TEXT NOT NULL,
    closed_at           TEXT,
    chunks_admitted     INTEGER NOT NULL DEFAULT 0,
    chunks_quarantined  INTEGER NOT NULL DEFAULT 0,
    chunks_verified     INTEGER NOT NULL DEFAULT 0,
    chunks_refuted      INTEGER NOT NULL DEFAULT 0,
    chunks_superseded   INTEGER NOT NULL DEFAULT 0,
    notes               TEXT,
    -- Explicit-deactivation tombstone (migration 89): rollback's
    -- re-activation pass skips tombstoned epochs; Activate clears.
    deactivated_at      TEXT,
    deactivated_by      TEXT
);
CREATE INDEX IF NOT EXISTS idx_epochs_project_created ON corpus_epochs(project_id, created_at DESC);

CREATE TABLE IF NOT EXISTS corpus_epochs_active (
    project_id    TEXT NOT NULL,
    epoch_id      TEXT NOT NULL,
    activated_at  TEXT NOT NULL,
    activated_by  TEXT NOT NULL DEFAULT 'system',
    reason        TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, epoch_id)
);

CREATE TABLE IF NOT EXISTS corpus_rollbacks (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL,
    from_epoch_id TEXT,
    to_epoch_id   TEXT,
    triggered_by TEXT NOT NULL DEFAULT '',
    reason       TEXT,
    applied_at   TEXT NOT NULL,
    -- Restore-pass audit counter (migration 89).
    chunks_restored INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_rollbacks_project_time ON corpus_rollbacks(project_id, applied_at DESC);

-- ============================================================
-- memory_quarantine — round 3 (memory/KG)
-- ============================================================
CREATE TABLE IF NOT EXISTS memory_quarantine (
    id                   TEXT PRIMARY KEY,
    project_id           TEXT NOT NULL,
    source_artifact_id   TEXT NOT NULL,
    producer_role        TEXT,
    ingest_execution_id  TEXT,
    content              TEXT NOT NULL DEFAULT '',
    content_hash         TEXT NOT NULL DEFAULT '',
    proposed_class       TEXT,
    failed_gate          TEXT NOT NULL,
    failure_detail       TEXT,
    quarantined_at       TEXT NOT NULL,
    released_at          TEXT,
    released_chunk_id    TEXT,
    dropped_at           TEXT,
    repo_scope           TEXT
);
CREATE INDEX IF NOT EXISTS idx_quarantine_project_time ON memory_quarantine(project_id, quarantined_at DESC);
CREATE INDEX IF NOT EXISTS idx_quarantine_project_gate ON memory_quarantine(project_id, failed_gate);
CREATE INDEX IF NOT EXISTS idx_quarantine_project_scope ON memory_quarantine(project_id, repo_scope, quarantined_at DESC);
-- #639: the repository mirror's per-version lookup (ExistsForArtifact).
CREATE INDEX IF NOT EXISTS idx_quarantine_project_artifact ON memory_quarantine(project_id, source_artifact_id) WHERE released_at IS NULL;

-- ============================================================
-- project_ingest_queue — round 3 (memory/KG)
-- ============================================================
CREATE TABLE IF NOT EXISTS project_ingest_queue (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL,
    source_artifact_id  TEXT NOT NULL,
    producer_role       TEXT NOT NULL DEFAULT '',
    ingest_execution_id TEXT,
    priority            INTEGER NOT NULL DEFAULT 0,
    proposed_class      TEXT,
    proposed_confidence REAL NOT NULL DEFAULT 0,
    state               TEXT NOT NULL DEFAULT 'queued',
    attempts            INTEGER NOT NULL DEFAULT 0,
    enqueued_at         TEXT NOT NULL,
    started_at          TEXT,
    finished_at         TEXT,
    last_error          TEXT,
    repo_scope          TEXT,
    document_path       TEXT  -- migration 200: the file's path in its repository, for a document ingest; NULL = not one
);
CREATE INDEX IF NOT EXISTS idx_ingest_project_state ON project_ingest_queue(project_id, state);
CREATE INDEX IF NOT EXISTS idx_ingest_state_started ON project_ingest_queue(state, started_at);
-- At most one ACTIVE (queued|processing) row per (project, artifact) so a
-- replayed / re-processed enqueue can't double-ingest the same content.
-- Mirrors postgres migration 97; Enqueue uses ON CONFLICT DO NOTHING.
CREATE UNIQUE INDEX IF NOT EXISTS uq_ingest_queue_active
    ON project_ingest_queue(project_id, source_artifact_id)
    WHERE state IN ('queued','processing');

-- ============================================================
-- admin_audit — admin-ui-design.md §3.3
--
-- Operator-action audit log. SQLite parity for the migration
-- v37 postgres table. ip is TEXT here (no INET type in SQLite);
-- before_state / after_state are TEXT carrying serialised JSON.
-- ============================================================
CREATE TABLE IF NOT EXISTS admin_audit (
    id           TEXT PRIMARY KEY,
    ts           TEXT NOT NULL,
    principal    TEXT NOT NULL,
    source       TEXT NOT NULL,
    action       TEXT NOT NULL,
    target       TEXT NOT NULL DEFAULT '',
    before_state TEXT,
    after_state  TEXT,
    ip           TEXT NOT NULL DEFAULT '',
    user_agent   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_admin_audit_ts          ON admin_audit(ts DESC);
CREATE INDEX IF NOT EXISTS idx_admin_audit_action_ts   ON admin_audit(action, ts DESC);
CREATE INDEX IF NOT EXISTS idx_admin_audit_principal_ts ON admin_audit(principal, ts DESC);
CREATE INDEX IF NOT EXISTS idx_admin_audit_target      ON admin_audit(target) WHERE target <> '';

-- ============================================================
-- secret_redaction_audit — migration v126 parity
--
-- Secret-leak Phase 3: one row per (checkpoint, finding_type)
-- redaction event, powering the task-detail badge and the
-- vornikctl secrets scan-history CLI. task_id/execution_id are
-- nullable (webhook/backlog/memory sinks have no task). source is
-- live or scan.
-- ============================================================
CREATE TABLE IF NOT EXISTS secret_redaction_audit (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL,
    task_id      TEXT,
    execution_id TEXT,
    checkpoint   TEXT NOT NULL,
    finding_type TEXT NOT NULL,
    count        INTEGER NOT NULL,
    source       TEXT NOT NULL,
    created_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_secret_redaction_audit_task    ON secret_redaction_audit(task_id);
CREATE INDEX IF NOT EXISTS idx_secret_redaction_audit_project ON secret_redaction_audit(project_id, checkpoint, created_at);

-- ============================================================
-- task_credentials — migration v127 parity
--
-- Operator-facing access credentials (e.g. a published page's viewing
-- password) captured from a trusted tool's structured output so they
-- can be surfaced code-formatted + copyable instead of redacted.
-- UNIQUE(task_id, execution_id, tool, artifact_url) backs the capture
-- upsert; artifact_url is NOT NULL DEFAULT '' so "no URL" is a single
-- key. created_at is TEXT (RFC3339, stamped by the repo).
-- ============================================================
CREATE TABLE IF NOT EXISTS task_credentials (
    id           TEXT PRIMARY KEY,
    task_id      TEXT NOT NULL,
    execution_id TEXT NOT NULL,
    tool         TEXT NOT NULL,
    label        TEXT NOT NULL,
    value        TEXT NOT NULL,
    artifact_url TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    key_version  INTEGER NOT NULL DEFAULT 0, -- migration 242 (#578 B4)
    UNIQUE (task_id, execution_id, tool, artifact_url)
);
CREATE INDEX IF NOT EXISTS idx_task_credentials_task ON task_credentials(task_id);

-- ============================================================
-- chat_audit_log + chat_system_prompts — migration v39 parity
--
-- Per-turn dispatcher activity. One row per inbound user message
-- processed through the LLM tool loop. system_prompt_hash points
-- at the content-addressed prompts table so the body is stored
-- once per distinct hash.
-- ============================================================
CREATE TABLE IF NOT EXISTS chat_system_prompts (
    hash TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    created_at TEXT NOT NULL
);

-- EU AI Act Art 50(1) disclosure record. Mirrors postgres migration 139;
-- TIMESTAMPTZ drops to TEXT (RFC3339Nano via sqliteTime), which keeps
-- BETWEEN comparisons correct because every value is UTC in one format.
--
-- Real table, not a stub: this is the Art 99 evidence trail, and a
-- single-node deployment must be able to prove it disclosed.
CREATE TABLE IF NOT EXISTS channel_disclosure_log (
    channel    TEXT NOT NULL,
    session_id TEXT NOT NULL,
    served_at  TEXT NOT NULL,
    text_hash  TEXT NOT NULL,
    PRIMARY KEY (channel, session_id)
);

CREATE INDEX IF NOT EXISTS idx_channel_disclosure_served_at
    ON channel_disclosure_log (served_at);

-- EU AI Act Art 50(2) marks and the keys that signed them. Mirrors postgres
-- migration 243 (GitHub #117). Evidence tables: never pruned.
CREATE TABLE IF NOT EXISTS ai_output_marks (
    content_sha256 TEXT PRIMARY KEY,
    surface        TEXT NOT NULL,
    mark           TEXT NOT NULL,
    task_id        TEXT,
    issued_at      TEXT NOT NULL
);

-- The rule engine's shadow record (GitHub #598). Mirrors postgres migration
-- 246. Measurement only.
CREATE TABLE IF NOT EXISTS trading_shadow_decisions (
    execution_id  TEXT NOT NULL,
    symbol        TEXT NOT NULL,
    intent        TEXT NOT NULL,
    project_id    TEXT NOT NULL,
    observed_at   TEXT NOT NULL,
    engine_status TEXT NOT NULL,
    engine_gate   TEXT NOT NULL,
    model_status  TEXT NOT NULL DEFAULT '',
    model_gate    TEXT NOT NULL DEFAULT '',
    agree         INTEGER NOT NULL,
    PRIMARY KEY (execution_id, symbol, intent)
);

CREATE INDEX IF NOT EXISTS idx_trading_shadow_project_observed
    ON trading_shadow_decisions (project_id, observed_at);

-- Approver devices' Web Push subscriptions, one per device. Mirrors postgres
-- migration 249 (GitHub #163).
CREATE TABLE IF NOT EXISTS approver_push_subscriptions (
    device_id    TEXT PRIMARY KEY REFERENCES approver_devices (id) ON DELETE CASCADE,
    endpoint     TEXT NOT NULL,
    p256dh       TEXT NOT NULL,
    auth         TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    last_sent_at TEXT,
    last_status  TEXT NOT NULL DEFAULT ''
);

-- The companion hints' follow windows and each key's last contact. Mirrors
-- postgres migration 248 (GitHub #634 slice 2).
CREATE TABLE IF NOT EXISTS companion_hint_windows (
    project_id     TEXT NOT NULL,
    hint_id        TEXT NOT NULL,
    "window"       TEXT NOT NULL DEFAULT '',
    backoff_until  TEXT,
    fired_total    INTEGER NOT NULL DEFAULT 0,
    followed_total INTEGER NOT NULL DEFAULT 0,
    rev            INTEGER NOT NULL,
    updated_at     TEXT NOT NULL,
    PRIMARY KEY (project_id, hint_id)
);
CREATE TABLE IF NOT EXISTS companion_hint_clients (
    key_id         TEXT PRIMARY KEY,
    project_id     TEXT NOT NULL,
    last_fetch_at  TEXT,
    last_upload_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_companion_hint_clients_project
    ON companion_hint_clients (project_id);

-- Benchmark closes (SPY), completed sessions. Mirrors postgres migration
-- 245 (GitHub #597). Not project-scoped.
CREATE TABLE IF NOT EXISTS trading_benchmark_closes (
    symbol  TEXT NOT NULL,
    session TEXT NOT NULL,
    close   REAL NOT NULL,
    PRIMARY KEY (symbol, session)
);

-- The trading entry funnel and its forward outcomes. Mirrors postgres
-- migration 244 (GitHub #596). Measurement only.
CREATE TABLE IF NOT EXISTS trading_funnel_candidates (
    execution_id TEXT NOT NULL,
    symbol       TEXT NOT NULL,
    intent       TEXT NOT NULL,
    task_id      TEXT NOT NULL,
    project_id   TEXT NOT NULL,
    step_id      TEXT NOT NULL,
    observed_at  TEXT NOT NULL,
    status       TEXT NOT NULL,
    gate         TEXT NOT NULL,
    gate_raw     TEXT NOT NULL,
    reason       TEXT NOT NULL DEFAULT '',
    inputs       TEXT,
    ref_close    REAL,
    ref_atr      REAL,
    ret_1 REAL, ret_3 REAL, ret_5 REAL,
    mfe_1 REAL, mfe_3 REAL, mfe_5 REAL,
    mae_1 REAL, mae_3 REAL, mae_5 REAL,
    PRIMARY KEY (execution_id, symbol, intent)
);

CREATE INDEX IF NOT EXISTS idx_trading_funnel_project_observed
    ON trading_funnel_candidates (project_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_trading_funnel_project_symbol
    ON trading_funnel_candidates (project_id, symbol);

CREATE TABLE IF NOT EXISTS ai_mark_keys (
    kid           TEXT PRIMARY KEY,
    public_key    BLOB NOT NULL,
    first_used_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS forge_pr_review_state (
    project_id             TEXT    NOT NULL,
    repo                   TEXT    NOT NULL,
    number                 INTEGER NOT NULL,
    task_id                TEXT    NOT NULL DEFAULT '',
    pending_head_sha       TEXT    NOT NULL DEFAULT '',
    reviewing_head_sha     TEXT    NOT NULL DEFAULT '',
    last_reviewed_head_sha TEXT    NOT NULL DEFAULT '',
    last_reviewed_at       TEXT,
    auto_review_paused     INTEGER NOT NULL DEFAULT 0,
    updated_at             TEXT    NOT NULL,
    PRIMARY KEY (project_id, repo, number)
);

-- The first-seen ledger behind project_created telemetry (migration 174). CE
-- defaults to SQLite, and the counter it fixes under-reports adoption exactly
-- where CE deployments live, so parity here is the point rather than a formality.
CREATE TABLE IF NOT EXISTS project_first_seen (
    project_id    TEXT PRIMARY KEY,
    first_seen_at TEXT NOT NULL,
    source        TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS chat_audit_log (
    id                  TEXT PRIMARY KEY,
    ts                  TEXT NOT NULL,
    chat_id             TEXT NOT NULL DEFAULT '',
    user_id             TEXT NOT NULL DEFAULT '',
    project_id          TEXT NOT NULL DEFAULT '',
    role_used           TEXT NOT NULL DEFAULT '',
    model               TEXT NOT NULL DEFAULT '',
    recipient           TEXT NOT NULL DEFAULT '', -- migration 267 parity (#473)
    system_prompt_hash  TEXT NOT NULL DEFAULT '',
    user_message        TEXT NOT NULL DEFAULT '',
    tool_calls_json     TEXT NOT NULL DEFAULT '[]',
    response            TEXT NOT NULL DEFAULT '',
    iterations          INTEGER NOT NULL DEFAULT 0,
    duration_ms         INTEGER NOT NULL DEFAULT 0,
    cost_usd            REAL NOT NULL DEFAULT 0,
    hallucination_signals_json TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_chat_audit_ts         ON chat_audit_log(ts DESC);
CREATE INDEX IF NOT EXISTS idx_chat_audit_chat_ts    ON chat_audit_log(chat_id, ts DESC) WHERE chat_id <> '';
CREATE INDEX IF NOT EXISTS idx_chat_audit_project_ts ON chat_audit_log(project_id, ts DESC) WHERE project_id <> '';

-- ============================================================
-- chat_memory_write_confirmations + chat_memory_write_audit
-- — migration 146 parity (chat memory-write design §5.3).
--
-- The shared-scope confirmation two-step: the pending row is
-- transient and unique per conversation (PK is the safety
-- property — one pending confirmation per (channel, session_id),
-- so a second proposal REPLACES the first and an acknowledgement
-- can only discharge the most recent one). The audit row is
-- append-only evidence, written on grant BEFORE the pending row
-- is deleted, so accountability does not depend on transcript
-- retention.
--
-- TIMESTAMPTZ drops to TEXT (RFC3339Nano via sqliteTime); every
-- value is UTC in one format, so expiry sweeps and BEFORE checks
-- stay correct. BIGSERIAL drops to INTEGER PRIMARY KEY
-- AUTOINCREMENT. acknowledged_at is NULL on the pending row until
-- a human acknowledges; on the audit row it is always populated,
-- because a row is written only on grant.
-- ============================================================
CREATE TABLE IF NOT EXISTS chat_memory_write_confirmations (
    channel             TEXT NOT NULL,
    session_id          TEXT NOT NULL,
    content_fingerprint TEXT NOT NULL,
    scope               TEXT NOT NULL,
    operator_id         TEXT NOT NULL,
    proposed_at         TEXT NOT NULL,
    expires_at          TEXT NOT NULL,
    acknowledged_at     TEXT,
    PRIMARY KEY (channel, session_id)
);

CREATE INDEX IF NOT EXISTS idx_chat_memory_confirm_expiry
    ON chat_memory_write_confirmations (expires_at);
CREATE INDEX IF NOT EXISTS idx_chat_memory_confirm_operator
    ON chat_memory_write_confirmations (operator_id);

CREATE TABLE IF NOT EXISTS chat_memory_write_audit (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    channel             TEXT NOT NULL,
    session_id          TEXT NOT NULL,
    content_fingerprint TEXT NOT NULL,
    scope               TEXT NOT NULL,
    operator_id         TEXT NOT NULL,
    proposed_at         TEXT NOT NULL,
    acknowledged_at     TEXT NOT NULL,
    granted_at          TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_chat_memory_audit_fingerprint
    ON chat_memory_write_audit (content_fingerprint);
CREATE INDEX IF NOT EXISTS idx_chat_memory_audit_granted
    ON chat_memory_write_audit (granted_at);

-- ============================================================
-- project_wizard_sessions (migration 49 — Feature #2)
-- ============================================================
CREATE TABLE IF NOT EXISTS project_wizard_sessions (
    id                   TEXT PRIMARY KEY,
    created_at           TEXT NOT NULL,
    updated_at           TEXT NOT NULL,
    operator_id          TEXT NOT NULL,
    transcript           TEXT NOT NULL DEFAULT '[]',
    current_proposal     TEXT,
    suggested_template   TEXT,
    ready_to_commit      INTEGER NOT NULL DEFAULT 0,
    committed_project_id TEXT,
    committed_at         TEXT,
    cancelled_at         TEXT,
    composition          TEXT, -- migration 112: JSON of the wizard v2 Composition; NULL for v1 sessions
    -- migration 123 (composer tier-3 engine, task 1.1b):
    tier3_turns             INTEGER NOT NULL DEFAULT 0,
    tier3_unlocked          INTEGER NOT NULL DEFAULT 0,
    schedule_confirmed_at   TEXT,
    schedule_confirmed_cron TEXT,
    bundle                  TEXT, -- JSON of the tier-3 ComposedBundle; NULL except on tier-3 turns
    -- migration 124 (composer journaled commit, task 1.2b): stamped when
    -- the staging/journal/rename commit path fails; bundle above is
    -- NEVER cleared on this path (see internal/projectwizard/bundle_commit.go).
    bundle_commit_failed_at TEXT,
    bundle_commit_error     TEXT,
    -- migration 125 (composer tier-3 validation-failure fallback, task 1.3):
    -- consecutive (not accepted-turn) bundle-pipeline failures; reset on a
    -- successful tier-3 composition. See internal/projectwizard/composer_engine.go.
    tier3_consecutive_validation_failures INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_pw_sessions_operator    ON project_wizard_sessions(operator_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_pw_sessions_uncommitted ON project_wizard_sessions(updated_at DESC) WHERE committed_project_id IS NULL;

-- ============================================================
-- installation_onboarding_sessions (migration 111 — setup guide)
-- ============================================================
CREATE TABLE IF NOT EXISTS installation_onboarding_sessions (
    id                   TEXT PRIMARY KEY,
    created_at           TEXT NOT NULL,
    updated_at           TEXT NOT NULL,
    operator_id          TEXT NOT NULL,
    current_step         TEXT NOT NULL,
    selected_use_case    TEXT NOT NULL,
    transcript           TEXT NOT NULL DEFAULT '[]',
    proposed_config      TEXT,
    proposed_project     TEXT,
    validation_results   TEXT,
    committed_project_id TEXT,
    committed_at         TEXT,
    cancelled_at         TEXT
);
CREATE INDEX IF NOT EXISTS idx_onboarding_sessions_operator
    ON installation_onboarding_sessions(operator_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_onboarding_sessions_committed
    ON installation_onboarding_sessions(updated_at DESC) WHERE committed_project_id IS NOT NULL;

-- ============================================================
-- execution_hints (migration 50 — Feature #3; task-scope ext 66)
-- ============================================================
-- 2026-05-26: task_id nullable allows scoping a hint to the whole
-- task (carries across retries). execution_id is also nullable
-- now; the CHECK enforces at least one scope is set.
CREATE TABLE IF NOT EXISTS execution_hints (
    id           TEXT PRIMARY KEY,
    task_id      TEXT,
    execution_id TEXT,
    step_id      TEXT,
    content      TEXT NOT NULL,
    applied_at   TEXT,
    created_at   TEXT NOT NULL,
    created_by   TEXT NOT NULL,
    CHECK (task_id IS NOT NULL OR execution_id IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS idx_execution_hints_pending
    ON execution_hints(execution_id, applied_at) WHERE applied_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_execution_hints_task_pending
    ON execution_hints(task_id, applied_at)
    WHERE applied_at IS NULL AND task_id IS NOT NULL;

-- ============================================================
-- instincts + instinct_evidence + instinct_applications
-- (migrations 85/86 — continuous-learning instinct layer).
--
-- Parity notes vs the Postgres side:
--   - trigger_json JSONB → BLOB (raw JSON bytes, parsed on read).
--   - confidence DOUBLE PRECISION → REAL.
--   - CHECK constraints mirror the models.go status/source/polarity
--     constants — keep them in sync when adding values (the
--     CHECK-parity lesson). NOT domain: it has no CHECK on either driver
--     (GitHub #887), and persistence.InstinctDomains lists its values.
--   - idx_instincts_dedup UNIQUE (scope, project_id, trigger_key)
--     is the upsert atomicity key.
--   - instinct_evidence PK (instinct_id, outcome_id) makes the
--     extraction worker idempotent across overlapping windows.
-- ============================================================
` + instinctsTableSQL + `;
CREATE UNIQUE INDEX IF NOT EXISTS idx_instincts_dedup ON instincts(scope, project_id, trigger_key);
CREATE INDEX IF NOT EXISTS idx_instincts_project_domain ON instincts(project_id, domain);
CREATE INDEX IF NOT EXISTS idx_instincts_status_confidence ON instincts(status, confidence DESC);

CREATE TABLE IF NOT EXISTS instinct_evidence (
    instinct_id  TEXT NOT NULL REFERENCES instincts(id) ON DELETE CASCADE,
    outcome_id   TEXT NOT NULL,
    polarity     TEXT NOT NULL DEFAULT 'support'
                 CHECK (polarity IN ('support','contradict')),
    -- W6 per-action evidence partitioning (migration 101 parity): the
    -- instinct action this outcome corroborated at record time.
    -- RecomputeConfidence counts only evidence matching the instinct's
    -- current action, so a replaced action doesn't inherit foreign evidence.
    action       TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    PRIMARY KEY (instinct_id, outcome_id)
);
CREATE INDEX IF NOT EXISTS idx_instinct_evidence_instinct ON instinct_evidence(instinct_id);
CREATE INDEX IF NOT EXISTS idx_instinct_evidence_instinct_action ON instinct_evidence(instinct_id, action);

-- W6 action-version history (migration 101 parity): append-only ledger
-- snapshotting a displaced action's final state before a new action takes
-- over. reason ∈ {action_change, w6_replace}.
CREATE TABLE IF NOT EXISTS instinct_action_history (
    id               TEXT PRIMARY KEY,
    instinct_id      TEXT NOT NULL REFERENCES instincts(id) ON DELETE CASCADE,
    action           TEXT NOT NULL,
    confidence       REAL NOT NULL DEFAULT 0,
    support_count    INTEGER NOT NULL DEFAULT 0,
    contradict_count INTEGER NOT NULL DEFAULT 0,
    reason           TEXT NOT NULL,
    recorded_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_instinct_action_history_instinct ON instinct_action_history(instinct_id, recorded_at DESC);

-- ============================================================
-- cluster_nodes — fleet heartbeat registry (migration 95).
--
-- Each DB-having node (ui/worker/all profiles) upserts its own
-- row on startup and every ~15s. Deleted on graceful drain;
-- stale rows (last_seen older than 45s) are flagged by the
-- /api/v1/cluster endpoint.
--
-- Parity note: capabilities is JSONB on Postgres → BLOB here
-- (raw JSON bytes, parsed on read). last_seen is TEXT (RFC3339Nano).
-- ============================================================
CREATE TABLE IF NOT EXISTS cluster_nodes (
    instance_id  TEXT PRIMARY KEY,
    profile      TEXT NOT NULL,
    version      TEXT NOT NULL,
    address      TEXT NOT NULL DEFAULT '',
    capabilities BLOB NOT NULL DEFAULT '{}',
    last_seen    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_cluster_nodes_last_seen ON cluster_nodes (last_seen);

CREATE TABLE IF NOT EXISTS instinct_applications (
    id           TEXT PRIMARY KEY,
    instinct_id  TEXT NOT NULL REFERENCES instincts(id) ON DELETE CASCADE,
    task_id      TEXT NOT NULL DEFAULT '',
    surface      TEXT NOT NULL,
    result       TEXT NOT NULL,
    applied_at   TEXT NOT NULL,
    execution_id TEXT NOT NULL DEFAULT '',
    step_id      TEXT NOT NULL DEFAULT ''
);

-- GitHub #1062 B item 2: tool-error steps for the base-rate gate (Postgres
-- migration 274). recorded_at is stored as sqliteTime text like the other
-- instinct tables.
CREATE TABLE IF NOT EXISTS instinct_tool_error_steps (
    execution_id TEXT NOT NULL,
    step_id      TEXT NOT NULL,
    project_id   TEXT NOT NULL,
    role         TEXT NOT NULL,
    swapped_tool TEXT NOT NULL DEFAULT '',
    succeeded    INTEGER NOT NULL,
    recorded_at  TEXT NOT NULL,
    PRIMARY KEY (execution_id, step_id)
);
CREATE INDEX IF NOT EXISTS idx_instinct_tool_error_steps_window
    ON instinct_tool_error_steps (project_id, role, step_id, recorded_at);

-- Replay-verified lessons (#1069; Postgres migrations 283 and 284).
CREATE TABLE IF NOT EXISTS instinct_replays (
    instinct_id         TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL,
    source_execution_id TEXT NOT NULL DEFAULT '',
    source_step_id      TEXT NOT NULL DEFAULT '',
    base_commit         TEXT NOT NULL DEFAULT '',
    runs                TEXT NOT NULL DEFAULT '[]',
    decision            TEXT NOT NULL CHECK (decision IN ('pending', 'admitted', 'rejected')),
    decided_at          TEXT,
    claimed_at          TEXT,
    source_task_id      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_instinct_replays_project
    ON instinct_replays (project_id, decision);
CREATE INDEX IF NOT EXISTS idx_instinct_applications_instinct ON instinct_applications(instinct_id, applied_at DESC);
CREATE INDEX IF NOT EXISTS idx_instinct_applications_pending ON instinct_applications(execution_id, step_id) WHERE surface IN ('lead_recovery', 'step_retry') AND result IN ('ignored', 'auto_applied', 'withheld');

-- ============================================================
-- daemon_leader_locks — per-worker leader-election lease rows
-- (migration 96 parity).
--
-- SQLite is single-process so Acquire always succeeds, but we
-- persist the row so diagnostics (Get/List) and the epoch fence
-- token work the same as on Postgres. epoch is a monotonic
-- BIGINT that increments on takeover and is preserved on renew.
-- ============================================================
CREATE TABLE IF NOT EXISTS daemon_leader_locks (
    worker_id   TEXT PRIMARY KEY,
    holder_id   TEXT NOT NULL,
    acquired_at TEXT NOT NULL,
    renewed_at  TEXT NOT NULL,
    expires_at  TEXT NOT NULL,
    epoch       INTEGER NOT NULL DEFAULT 0
);

-- ============================================================
-- project_skills — knowledge-skill store
-- (LLD 2026-07-07-knowledge-skill-store-design; Postgres parity:
-- migration 113). repo_scope NULL = uncategorized, '*' = cross-
-- cutting. tags/roles are JSON-encoded TEXT (sqliteStringArray),
-- not TEXT[]. No embedding column — this slice does no semantic
-- ranking. usage_* counters are written by RecordFeedback but not
-- read until slice D.
-- ============================================================
CREATE TABLE IF NOT EXISTS project_skills (
    id              TEXT PRIMARY KEY,
    project_id      TEXT NOT NULL,
    repo_scope      TEXT,
    name            TEXT NOT NULL,
    description     TEXT NOT NULL,
    body            TEXT NOT NULL,
    body_sha256     TEXT NOT NULL,
    domain          TEXT,
    tags            TEXT NOT NULL DEFAULT '[]',
    roles           TEXT NOT NULL DEFAULT '[]',
    maturity        TEXT NOT NULL DEFAULT 'draft'
                      CHECK (maturity IN ('draft','active','trusted','retired')),
    version         INTEGER NOT NULL DEFAULT 1,
    origin_client   TEXT,
    origin_task     TEXT,
    author          TEXT,
    usage_fired     INTEGER NOT NULL DEFAULT 0,
    usage_worked    INTEGER NOT NULL DEFAULT 0,
    usage_corrected INTEGER NOT NULL DEFAULT 0,
    last_fired_at   TEXT,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    is_global       INTEGER NOT NULL DEFAULT 0,
    -- Dedup preflight (LLD §12; Postgres parity: migration 154).
    -- embedding is a JSON-encoded float array, NOT a vector type — this
    -- table stays backend-portable (§1) and cosine runs in Go.
    embedding              TEXT NOT NULL DEFAULT '',
    embedding_model        TEXT NOT NULL DEFAULT '',
    supersedes_id          TEXT NOT NULL DEFAULT '',
    distinct_justification TEXT NOT NULL DEFAULT '',
    proposed_at TEXT,
    proposal_date_estimated INTEGER NOT NULL DEFAULT 0,
    UNIQUE (project_id, repo_scope, name)
);
CREATE INDEX IF NOT EXISTS idx_project_skills_lookup
    ON project_skills (project_id, repo_scope, maturity);
CREATE INDEX IF NOT EXISTS idx_project_skills_global
    ON project_skills (is_global);
CREATE INDEX IF NOT EXISTS idx_project_skills_supersedes
    ON project_skills (supersedes_id);

-- ============================================================
-- project_skill_versions — append-only archive of superseded skill
-- bodies (LLD §12.2; Postgres parity: migration 155). Re-proposing an
-- existing (project_id, repo_scope, name) archives the prior body here
-- before the row is updated, because §6 binds approval to a body hash
-- and an approved artifact must stay recoverable. A separate table
-- rather than extra rows in project_skills: the natural key keeps
-- meaning "one LIVE skill per name per scope", and unlike a new COLUMN
-- a new TABLE also reaches already-created SQLite databases.
-- ============================================================
CREATE TABLE IF NOT EXISTS project_skill_versions (
    id           TEXT PRIMARY KEY,
    skill_id     TEXT NOT NULL,
    version      INTEGER NOT NULL,
    name         TEXT NOT NULL,
    description  TEXT NOT NULL,
    body         TEXT NOT NULL,
    body_sha256  TEXT NOT NULL,
    maturity     TEXT NOT NULL,
    archived_at  TEXT NOT NULL,
    proposed_at TEXT,
    proposal_date_estimated INTEGER NOT NULL DEFAULT 0,
    UNIQUE (skill_id, version)
);
CREATE INDEX IF NOT EXISTS idx_skill_versions_skill
    ON project_skill_versions (skill_id, version DESC);

-- ============================================================
-- control_plane_proposals — human-gated change proposals from the
-- operator agent / Tune detectors (LLD 2026-07-07-control-plane-design,
-- Phase 1). Postgres parity: migration 117. Phase 1 writes DRAFT +
-- approve/reject only; apply is Phase 2 (pre_apply_snapshot unused in P1).
-- ============================================================
CREATE TABLE IF NOT EXISTS control_plane_proposals (
    id                 TEXT PRIMARY KEY,
    project_id         TEXT,
    kind               TEXT NOT NULL CHECK (kind IN ('config','model','scaffold','instinct_retire','workspace_context','observation')),
    blast_radius       TEXT NOT NULL CHECK (blast_radius IN ('model','project','swarm','daemon')),
    title              TEXT NOT NULL,
    diff               TEXT NOT NULL DEFAULT '',
    rationale          TEXT NOT NULL DEFAULT '',
    evidence           TEXT NOT NULL DEFAULT '',
    status             TEXT NOT NULL DEFAULT 'DRAFT'
                         CHECK (status IN ('DRAFT','APPROVED','REJECTED','APPLIED','ROLLED_BACK','REGRESSED')),
    proposed_by        TEXT NOT NULL DEFAULT '',
    approver           TEXT NOT NULL DEFAULT '',
    pre_apply_snapshot TEXT NOT NULL DEFAULT '',
    apply_target       TEXT NOT NULL DEFAULT '',
    apply_content      TEXT NOT NULL DEFAULT '',
    apply_ops          TEXT NOT NULL DEFAULT '',
    applied_by         TEXT NOT NULL DEFAULT '',
    live_apply         INTEGER NOT NULL DEFAULT 0,
    created_at         TEXT NOT NULL,
    decided_at         TEXT,
    applied_at         TEXT,
    -- Postgres migration 185 — identifier + actor columns (config-assistant
    -- plan §7g). Nullable, no backfill; also in sqliteAdditiveColumns.
    request_id          TEXT,
    idempotency_key     TEXT,
    entrypoint          TEXT,
    actor_kind          TEXT,
    actor_account_id    TEXT,
    actor_credential_id TEXT
);
CREATE INDEX IF NOT EXISTS idx_cp_proposals_status ON control_plane_proposals (status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_cp_proposals_project ON control_plane_proposals (project_id);
CREATE UNIQUE INDEX IF NOT EXISTS uq_cp_proposals_idempotency_key
    ON control_plane_proposals (idempotency_key) WHERE idempotency_key IS NOT NULL;

-- ============================================================
-- config_apply_journal — durable multi-file config apply (LLD
-- 2026-09-13-config-apply-journal-design §2). Postgres parity: migration
-- 184. PREPARED is committed before the first file write; the unique
-- partial index is "one open journal per proposal"; DRIFT rows stay open
-- (terminal_at NULL) until an operator resolves them. pre_images holds
-- REAL pre-apply bytes — operator scope only, never surfaced.
-- ============================================================
CREATE TABLE IF NOT EXISTS config_apply_journal (
    id                 TEXT PRIMARY KEY,
    proposal_id        TEXT NOT NULL,
    request_id         TEXT,
    state              TEXT NOT NULL CHECK (state IN (
                         'PREPARED','APPLYING','VERIFYING','APPLIED',
                         'PENDING_RESTART','REVERTING','REVERTED',
                         'DRIFT','FAILED')),
    op_digest          TEXT NOT NULL,
    schema_version     INTEGER NOT NULL,
    deployment_root    TEXT NOT NULL,
    affected_projects  TEXT NOT NULL,
    writer_epoch       INTEGER NOT NULL,
    ops                TEXT NOT NULL,
    pre_images         TEXT NOT NULL,
    read_set           TEXT NOT NULL,
    progress           TEXT NOT NULL DEFAULT '[]',
    generation_before  TEXT,
    generation_after   TEXT,
    failure            TEXT,
    created_at         TEXT NOT NULL,
    updated_at         TEXT NOT NULL,
    terminal_at        TEXT
);
CREATE INDEX IF NOT EXISTS idx_config_apply_journal_open ON config_apply_journal (state)
    WHERE terminal_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_config_apply_journal_open_proposal
    ON config_apply_journal (proposal_id) WHERE terminal_at IS NULL;

-- ============================================================
-- cost_tuning_canaries — cost/quality canary + regression auto-rollback
-- guard (§D, https://docs.vornik.io
-- design.md). Postgres parity: migration 138. One row per applied cost-tuning
-- proposal; the SINGLE source of trip-prevention + cooldown (crash-safe,
-- design §4.5). project_ids/workflow_ids/baseline are JSON TEXT (sqliteStringArray
-- + a marshalled baseline blob). The PARTIAL index on status='open' mirrors the
-- Postgres partial index (SQLite supports partial indexes — parity asserted in
-- repotest, design I5).
-- ============================================================
CREATE TABLE IF NOT EXISTS cost_tuning_canaries (
    proposal_id    TEXT PRIMARY KEY,
    swarm_id       TEXT NOT NULL,
    role           TEXT NOT NULL,
    knob           TEXT NOT NULL,
    project_ids    TEXT NOT NULL DEFAULT '[]',
    workflow_ids   TEXT NOT NULL DEFAULT '[]',
    applied_at     TEXT NOT NULL,
    baseline_start TEXT NOT NULL,
    window_until   TEXT NOT NULL,
    baseline       TEXT NOT NULL DEFAULT '{}',
    status         TEXT NOT NULL
                   CHECK (status IN ('open','passed','regressed','insufficient_data','superseded')),
    reason         TEXT,
    opened_at      TEXT NOT NULL,
    closed_at      TEXT
);
CREATE INDEX IF NOT EXISTS idx_cost_tuning_canaries_open
    ON cost_tuning_canaries (status) WHERE status = 'open';
CREATE INDEX IF NOT EXISTS idx_cost_tuning_canaries_swarm_role
    ON cost_tuning_canaries (swarm_id, role);

-- ============================================================
-- execution_injected_skills — which approved skills were injected
-- into a role for an execution (LLD 2026-07-07-knowledge-skill-
-- learning-loop-design §D.2). Read at successful completion to
-- credit a "worked" signal. Postgres parity: migration 115.
-- injected_at is write-only provenance (never ordered cross-backend).
-- ============================================================
-- body_sha256: WHICH body of the skill this execution ran with.
-- Nullable, no backfill — a row predating Postgres migration 180 has
-- an unknowable body, and the arm query counts a NULL as unknown
-- provenance rather than as a match for the body being approved
-- (LLD 2026-09-08-execution-ratings-approval-paths-design §4).
CREATE TABLE IF NOT EXISTS execution_injected_skills (
    execution_id TEXT NOT NULL,
    skill_id     TEXT NOT NULL,
    injected_at  TEXT NOT NULL,
    body_sha256  TEXT,
    PRIMARY KEY (execution_id, skill_id)
);
CREATE INDEX IF NOT EXISTS idx_exec_injected_skills_skill
    ON execution_injected_skills (skill_id);
CREATE INDEX IF NOT EXISTS idx_exec_injected_skills_skill_sha
    ON execution_injected_skills (skill_id, body_sha256);

-- ============================================================
-- forge_ci_outcomes — what a completed CI run concluded, read
-- back as review context (LLD 2026-09-08-forge-ci-outcomes-
-- design §4.1). Postgres parity: migration 181.
-- head_sha is the read index, NOT number: a review is about a
-- commit, and a fork PR's workflow_run carries no pull request
-- at all. number = 0 is a real value meaning "no PR".
-- artifact_excerpt is ATTACKER-CONTROLLED.
-- ============================================================
CREATE TABLE IF NOT EXISTS forge_ci_outcomes (
    project_id         TEXT NOT NULL,
    repo               TEXT NOT NULL,
    run_id             INTEGER NOT NULL,
    head_sha           TEXT NOT NULL,
    number             INTEGER NOT NULL DEFAULT 0,
    workflow_name      TEXT NOT NULL DEFAULT '',
    workflow_path      TEXT NOT NULL DEFAULT '',
    run_attempt        INTEGER NOT NULL DEFAULT 1,
    conclusion         TEXT NOT NULL,
    started_at         TEXT,
    completed_at       TEXT NOT NULL,
    jobs_json          TEXT NOT NULL DEFAULT '[]',
    artifact_excerpt   TEXT NOT NULL DEFAULT '',
    artifact_bytes     INTEGER NOT NULL DEFAULT 0,
    artifact_truncated INTEGER NOT NULL DEFAULT 0,
    recorded_at        TEXT NOT NULL,
    -- commented_at: when Forge posted a CI-status comment for this run.
    -- The ONE column the upsert must never overwrite — see the repository.
    commented_at       TEXT,
    PRIMARY KEY (project_id, repo, run_id)
);
CREATE INDEX IF NOT EXISTS idx_forge_ci_outcomes_head
    ON forge_ci_outcomes (project_id, repo, head_sha, completed_at DESC);
CREATE INDEX IF NOT EXISTS idx_forge_ci_outcomes_completed
    ON forge_ci_outcomes (completed_at);

-- ============================================================
-- execution_ratings — the human up/down verdict on what an
-- execution produced (LLD 2026-09-04-execution-ratings-design
-- §3). Postgres parity: migration 179.
--
-- An editable SIDECAR: its own table, so a rating cannot change
-- the history a later step derives from, and upserted per
-- (execution, rater) so re-rating replaces a verdict while a
-- second person's opinion is a second row.
--
-- NO FOREIGN KEY to executions, deliberately — a rating outlives
-- the run it judges. A cascade would destroy the only human
-- signal in the system; a RESTRICT would block execution pruning.
-- Retention prunes ratings on their own horizon.
--
-- created_at/updated_at are ordered and compared here (the prune
-- and the "preserved across edits" contract), so they carry the
-- RFC3339Nano text convention rather than being write-only
-- provenance like injected_at above.
-- ============================================================
CREATE TABLE IF NOT EXISTS execution_ratings (
    execution_id TEXT NOT NULL,
    rater_id     TEXT NOT NULL,
    verdict      TEXT NOT NULL CHECK (verdict IN ('up', 'down')),
    reason       TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL,
    PRIMARY KEY (execution_id, rater_id)
);
CREATE INDEX IF NOT EXISTS idx_execution_ratings_created
    ON execution_ratings (created_at);

-- ============================================================
-- execution_narration — the narrator worker's persisted plain-
-- language story per execution (Narrated Execution Phase 2.1,
-- narrated-execution-design.md §5.3). Postgres parity: migration
-- 121. seq is monotonic per execution_id, computed the same way as
-- the Postgres side (MAX(seq)+1 inside the INSERT). The execution_id
-- foreign key is declared for documentation/integrity-check parity
-- with the Postgres schema, but — like every other FK in this file
-- — it is NOT enforced (foreign_keys pragma OFF, see sqlite.go);
-- cascade-on-delete is a Postgres-only guarantee here.
-- ============================================================
CREATE TABLE IF NOT EXISTS execution_narration (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL,
    task_id      TEXT NOT NULL,
    execution_id TEXT NOT NULL REFERENCES executions(id) ON DELETE CASCADE,
    seq          INTEGER NOT NULL,
    step_id      TEXT,
    kind         TEXT NOT NULL CHECK (kind IN ('step', 'tool', 'milestone', 'completion')),
    text         TEXT NOT NULL,
    degraded     INTEGER NOT NULL DEFAULT 0,
    metadata     TEXT,
    created_at   TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_execution_narration_execution_seq
    ON execution_narration (execution_id, seq);
CREATE INDEX IF NOT EXISTS idx_execution_narration_task
    ON execution_narration (task_id);

-- ============================================================
-- fixit_sessions — Fix-It Doctor repair chat sessions (Phase 3.2,
-- fix-it-doctor-design.md §5.2). Postgres parity: migration 122.
-- No enforced FK to the failing object — the failure_ref_id's
-- referent varies by failure_kind (task id / feature id /
-- integration kind id / empty for daemon-scope), so staleness is
-- handled by the service's close-on-missing check rather than a
-- DB-level cascade (same reasoning as narration's un-enforced FK
-- above: no ON DELETE trigger support here to mirror Postgres CASCADE
-- even where a real FK existed).
-- ============================================================
CREATE TABLE IF NOT EXISTS fixit_sessions (
    id               TEXT PRIMARY KEY,
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    operator_id      TEXT NOT NULL,
    failure_kind     TEXT NOT NULL,
    failure_ref_id   TEXT NOT NULL,
    project_id       TEXT,
    transcript       TEXT NOT NULL DEFAULT '[]',
    last_envelope    TEXT,
    applied_actions  TEXT,
    status_signal    TEXT,
    closed_at        TEXT
);
CREATE INDEX IF NOT EXISTS idx_fixit_sessions_operator
    ON fixit_sessions (operator_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_fixit_sessions_ref_open
    ON fixit_sessions (failure_kind, failure_ref_id) WHERE closed_at IS NULL;

-- ============================================================
-- operator_profile — Postgres migration 60 parity.
-- SQLite runs this consolidated idempotent schema on every startup, so
-- existing databases receive the table without a numbered migration step.
--
-- Community Edition commonly uses SQLite. Persist the same allow-listed
-- structured preferences + notes that the dispatcher injects on Postgres;
-- acknowledging and discarding these writes creates false memory.
-- ============================================================
CREATE TABLE IF NOT EXISTS operator_profile (
    operator_id TEXT PRIMARY KEY,
    structured BLOB NOT NULL DEFAULT '{}',
    notes       TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_operator_profile_updated
    ON operator_profile (updated_at DESC);

-- ============================================================
-- operator_identity_link — TABLE parity with Postgres migrations 60/117.
-- (Table parity, not migration-number parity: SQLite re-applies this whole
-- idempotent schema on every start and tracks no migration numbers, so there
-- is nothing here to keep in step with a Postgres migration id.)
--
-- Added 2026-09-15. The SQLite repository was a STUB: every Upsert returned
-- nil and stored nothing, every Get returned ErrNotFound. Its stated reason
-- was "single-process deployments don't need cross-process persistence",
-- which confuses two different things — a link must survive a RESTART, and
-- nothing about one process makes that unnecessary. The table beside it
-- (operator_profile) carries the note that acknowledging and discarding
-- writes creates false memory; this is the same defect one table over.
--
-- It silently broke two flows on every SQLite deployment: /link chat-to-chat
-- profile merging (which reported success and consolidated nothing), and the
-- Phase-4 link-code redemption, which repoints the profile onto the account
-- and would have audited profile_repoint:"merged" having moved nothing.
-- ============================================================
CREATE TABLE IF NOT EXISTS operator_identity_link (
    channel_speaker_id TEXT PRIMARY KEY,
    operator_id        TEXT NOT NULL,
    linked_by          TEXT NOT NULL DEFAULT 'self',
    linked_at          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_operator_identity_link_operator
    ON operator_identity_link (operator_id);

-- ============================================================
-- instinct_lift (migration 128) — latest true-lift snapshot per
-- instinct (2026-07-19-instinct-lift-measurement-design.md §4.3).
-- Snapshot, not event log — upserted each lift_eval pass. No
-- COMMENT ON support in SQLite; see migration 128's Postgres Up
-- for the verdict enum and std_error caveat.
-- ============================================================
CREATE TABLE IF NOT EXISTS instinct_lift (
    instinct_id     TEXT PRIMARY KEY REFERENCES instincts(id) ON DELETE CASCADE,
    domain          TEXT NOT NULL,
    lift            REAL NOT NULL DEFAULT 0,
    treatment_n     INTEGER NOT NULL DEFAULT 0,
    treatment_succ  INTEGER NOT NULL DEFAULT 0,
    baseline_n      INTEGER NOT NULL DEFAULT 0,
    baseline_succ   INTEGER NOT NULL DEFAULT 0,
    std_error       REAL NOT NULL DEFAULT 0,
    verdict         TEXT NOT NULL,
    computed_at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_step_outcomes_role_error_time
    ON execution_step_outcomes (role, error_class, recorded_at);
-- ============================================================
-- mcp_oauth_tokens — migration 147 parity
-- (MCP server authentication design §6).
--
-- Per-project OAuth service identity for MCP servers.
-- project_id = '' IS the daemon scope, not a missing value, so
-- the PK stays total and lookups stay plain equality.
--
-- TIMESTAMPTZ drops to TEXT (RFC3339Nano via sqliteTime) and
-- BOOLEAN to INTEGER; expires_at stays nullable because not
-- every authorization server issues an expiry, and NULL there
-- means "valid until it 401s" rather than "already expired".
--
-- refresh_token DEFAULTs to '' rather than allowing NULL so the
-- rotation guard (UPDATE ... WHERE refresh_token = <used>) stays
-- two-valued on this backend too — the Postgres and SQLite
-- repositories must agree on that comparison or the shared
-- repotest contract suite would diverge.
-- ============================================================
` + mcpOAuthTokensTableSQL + `;
CREATE UNIQUE INDEX IF NOT EXISTS uq_mcp_oauth_tokens_shared
    ON mcp_oauth_tokens (project_id, server_name) WHERE owner_user_id IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_mcp_oauth_tokens_owned
    ON mcp_oauth_tokens (project_id, server_name, owner_user_id) WHERE owner_user_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_mcp_oauth_tokens_project
    ON mcp_oauth_tokens (project_id);
CREATE INDEX IF NOT EXISTS idx_mcp_oauth_tokens_expiry
    ON mcp_oauth_tokens (expires_at);

-- execution_tool_grants — per-execution tool grants (registry design §10.1-§10.4).
-- Append-only: the newest row for (execution_id, step_id) is the current grant and
-- every earlier row is the audit trail. requested_tools holds the lead's REQUEST,
-- never the resolved set, so resolution is recomputed against the live ceiling.
CREATE TABLE IF NOT EXISTS execution_tool_grants (
    id                  TEXT PRIMARY KEY,
    execution_id        TEXT NOT NULL,
    project_id          TEXT NOT NULL,
    step_id             TEXT NOT NULL,
    role                TEXT NOT NULL DEFAULT '',
    requested_tools     TEXT NOT NULL DEFAULT '[]',
    accepted            BOOLEAN NOT NULL DEFAULT 0,
    refused_tools       TEXT NOT NULL DEFAULT '[]',
    is_escalation       BOOLEAN NOT NULL DEFAULT 0,
    ceiling_hash        TEXT NOT NULL DEFAULT '',
    ceiling_modified_at TIMESTAMP,
    actor               TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_execution_tool_grants_lookup
    ON execution_tool_grants (execution_id, step_id, created_at DESC);

-- execution_quality_scores — one deterministic quality verdict for every
-- terminal execution. The publisher reconciles terminal executions missing a
-- row, so execution_id is both identity and completeness boundary.
` + executionQualityScoresTableSQL + `CREATE INDEX IF NOT EXISTS idx_execution_quality_scores_project_time
    ON execution_quality_scores (project_id, recorded_at DESC);
CREATE INDEX IF NOT EXISTS idx_execution_quality_scores_workflow_time
    ON execution_quality_scores (workflow_id, recorded_at DESC);
-- ============================================================
-- identity core — users, groups, memberships, channel bindings,
-- link codes and browser sessions. Postgres migrations 90 + 91 (and
-- 183 for access_revoked_at); SQLite parity landed 2026-09-13
-- (config-assistant plan §2, review amendment R1). Column-for-column
-- translation per the header rules: TIMESTAMPTZ → TEXT ISO-8601, no
-- NOW() defaults (the repositories pass the clock), partial indexes
-- kept, COMMENT ON folded into these comments.
--
-- The DSN opens with foreign_keys(OFF), so the ON DELETE CASCADE
-- clauses below document intent only — nothing in the repositories
-- relies on cascade.
-- ============================================================

-- Human principals (oidc-identity-permissions-design.md §3.1).
-- Machine credentials stay in api_keys.
CREATE TABLE IF NOT EXISTS users (
    id                 TEXT PRIMARY KEY,
    display_name       TEXT NOT NULL,
    created_at         TEXT NOT NULL,
    disabled_at        TEXT,
    -- Postgres migration 183 — deliberate access revocation marker
    -- (2026-09-13 review R3): stamped by RemoveUserAccess, cleared by
    -- SetUserAccess, so bootstrap never re-grants what an admin revoked.
    access_revoked_at  TEXT
);

-- Permission groups: role admin = instance-wide; role user = scoped by
-- group_projects.
CREATE TABLE IF NOT EXISTS groups (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL UNIQUE,
    role          TEXT NOT NULL CHECK (role IN ('admin', 'user')),
    description   TEXT,
    created_at    TEXT NOT NULL
);

-- role=admin groups ignore this table; project_id '*' = all projects
-- for user-role groups.
CREATE TABLE IF NOT EXISTS group_projects (
    group_id      TEXT NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
    project_id    TEXT NOT NULL,
    PRIMARY KEY (group_id, project_id)
);

CREATE TABLE IF NOT EXISTS group_members (
    group_id      TEXT NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
    user_id       TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (group_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_group_members_user ON group_members (user_id);

-- Channel bindings (google|github|microsoft|gitlab|telegram|slack|...).
-- UNIQUE(channel, external_id) spans revoked rows: rebinding repoints
-- the existing row.
CREATE TABLE IF NOT EXISTS user_identities (
    id            TEXT PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    channel       TEXT NOT NULL,
    external_id   TEXT NOT NULL,
    display       TEXT,
    created_at    TEXT NOT NULL,
    last_used_at  TEXT,
    revoked_at    TEXT,
    -- Postgres migration 287 (GitHub #1187).
    email          TEXT,
    email_verified INTEGER NOT NULL DEFAULT 0,
    UNIQUE (channel, external_id)
);
CREATE INDEX IF NOT EXISTS idx_user_identities_user ON user_identities (user_id);

-- Self-service channel-link codes. Raw codes are never stored — sha256
-- only, same hygiene as api_keys.key_hash.
CREATE TABLE IF NOT EXISTS link_codes (
    code_hash             TEXT PRIMARY KEY,
    user_id               TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at            TEXT NOT NULL,
    expires_at            TEXT NOT NULL,
    used_at               TEXT,
    used_by_channel       TEXT,
    used_by_external_id   TEXT
);
CREATE INDEX IF NOT EXISTS idx_link_codes_user ON link_codes (user_id);

-- Browser login sessions (oidc-identity-permissions-design.md §4.3).
-- The cookie carries the raw token; only its sha256 lands here.
-- Sessions reference user_id and re-resolve permissions per request —
-- no frozen permission snapshot.
CREATE TABLE IF NOT EXISTS ui_sessions (
    id            TEXT PRIMARY KEY,
    token_hash    TEXT NOT NULL UNIQUE,
    user_id       TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider      TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    last_seen_at  TEXT NOT NULL,
    expires_at    TEXT NOT NULL,
    revoked_at    TEXT,
    ip            TEXT,
    user_agent    TEXT,
    -- ce-human-login-design 4: which CREDENTIAL minted this session. NULL for
    -- an OIDC login, which has no originating credential; the API key id for a
    -- CE credential->session exchange. Read by the per-request capping rule,
    -- which is what makes "key revocation ends dependent sessions" true.
    -- Deliberately NOT a foreign key: a hard-deleted key must not cascade away
    -- the session history recording what it did, and the capping rule already
    -- treats a missing key as a refusal.
    origin_credential_id TEXT
);

-- Class-E slot reservations — config-assistant design 13.9a. The PRIMARY KEY is
-- the cap: the Nth slot is handed out by a successful INSERT, and a
-- duplicate-key error IS the refusal, identically on both drivers. day is TEXT
-- (YYYY-MM-DD, UTC) so the two drivers compare the same bytes.
CREATE TABLE IF NOT EXISTS class_e_slot_reservations (
    credential_id TEXT NOT NULL,
    day           TEXT NOT NULL,
    slot          INTEGER NOT NULL,
    created_at    TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (credential_id, day, slot)
);

-- Key-claim attempts — oidc-identity-permissions-design 5.4. One row per
-- ATTEMPT, counted over a sliding hour, so the bound holds across replicas and
-- restarts rather than per process. No unique constraint: two genuine attempts
-- in the same instant are two attempts.
-- GitHub #581 D5: the owner export registry (Postgres migration 238).
CREATE TABLE IF NOT EXISTS instance_exports (
    export_id  TEXT PRIMARY KEY,
    created_at TEXT NOT NULL
);

-- GitHub #587: the instance's once-only milestones (Postgres migration 239).
-- data_subject_escalations — postgres migration 240 (GitHub #344 5d-1c,
-- art17 redact design §15.16): one operator alert per erasure row and
-- deadline.
CREATE TABLE IF NOT EXISTS data_subject_escalations (
    request_id TEXT NOT NULL,
    row_table  TEXT NOT NULL,
    row_id     TEXT NOT NULL,
    deadline   TEXT NOT NULL,
    raised_at  TEXT NOT NULL,
    PRIMARY KEY (request_id, row_table, row_id, deadline)
);

CREATE TABLE IF NOT EXISTS instance_milestones (
    name TEXT PRIMARY KEY,
    at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS key_claim_attempts (
    id           TEXT PRIMARY KEY,
    key_id       TEXT NOT NULL,
    attempted_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_key_claim_attempts_window
    ON key_claim_attempts (key_id, attempted_at DESC);

-- agent-extension-package-design 3: one row per config row a package
-- contributed, carrying the content hash AT INSTALL TIME. The hash is what
-- lets uninstall tell an untouched file from an operator-edited one and refuse
-- the second; a row id alone cannot. Keyed by (kind, row_id) because one
-- deployed file has one owner — keying by package too would let two packages
-- both claim a file and leave the conflict to be found at uninstall.
CREATE TABLE IF NOT EXISTS package_contributions (
    kind                    TEXT NOT NULL,
    row_id                  TEXT NOT NULL,
    package                 TEXT NOT NULL,
    package_version         TEXT NOT NULL,
    path                    TEXT NOT NULL,
    content_hash_at_install TEXT NOT NULL,
    installed_at            TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (kind, row_id)
);
CREATE INDEX IF NOT EXISTS idx_package_contributions_package
    ON package_contributions (package);

-- Postgres migration 281: companion event subscriptions (GitHub #1115,
-- 2026-12-16-companion-event-subscriptions-design.md, amendment sections B
-- and D). SQLite has one writer at a time, so ids commit in id order without
-- the advisory lock Postgres takes. AUTOINCREMENT: an id is never reused
-- after a delete, so a cursor never meets a new row below it. SQLite runs
-- with foreign_keys(OFF); the api_keys cascade is applied by
-- persistence.SQLiteCascadeGraph.
CREATE TABLE IF NOT EXISTS companion_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL CHECK (kind IN ('approval', 'action', 'run', 'inbox', 'credential', 'connection')),
    subject_id TEXT NOT NULL,
    state      TEXT NOT NULL,
    project_id TEXT,
    namespace  TEXT,
    created_at TEXT NOT NULL,
    dedupe_key TEXT UNIQUE
);
CREATE INDEX IF NOT EXISTS idx_companion_events_created ON companion_events (created_at);
CREATE TABLE IF NOT EXISTS companion_events_floor (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    retention_floor INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS companion_subscriptions (
    id                          INTEGER PRIMARY KEY AUTOINCREMENT,
    api_key_id                  TEXT NOT NULL UNIQUE REFERENCES api_keys(id) ON DELETE CASCADE,
    url                         TEXT NOT NULL,
    token                       TEXT,
    token_from                  TEXT,
    kinds                       TEXT NOT NULL,
    cursor                      INTEGER NOT NULL DEFAULT 0,
    state                       TEXT NOT NULL CHECK (state IN ('pending_approval', 'active', 'disabled')),
    approval_request_id         TEXT,
    pending_url                 TEXT,
    pending_approval_request_id TEXT,
    created_at                  TEXT NOT NULL,
    last_delivered_at           TEXT,
    failing_since               TEXT
);
CREATE INDEX IF NOT EXISTS idx_ui_sessions_hash ON ui_sessions (token_hash) WHERE revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_ui_sessions_user ON ui_sessions (user_id);
CREATE INDEX IF NOT EXISTS idx_ui_sessions_origin_credential
    ON ui_sessions (origin_credential_id) WHERE revoked_at IS NULL AND origin_credential_id IS NOT NULL;

`

// executionQualityScoresTableSQL is the execution_quality_scores table, shared
// by schemaSQL and by the table rebuild that brings an existing database's
// CHECKs up to date (sqliteTableRebuilds). One copy, so the two cannot drift.
// The `unscorable` status (agent-quality-benchmark design, amendment
// 2026-09-26) is the rebuild's marker.
const executionQualityScoresTableSQL = `CREATE TABLE IF NOT EXISTS execution_quality_scores (
    execution_id       TEXT PRIMARY KEY REFERENCES executions(id) ON DELETE CASCADE,
    project_id         TEXT NOT NULL,
    task_id            TEXT NOT NULL,
    workflow_id        TEXT NOT NULL,
    workflow_revision  TEXT NOT NULL,
    scorer_version     TEXT NOT NULL,
    scoring_policy_sha TEXT NOT NULL DEFAULT '',
    kind               TEXT NOT NULL DEFAULT '',
    status             TEXT NOT NULL CHECK (status IN ('scored','missing_contract','invalid_evidence','not_applicable','unscorable')),
    score              REAL,
    passed_case_count  INTEGER NOT NULL DEFAULT 0,
    pinned_case_count  INTEGER NOT NULL DEFAULT 0,
    diagnostic         TEXT NOT NULL DEFAULT '',
    case_evidence      TEXT NOT NULL DEFAULT '[]',
    recorded_at        TEXT NOT NULL,
    CHECK ((status IN ('not_applicable','unscorable') AND score IS NULL) OR
           (status NOT IN ('not_applicable','unscorable') AND score IS NOT NULL)),
    CHECK (score IS NULL OR (score >= 0 AND score <= 1)),
    CHECK (passed_case_count >= 0 AND pinned_case_count >= passed_case_count)
);
`

// agentApprovalRequestsTableSQL is the agent_approval_requests table, shared
// by schemaSQL and the table rebuild that widens an existing database's kind
// CHECK (sqliteTableRebuilds). The broker_action kind (agent-administered
// Vornik plan P4.8) and the host_action kind (Hermes approval transport
// design §4.1) are the rebuilds' markers, as is the withdrawn status
// (agent-administered design §9.2d, migration 228).
const agentApprovalRequestsTableSQL = `CREATE TABLE IF NOT EXISTS agent_approval_requests (
    id                 TEXT PRIMARY KEY,
    namespace          TEXT NOT NULL DEFAULT '',
    kind               TEXT NOT NULL CHECK (kind IN ('device_enrollment','widening_change','credential_slot','broker_action','host_action','memory_retention','config_journal_drift','broker_schedule')),
    sentence           TEXT NOT NULL,
    rendered           TEXT NOT NULL,
    rendered_sha256    TEXT NOT NULL,
    status             TEXT NOT NULL CHECK (status IN ('pending','approved','rejected','expired','withdrawn')),
    created_at         TEXT        NOT NULL,
    expires_at         TEXT        NOT NULL,
    decided_at         TEXT       ,
    decided_by_device  TEXT,
    applied_at         TEXT       ,
    -- migration 207: the apply lease (review 20261002-4de8 F2)
    apply_holder       TEXT,
    apply_lease_until  TEXT,
    apply_attempts     INTEGER NOT NULL DEFAULT 0,
    -- migration 209: why an approved change could never apply
    apply_error        TEXT,
    -- migration 212: a host_action decision's scope (once, session, deny)
    decided_choice     TEXT,
    -- migration 228: who withdrew a pending request, and why (design §9.2d)
    withdrawn_by       TEXT,
    withdraw_reason    TEXT,
    -- migration 255: a dismissed or retried failed apply (GitHub #806)
    dismissed_at       TEXT,
    dismissed_by       TEXT,
    retried_at         TEXT,
    retried_by         TEXT
)`

// mcpOAuthTokensTableSQL and agentIntegrationApprovalsTableSQL are shared by
// schemaSQL and the sqliteTableRebuilds entries that bring an existing table to
// the U3b shape (GitHub #571; mcp-server-authentication-design.md §15.3a C3).
// The rebuild copies every existing column by name; id and owner_user_id take
// their defaults, so every existing row is a shared account with a fresh id.
const mcpOAuthTokensTableSQL = `CREATE TABLE IF NOT EXISTS mcp_oauth_tokens (
    -- Postgres migration 237 (#571 U3b, §15.3a C1): a surrogate id, and the
    -- owner of the account (NULL = the project's shared account). The two
    -- partial unique indexes below replace the (project_id, server_name) key.
    id              TEXT NOT NULL PRIMARY KEY DEFAULT (lower(hex(randomblob(16)))),
    owner_user_id   TEXT,
    project_id      TEXT NOT NULL,
    server_name     TEXT NOT NULL,
    resource        TEXT NOT NULL,
    client_id       TEXT NOT NULL,
    access_token    TEXT NOT NULL,
    refresh_token   TEXT NOT NULL DEFAULT '',
    expires_at      TEXT,
    scopes          TEXT NOT NULL DEFAULT '',
    -- Migration 151 parity: the redirect URI the stored client_id is registered
    -- under at the vendor. '' = unknown (pre-migration), never treated as a
    -- mismatch. See §7.2a.
    redirect_uri    TEXT NOT NULL DEFAULT '',
    connected_by    TEXT NOT NULL DEFAULT '',
    needs_reconnect INTEGER NOT NULL DEFAULT 0,
    connected_at    TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    key_version     INTEGER NOT NULL DEFAULT 0, -- migration 235 (#571 A4)
    token_endpoint  TEXT NOT NULL DEFAULT '' -- migration 304 (#1709); '' = not recorded
)`

const agentIntegrationApprovalsTableSQL = `CREATE TABLE IF NOT EXISTS agent_integration_approvals (
    -- Postgres migration 237 (#571 U3b, §15.3a C1): as mcp_oauth_tokens.
    id                  TEXT NOT NULL PRIMARY KEY DEFAULT (lower(hex(randomblob(16)))),
    owner_user_id       TEXT,
    namespace           TEXT NOT NULL,
    project_id          TEXT NOT NULL,
    integration         TEXT NOT NULL,
    kind                TEXT NOT NULL CHECK (kind IN ('mcp','api')),
    url                 TEXT NOT NULL,
    read_tools          TEXT NOT NULL DEFAULT '[]',
    write_tools         TEXT NOT NULL DEFAULT '[]',
    read_pending        INTEGER NOT NULL DEFAULT 0,
    approved_by_device  TEXT NOT NULL,
    approved_at         TEXT NOT NULL,
    removed_at          TEXT,
    -- migration 219 (design §22.2.2); also in sqliteAdditiveColumns.
    account_label       TEXT NOT NULL DEFAULT 'default',
    account_identity    TEXT NOT NULL DEFAULT '',
    identity_source     TEXT NOT NULL DEFAULT '' CHECK (identity_source IN ('', 'agent', 'provider')),
    -- migration 233 (design §6.5, amendment #481); also in sqliteAdditiveColumns.
    suspended_tools     TEXT NOT NULL DEFAULT '[]',
    suspended_at        TEXT
)`

// memoryVerificationEventsTableSQL is shared by schemaSQL and the
// sqliteTableRebuilds entry for Postgres migration 253, which admits the
// demote kind (GitHub #550).
const memoryVerificationEventsTableSQL = `CREATE TABLE IF NOT EXISTS memory_verification_events (
    id                TEXT PRIMARY KEY,
    project_id        TEXT NOT NULL,
    kind              TEXT NOT NULL CHECK (kind IN ('backfill','sweep','restore','demote')),
    actor             TEXT NOT NULL,
    reason            TEXT NOT NULL DEFAULT '',
    restores_event_id TEXT,
    examined          INTEGER NOT NULL DEFAULT 0,
    unchanged         INTEGER NOT NULL DEFAULT 0,
    verified          INTEGER NOT NULL DEFAULT 0,
    deverified        INTEGER NOT NULL DEFAULT 0,
    skipped           INTEGER NOT NULL DEFAULT 0,
    created_at        TEXT NOT NULL
)`

// instinctsTableSQL is shared by schemaSQL and the instincts rebuild in
// sqliteTableRebuilds (GitHub #887): the domain column has no CHECK, as on
// Postgres, and the marker comment tells the rebuild an existing table is
// already current.
const instinctsTableSQL = `CREATE TABLE IF NOT EXISTS instincts (
    id               TEXT PRIMARY KEY,
    scope            TEXT NOT NULL DEFAULT 'project'
                     CHECK (scope IN ('project','global')),
    project_id       TEXT NOT NULL DEFAULT '',
    -- domain: no CHECK (#887). Plain TEXT, as on Postgres: new domains
    -- land with a code change (persistence.InstinctDomains), not a migration.
    domain           TEXT NOT NULL,
    trigger_key      TEXT NOT NULL,
    trigger_json     BLOB,
    action           TEXT NOT NULL,
    confidence       REAL NOT NULL DEFAULT 0,
    support_count    INTEGER NOT NULL DEFAULT 0,
    contradict_count INTEGER NOT NULL DEFAULT 0,
    source           TEXT NOT NULL DEFAULT 'observer'
                     CHECK (source IN ('observer','operator','architect-reject')),
    status           TEXT NOT NULL DEFAULT 'candidate'
                     CHECK (status IN ('candidate','active','promoted','retired')),
    distill_model    TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    last_seen_at     TEXT NOT NULL
)`

// tasksTableSQL is the tasks table, shared by schemaSQL and the rebuild that
// widens creation_source's CHECK on an existing database (Postgres migration
// 265, HANDOVER: agent-administered design part 24 §24.3, GitHub #920; 297,
// PREVIEW: part 09, GitHub #992).
const tasksTableSQL = `CREATE TABLE IF NOT EXISTS tasks (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL,
    workflow_id         TEXT,
    idempotency_key     TEXT,
    parent_task_id      TEXT REFERENCES tasks(id) ON DELETE SET NULL,
    creation_source     TEXT NOT NULL DEFAULT 'USER'
                        CHECK (creation_source IN ('USER', 'DELEGATION', 'AUTONOMOUS', 'ROUTE', 'A2A', 'COMPANION', 'SCHEDULED', 'CHECKPOINT', 'FORK', 'HANDOVER', 'PREVIEW')),
    delegation_mode     TEXT
                        CHECK (delegation_mode IS NULL OR delegation_mode IN ('SEQUENTIAL', 'PARALLEL', 'FAN_OUT')),
    status              TEXT NOT NULL DEFAULT 'QUEUED'
                        CHECK (status IN ('QUEUED','LEASED','RUNNING','PENDING',
                                          'COMPLETED','FAILED','CANCELLED',
                                          'WAITING_FOR_CHILDREN','AWAITING_INPUT',
                                          'AWAITING_EXTERNAL','CLOSED','PAUSED',
                                          'AWAITING_APPROVAL')),
    priority            INTEGER NOT NULL DEFAULT 50,
    payload             BLOB,
    dependencies        TEXT NOT NULL DEFAULT '[]', -- JSON array
    lease_id            TEXT,
    leased_at           TEXT,
    leased_by           TEXT,
    lease_expires_at    TEXT,
    attempt             INTEGER NOT NULL DEFAULT 0,
    max_attempts        INTEGER NOT NULL DEFAULT 3,
    last_error          TEXT,
    last_error_class    TEXT,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL,
    -- Phase 23 conversational lifecycle columns:
    brief_amended_at    TEXT,
    current_phase       TEXT,
    expected_by         TEXT,
    closed_at           TEXT,
    closed_by           TEXT,
    -- Migration 161 parity: when the task entered FAILED, as distinct from
    -- when its row was last written. updated_at cannot answer that — it is
    -- stamped on any modification, so a sweep touching an old FAILED row made
    -- it look freshly broken.
    failed_at           TEXT,
    message_count       INTEGER NOT NULL DEFAULT 0,
    open_checkpoint_id  TEXT,
    -- Migration v46 parity: soft link to the dispatcher turn that
    -- created this task. See migrations.go for rationale.
    chat_turn_id        TEXT,
    -- Migration 133 parity: set by RequeueTerminalTask when an operator
    -- retries/requeues this terminal task (any surface — inbox/API/chat/
    -- Telegram/doctor), so the Outcome Inbox keeps it visible as "Retrying…"
    -- until the re-run terminates. Server-side only (set + filtered, not scanned).
    retry_requested_at  TEXT,
    -- Migration 136 parity: per-task lifetime cost governor override
    -- (LLD 2026-07-24 §3.1). NULL = inherit project default_task_budget_usd;
    -- when set, always strictly positive (write layer rejects 0).
    budget_usd          REAL,
    -- Migration 148 parity: API key that authenticated this task's creation,
    -- when known (REST POST /tasks or the companion MCP delegate). NULL for
    -- chat/webhook/autonomy/executor-spawned tasks — there is no key behind
    -- them. Powers the spend-per-API-key UI.
    created_by_api_key_id TEXT,
    created_by_actor TEXT,
    goal_origin TEXT,
    mission_id TEXT, -- migration 289 parity (GitHub #1230)
    cross_project_call_id TEXT, -- migration 52 parity (GitHub #1314)
    UNIQUE (project_id, idempotency_key)
)`
