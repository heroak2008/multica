-- Roll back 343: drop the Runtime Pool scheduling columns.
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
        RAISE EXCEPTION 'cannot roll back 343: % task(s) still carry pool scheduling fields', pooled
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
