-- Queue index for pool task claiming (workbench P1/W6 ClaimPoolTask).
--
-- Pool claiming selects the highest-priority queued task that no runtime has
-- been assigned yet: WHERE status = 'queued' AND runtime_id IS NULL AND
-- pool = $1 ORDER BY priority DESC, created_at ASC. The partial predicate
-- keeps the index bounded by current queue depth — terminal rows accumulate
-- forever but are excluded, mirroring idx_agent_task_queue_claim_candidates
-- (067). 'status' is constant under the predicate, so the key columns carry
-- only pool and the ORDER BY prefix, letting the planner serve the claim as
-- an index-only scan without an extra sort.
-- Single statement per repo rule: concurrent builds cannot run inside a
-- transaction or a multi-command string.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_pool_queued
    ON agent_task_queue (pool, priority DESC, created_at ASC)
    WHERE status = 'queued' AND runtime_id IS NULL;
