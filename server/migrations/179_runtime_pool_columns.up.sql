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
