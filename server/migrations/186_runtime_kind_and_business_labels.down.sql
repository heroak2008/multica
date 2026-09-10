-- Roll back 186: drop runtime_kind and business_labels from agent_runtime.
--
-- Fails closed while any runtime carries operator intent these columns hold:
-- a non-'cli' runtime_kind or a non-empty business_labels document would be
-- silently discarded by the DROP, and the W5 matcher reads business_labels
-- (merged over labels) when scheduling pool tasks. A database that never
-- used W11 (all rows on the defaults) rolls back cleanly.
DO $$
DECLARE
    non_default BIGINT;
BEGIN
    SELECT count(*) INTO non_default
    FROM agent_runtime
    WHERE runtime_kind <> 'cli' OR business_labels <> '{}'::jsonb;

    IF non_default > 0 THEN
        RAISE EXCEPTION 'cannot roll back 186: % runtime(s) still carry a non-cli runtime_kind or non-empty business_labels', non_default
            USING HINT = 'Clear business_labels (PATCH an empty object) and reset runtime_kind to ''cli'' first; this migration will not discard operator-set business attributes.';
    END IF;
END
$$;

ALTER TABLE agent_runtime
    DROP COLUMN IF EXISTS runtime_kind,
    DROP COLUMN IF EXISTS business_labels;
