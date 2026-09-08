-- Runtime health extension (W3): add 'draining' to agent_runtime.status.
--
-- 'draining' is the administrative "finish what you have, take nothing new"
-- state set by POST /api/runtimes/:id/drain. It is deliberately a persisted
-- status (not derived) because it must survive daemon restarts and must not
-- be overwritten by the heartbeat/register write paths, which now guard on
-- it. 'busy' is NOT added here: it is a pure read-side derivation
-- (occupancy >= max_concurrency) with no persisted value, so the CHECK stays
-- at exactly the states a writer may legitimately store.
--
-- NOT VALID + VALIDATE keeps the ACCESS EXCLUSIVE lock instantaneous;
-- existing rows all carry 'online' or 'offline', so validation is a
-- formality.
ALTER TABLE agent_runtime DROP CONSTRAINT IF EXISTS agent_runtime_status_check;
ALTER TABLE agent_runtime ADD CONSTRAINT agent_runtime_status_check
    CHECK (status IN ('online', 'offline', 'draining')) NOT VALID;
ALTER TABLE agent_runtime VALIDATE CONSTRAINT agent_runtime_status_check;
