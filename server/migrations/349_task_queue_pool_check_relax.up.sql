-- Task queue pool CHECK relaxation (workbench P1/W6).
--
-- Migration 251's CHECK agent_task_queue_active_requires_runtime says every
-- ACTIVE task must carry a runtime: (runtime_id IS NOT NULL) OR
-- (completed_at IS NOT NULL). That invariant predates pool scheduling (W1) and
-- now contradicts it: a pool task carries runtime_selector/pool instead of a
-- static agent.runtime_id binding, so before any runtime claims it the row is
-- queued with runtime_id NULL — exactly the shape the CHECK rejects. Migration
-- 343 could not create such rows at all; W6's ClaimPoolTask needs them to
-- exist.
--
-- The relaxation adds exactly one disjunct: pool IS NOT NULL. A row that
-- declared pool scheduling is ACTIVE-by-construction until it terminates —
-- the pool column is its liveness basis, the same role runtime_id plays for a
-- statically bound task. Legacy-shaped rows (pool NULL) are unaffected, so
-- the invariant migration 251 was written for — a non-terminal row must never
-- lose its runtime silently — keeps holding for every pre-pool path.
--
-- The same INSERT also trips a second, less visible blocker: trigger
-- trg_agent_task_queue_plugin_execution_manifest (migration 294) pins a
-- plugin_execution_manifest row on every task INSERT and copies
-- NEW.runtime_id into manifest.runtime_id, which is NOT NULL. A pool task has
-- no runtime at enqueue time, so the pin fails with a 23502 before the queue
-- row ever lands. manifest.runtime_id is purely a recording column — the
-- claim-time read path (GetPluginExecutionManifestByTask) joins on
-- plugin_execution_manifest_id and never touches it — so the accurate value
-- for a not-yet-claimed pool task is NULL. Dropping the NOT NULL keeps every
-- legacy row exactly as it was: statically bound tasks still record their
-- runtime. No trigger change is needed — it already copies NEW.runtime_id, so
-- it passes NULL through for a pool task and the real runtime once claimed
-- (the manifest row is pinned once, at INSERT; re-claims do not re-pin).
--
-- Like 341/346, NOT VALID + VALIDATE keeps the ACCESS EXCLUSIVE lock
-- instantaneous (no full-table scan under it); existing rows all satisfy the
-- new predicate because the old one is strictly narrower, so validation is a
-- formality. The column nullability change is a catalog-only rewrite.
ALTER TABLE agent_task_queue DROP CONSTRAINT IF EXISTS agent_task_queue_active_requires_runtime;
ALTER TABLE agent_task_queue ADD CONSTRAINT agent_task_queue_active_requires_runtime
    CHECK (runtime_id IS NOT NULL OR completed_at IS NOT NULL OR pool IS NOT NULL)
    NOT VALID;
ALTER TABLE agent_task_queue VALIDATE CONSTRAINT agent_task_queue_active_requires_runtime;

ALTER TABLE plugin_execution_manifest ALTER COLUMN runtime_id DROP NOT NULL;
