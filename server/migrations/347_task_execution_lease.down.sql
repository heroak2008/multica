-- Rollback for 347_task_execution_lease. No guard needed: with the columns
-- gone the sweeper's lease branch is compiled out together with this rollback
-- (the MULTICA_LEASE_V2 flag must be off / binary rolled back first), and the
-- system falls back to the pre-existing prepare-lease + wall-clock timeout
-- semantics — no data worth preserving lives in these columns.
ALTER TABLE agent_task_queue
    DROP COLUMN IF EXISTS lease_expires_at,
    DROP COLUMN IF EXISTS lease_owner_runtime_id;
