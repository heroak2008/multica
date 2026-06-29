ALTER TABLE agent ADD COLUMN run_mode TEXT NOT NULL DEFAULT 'daemon';
UPDATE agent SET run_mode = 'server' WHERE remote_server_url IS NOT NULL AND remote_server_url != '';
ALTER TABLE agent ADD CONSTRAINT agent_run_mode_check CHECK (run_mode IN ('daemon', 'server', 'disabled'));
