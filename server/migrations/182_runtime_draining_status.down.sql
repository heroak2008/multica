-- Roll back 182: restore the pre-draining status allowlist.
--
-- Fails closed when any runtime is still draining: rewriting those rows to
-- make the old constraint fit would silently discard an explicit
-- administrative decision ("do not schedule new work here"), and a runtime
-- flipped back to 'online' by the rollback would start claiming tasks its
-- operator just asked it to refuse. Rolling back a database with draining
-- runtimes therefore starts with an explicit undrain
-- (POST /api/runtimes/:id/undrain) or by taking the runtime offline, and
-- only then is this direction safe to run.
DO $$
DECLARE
    draining BIGINT;
BEGIN
    SELECT count(*) INTO draining
    FROM agent_runtime
    WHERE status = 'draining';

    IF draining > 0 THEN
        RAISE EXCEPTION 'cannot roll back 182: % runtime(s) still in draining status', draining
            USING HINT = 'Undrain or offboard those runtimes first; this migration will not discard administrative drain intent.';
    END IF;
END
$$;

ALTER TABLE agent_runtime DROP CONSTRAINT IF EXISTS agent_runtime_status_check;
ALTER TABLE agent_runtime ADD CONSTRAINT agent_runtime_status_check
    CHECK (status IN ('online', 'offline'));
