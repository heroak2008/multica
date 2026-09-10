-- Runtime Pool scheduling columns (workbench P1/W1).
--
-- Today an agent is statically bound to one runtime (agent.runtime_id) and
-- ClaimTaskForRuntime only returns tasks for that runtime. The pool model
-- lets a task declare scheduling requirements (runtime_selector) and lets any
-- healthy runtime in the target pool claim it. Both sides are additive and
-- default-preserving:
--
--   - agent_runtime.pool/labels/capabilities describe what a runtime can run.
--     'default' keeps every existing runtime in one implicit pool, so
--     deployments that never configure pools see no behavior change.
--   - agent_runtime.max_concurrency caps how many pool tasks a runtime may
--     hold at once; per-agent max_concurrent_tasks is untouched.
--   - agent_task_queue.pool + runtime_selector are NULL for every existing
--     row, which preserves the legacy static-binding claim path exactly:
--     a task only enters pool scheduling when a caller opts in by setting
--     them at enqueue time.
--
-- No foreign keys or cascades per repo migration rules; pool/labels are
-- plain text/JSONB so new capabilities require zero schema changes.
ALTER TABLE agent_runtime
    ADD COLUMN IF NOT EXISTS pool TEXT NOT NULL DEFAULT 'default',
    ADD COLUMN IF NOT EXISTS labels JSONB NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS capabilities JSONB NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS max_concurrency INT NOT NULL DEFAULT 2;

ALTER TABLE agent_task_queue
    ADD COLUMN IF NOT EXISTS runtime_selector JSONB,
    ADD COLUMN IF NOT EXISTS pool TEXT;

-- Pool tasks carry no static runtime binding: they declare pool/runtime_selector
-- and are assigned a runtime only at claim time, so runtime_id must be
-- nullable. In main this nullability arrived with migration 251 (agent unbind);
-- v0.4.1 predates 251 and still has runtime_id NOT NULL, so the pool feature
-- needs it dropped here.
ALTER TABLE agent_task_queue
    ALTER COLUMN runtime_id DROP NOT NULL;

-- Same 251 nullability for the agent side: a pool-scheduled agent is described
-- by its runtime's pool membership, and the W6 fixture models excluded agents
-- as unbound (runtime_id NULL). The Go model already treats agent.runtime_id as
-- pgtype.UUID (nullable), so this catalog change matches the code that already
-- exists. agent_task_queue.agent_id stays NOT NULL — a pool task always targets
-- a concrete agent.
ALTER TABLE agent
    ALTER COLUMN runtime_id DROP NOT NULL;
