-- Sweep index for the W4 execution-lease reaper: every tick scans for
-- non-terminal tasks whose lease lapsed (status IN ('dispatched','running')
-- AND lease_expires_at < now()). The partial predicate matches that query
-- exactly, so terminal rows and flag-off rows (lease IS NULL) stay out of the
-- index and it remains tiny. Single statement per repo rule: concurrent
-- builds cannot run inside a transaction or a multi-command string.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_lease_expiry
    ON agent_task_queue (lease_expires_at)
    WHERE lease_expires_at IS NOT NULL AND status IN ('dispatched', 'running');
