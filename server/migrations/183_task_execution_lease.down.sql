-- Roll back 183: drop the execution-lease columns.
--
-- Fails closed when any non-terminal task still holds an execution lease:
-- dropping the columns would erase the only post-start liveness signal for
-- dispatched/running tasks, so an orphaned task could pin a runtime slot
-- until the coarse wall-clock backstop fires. Terminal rows may keep
-- historical lease values; only in-flight leases block the rollback.
DO $$
DECLARE
    leased BIGINT;
BEGIN
    SELECT count(*) INTO leased
    FROM agent_task_queue
    WHERE lease_expires_at IS NOT NULL
      AND status IN ('queued', 'dispatched', 'running');

    IF leased > 0 THEN
        RAISE EXCEPTION 'cannot roll back 183: % in-flight task(s) still hold an execution lease', leased
            USING HINT = 'Let in-flight tasks complete or fail first; this migration will not erase live lease state.';
    END IF;
END
$$;

ALTER TABLE agent_task_queue
    DROP COLUMN IF EXISTS lease_expires_at,
    DROP COLUMN IF EXISTS lease_owner_runtime_id;
