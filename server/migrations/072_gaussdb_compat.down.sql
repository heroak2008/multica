-- 072_gaussdb_compat.down.sql: Rollback GaussDB compatibility changes.

-- 1. Restore pgcrypto and drop our wrapper.
CREATE EXTENSION IF NOT EXISTS pgcrypto;
DROP FUNCTION IF EXISTS gen_random_uuid;

-- 2. Restore partial unique index on agent_task_queue.
DROP INDEX IF EXISTS idx_one_pending_task_per_issue;
CREATE UNIQUE INDEX idx_one_pending_task_per_issue
    ON agent_task_queue (issue_id)
    WHERE status IN ('queued', 'dispatched');

-- 3. Restore partial indexes on attachment.
DROP INDEX IF EXISTS idx_attachment_issue;
DROP INDEX IF EXISTS idx_attachment_comment;
CREATE INDEX IF NOT EXISTS idx_attachment_issue ON attachment(issue_id) WHERE issue_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_attachment_comment ON attachment(comment_id) WHERE comment_id IS NOT NULL;

-- 4. Restore partial index on routine(managed).
DROP INDEX IF EXISTS idx_routine_managed_workspace;
CREATE INDEX IF NOT EXISTS idx_routine_managed_workspace ON routine(workspace_id) WHERE managed = TRUE;

-- 5. Restore partial indexes on routine_trigger.
DROP INDEX IF EXISTS idx_routine_trigger_schedule_due;
DROP INDEX IF EXISTS idx_routine_trigger_installation_id;
CREATE INDEX IF NOT EXISTS idx_routine_trigger_schedule_due ON routine_trigger(next_run_at)
    WHERE trigger_type = 'schedule'
      AND enabled = TRUE
      AND next_run_at IS NOT NULL
      AND (max_runs IS NULL OR successful_runs_count < max_runs);
CREATE INDEX IF NOT EXISTS idx_routine_trigger_installation_id ON routine_trigger(installation_id)
    WHERE installation_id IS NOT NULL;

-- 6. Restore partial index on routine_trigger_token_draft.
DROP INDEX IF EXISTS idx_routine_trigger_token_draft_active;
CREATE INDEX IF NOT EXISTS idx_routine_trigger_token_draft_active
    ON routine_trigger_token_draft(workspace_id, created_by_id, created_at DESC)
    WHERE consumed_at IS NULL;
