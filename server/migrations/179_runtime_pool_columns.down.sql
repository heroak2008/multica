-- Roll back 179: drop the Runtime Pool scheduling columns.
--
-- Fails closed when any task already participates in pool scheduling: those
-- rows depend on agent_runtime.pool for placement, and dropping the columns
-- would strand them in 'queued' with no runtime able to claim them. Legacy
-- statically-bound tasks (runtime_selector IS NULL) never touch these
-- columns, so a database that never opted into pools rolls back cleanly.
DO $$
DECLARE
    pooled BIGINT;
BEGIN
    SELECT count(*) INTO pooled
    FROM agent_task_queue
    WHERE runtime_selector IS NOT NULL OR pool IS NOT NULL;

    IF pooled > 0 THEN
        RAISE EXCEPTION 'cannot roll back 179: % task(s) still carry pool scheduling fields', pooled
            USING HINT = 'Requeue or complete pooled tasks and clear runtime_selector/pool first; this migration will not discard scheduling intent.';
    END IF;
END
$$;

ALTER TABLE agent_task_queue
    DROP COLUMN IF EXISTS runtime_selector,
    DROP COLUMN IF EXISTS pool;

ALTER TABLE agent_runtime
    DROP COLUMN IF EXISTS pool,
    DROP COLUMN IF EXISTS labels,
    DROP COLUMN IF EXISTS capabilities,
    DROP COLUMN IF EXISTS max_concurrency;

-- runtime_id nullability is only exercised by pool tasks (runtime_id NULL with
-- pool/runtime_selector set) or unbound agents; the guard above refuses to roll
-- back when any pool task exists. Restoring NOT NULL here can only run when
-- every remaining row still carries a runtime.
ALTER TABLE agent_task_queue
    ALTER COLUMN runtime_id SET NOT NULL;

ALTER TABLE agent
    ALTER COLUMN runtime_id SET NOT NULL;
