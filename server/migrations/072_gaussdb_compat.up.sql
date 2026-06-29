-- 072_gaussdb_compat: SQL compatibility layer for GaussDB/openGauss.
-- This migration makes the database schema compatible with openGauss while
-- remaining backward-compatible with PostgreSQL.

-- 1. Replace pgcrypto's gen_random_uuid() with a pure-SQL implementation
--    that needs no extensions. All ~40 tables with DEFAULT gen_random_uuid()
--    will use this wrapper transparently.
CREATE OR REPLACE FUNCTION gen_random_uuid() RETURNS uuid AS $$
DECLARE
    hex_str text;
BEGIN
    hex_str := md5(random()::text || clock_timestamp()::text);
    RETURN (substr(hex_str,  1, 8) || '-' ||
            substr(hex_str,  9, 4) || '-4' ||
            substr(hex_str, 13, 3) || '-' ||
            substr(hex_str, 17, 4) || '-' ||
            substr(hex_str, 21, 12))::uuid;
END;
$$ LANGUAGE plpgsql;

-- pgcrypto is no longer needed.
DROP EXTENSION IF EXISTS pgcrypto;

-- 2. Replace partial unique index on agent_task_queue with a functional
--    unique index. openGauss does not support WHERE on CREATE INDEX.
--    The expression evaluates to issue_id only when status is pending;
--    NULLs are not considered equal by UNIQUE, so this preserves the
--    "at most one pending task per issue" invariant.
DROP INDEX IF EXISTS idx_one_pending_task_per_issue;
CREATE UNIQUE INDEX idx_one_pending_task_per_issue
    ON agent_task_queue ((CASE WHEN status IN ('queued', 'dispatched') THEN issue_id END));

-- 3. Replace partial indexes on attachment with unconditional indexes.
DROP INDEX IF EXISTS idx_attachment_issue;
DROP INDEX IF EXISTS idx_attachment_comment;
CREATE INDEX IF NOT EXISTS idx_attachment_issue ON attachment(issue_id);
CREATE INDEX IF NOT EXISTS idx_attachment_comment ON attachment(comment_id);

-- 4. Replace partial index on routine(managed) with a two-column index.
DROP INDEX IF EXISTS idx_routine_managed_workspace;
CREATE INDEX IF NOT EXISTS idx_routine_managed_workspace ON routine(workspace_id, managed);

-- 5. Replace partial indexes on routine_trigger (schedule_due, installation_id)
--    with unconditional equivalents.
DROP INDEX IF EXISTS idx_routine_trigger_schedule_due;
CREATE INDEX IF NOT EXISTS idx_routine_trigger_schedule_due
    ON routine_trigger(next_run_at, trigger_type, enabled);

DROP INDEX IF EXISTS idx_routine_trigger_installation_id;
CREATE INDEX IF NOT EXISTS idx_routine_trigger_installation_id
    ON routine_trigger(installation_id);

-- 6. Replace partial index on routine_trigger_token_draft with unconditional index.
DROP INDEX IF EXISTS idx_routine_trigger_token_draft_active;
CREATE INDEX IF NOT EXISTS idx_routine_trigger_token_draft_active
    ON routine_trigger_token_draft(workspace_id, created_by_id, created_at DESC);
