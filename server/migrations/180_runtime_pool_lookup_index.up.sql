-- Lookup index for pool-aware runtime listing and scheduling candidates.
--
-- The scheduler and the runtimes UI both filter agent_runtime by
-- (workspace_id, pool) and then narrow by health status; that filter runs on
-- every pool claim poll and on every pool view render. All runtimes live in
-- the implicit 'default' pool until configured, so a plain (not partial)
-- index keeps the legacy "list runtimes of a workspace" path covered too.
-- Single statement per repo rule: concurrent builds cannot run inside a
-- transaction or a multi-command string.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_runtime_pool_status
    ON agent_runtime (workspace_id, pool, status);
