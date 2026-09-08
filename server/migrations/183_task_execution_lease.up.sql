-- Task execution lease (workbench P1/W4), gated at runtime by the
-- MULTICA_LEASE_V2 feature flag.
--
-- lease_expires_at / lease_owner_runtime_id close the post-start liveness
-- gap: a claiming runtime takes a short (120s) execution lease at claim time
-- and renews it every ~30s for the whole dispatched→running lifetime. The
-- sweeper fails non-terminal rows whose lease lapsed
-- (failure_reason='lease_expired') and hands them to the existing
-- attempt/max_attempts retry machinery.
--
-- Additive and NULLable: existing rows keep NULL, which the sweeper's lease
-- branch ignores, so flag-off behavior is byte-identical to today. No
-- foreign keys per repo migration rules — the owner runtime id is advisory
-- and lease writes/reads are serialized by the task row's own status
-- transitions.
ALTER TABLE agent_task_queue
    ADD COLUMN IF NOT EXISTS lease_expires_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS lease_owner_runtime_id UUID;
