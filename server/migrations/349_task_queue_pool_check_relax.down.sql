-- Roll back 349: restore the pre-pool CHECK allowlist and the manifest's
-- NOT NULL runtime_id.
--
-- Fails closed when any queued pool task is still waiting for a runtime, the
-- same stance as 341/346: rewriting those rows (dropping pool, or stamping a
-- runtime they were never claimed by) would either discard the scheduling
-- intent a user expressed or fake a binding the scheduler never made. A
-- runtime_id assigned by hand would send the task to a machine that never
-- asked for it; a cleared pool column would strand the row in 'queued' with
-- NULL runtime_id AND NULL pool — a shape the old CHECK rejects, so the
-- restored constraint would throw on the very rows this rollback just
-- mangled. Rolling back a database that still has unclaimed pool tasks
-- therefore starts with letting them be claimed (or cancelling them), and
-- only then is this direction safe to run.
--
-- The manifest nullability is restored only after the guard passes: by then
-- every surviving pool task carries a runtime, so re-pinning
-- manifest.runtime_id's NOT NULL cannot trip on a NULL recorded for a task
-- that was still queued. A manifest row whose runtime was NULL because the
-- task was cancelled before ever being claimed would still block the restore
-- — that is correct, because the same row is exactly the evidence the
-- operator must inspect before discarding the pool schema.
--
-- The guard aborts before any DDL runs; the restored constraint is a second
-- line of defence that would reject the same rows on its own.
DO $$
DECLARE
    pooled_pending BIGINT;
    manifest_missing_runtime BIGINT;
BEGIN
    SELECT count(*) INTO pooled_pending
    FROM agent_task_queue
    WHERE pool IS NOT NULL
      AND runtime_id IS NULL
      AND completed_at IS NULL;

    IF pooled_pending > 0 THEN
        RAISE EXCEPTION 'cannot roll back 349: % unclaimed pool task(s) still queued without a runtime', pooled_pending
            USING HINT = 'Let those tasks be claimed, cancel them, or otherwise settle them first; this migration will not rewrite scheduling state.';
    END IF;

    SELECT count(*) INTO manifest_missing_runtime
    FROM plugin_execution_manifest
    WHERE runtime_id IS NULL;

    IF manifest_missing_runtime > 0 THEN
        RAISE EXCEPTION 'cannot roll back 349: % plugin execution manifest row(s) have a NULL runtime_id', manifest_missing_runtime
            USING HINT = 'Those rows belong to pool tasks that never reached a runtime; resolve them before restoring the NOT NULL.';
    END IF;
END
$$;

ALTER TABLE agent_task_queue DROP CONSTRAINT IF EXISTS agent_task_queue_active_requires_runtime;
ALTER TABLE agent_task_queue ADD CONSTRAINT agent_task_queue_active_requires_runtime
    CHECK (runtime_id IS NOT NULL OR completed_at IS NOT NULL)
    NOT VALID;

ALTER TABLE plugin_execution_manifest ALTER COLUMN runtime_id SET NOT NULL;
