-- Task execution lease (workbench P1/W4), gated at runtime by the
-- MULTICA_LEASE_V2 feature flag. Today only prepare_lease_expires_at
-- (migration 124) exists: it protects the dispatched→started window while the
-- daemon resolves startup inputs, and StartAgentTask clears it — after
-- StartTask a task provokes liveness only via the daemon-wide runtime
-- heartbeat, so a partitioned-but-"online" daemon can pin a task until the
-- coarse wall-clock backstop fires.
--
-- lease_expires_at / lease_owner_runtime_id close that gap: a claiming
-- runtime takes a short (120s) execution lease at claim time and renews it
-- every ~30s for the whole dispatched→running lifetime. The sweeper fails
-- non-terminal rows whose lease lapsed (failure_reason='lease_expired') and
-- hands them to the existing attempt/max_attempts retry machinery.
--
-- Relationship to prepare_lease_expires_at: the prepare lease still owns the
-- pre-start reclaim path (ReclaimStaleDispatchedTaskForRuntime) and is
-- untouched; the execution lease covers the full dispatched/running span and
-- is the only liveness signal once the prepare lease is cleared at StartTask.
--
-- Additive and NULLable: existing rows keep NULL, which the sweeper's lease
-- branch ignores, so flag-off behavior is byte-identical to today. No foreign
-- keys per repo migration rules — the owner runtime id is advisory and lease
-- writes/reads are serialized by the task row's own status transitions.
ALTER TABLE agent_task_queue
    ADD COLUMN IF NOT EXISTS lease_expires_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS lease_owner_runtime_id UUID;
