-- W11: two-layer runtime labelling — runtime kind + business labels.
--
-- runtime_kind is the execution-channel type: 'cli' means the daemon spawns
-- the agent process locally and is the ONLY executable kind today; 'server'
-- and 'rest_agent' are reserved placeholders for the P2 server-side agent
-- work and must not be treated as schedulable execution channels until then.
--
-- business_labels is the server-owned business-attribute layer. It is written
-- only through PATCH /api/runtimes/{id} — daemon register/heartbeat never
-- touch it — and at match time it is merged on top of agent_runtime.labels
-- (the daemon-owned machine attributes) via poolsched.MergedLabels, with the
-- business attribute winning on a key conflict.
ALTER TABLE agent_runtime
  ADD COLUMN IF NOT EXISTS runtime_kind TEXT NOT NULL DEFAULT 'cli'
    CHECK (runtime_kind IN ('cli','server','rest_agent')),
  ADD COLUMN IF NOT EXISTS business_labels JSONB NOT NULL DEFAULT '{}';
