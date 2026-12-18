BEGIN;
ALTER TABLE builds
    DROP CONSTRAINT builds_source_event_id_key,
    ADD COLUMN sequence integer NOT NULL DEFAULT 1 CHECK (sequence > 0),
    ADD COLUMN attempt smallint NOT NULL DEFAULT 1 CHECK (attempt BETWEEN 1 AND 3),
    ADD COLUMN ready_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN diagnostics jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(diagnostics) = 'object'),
    ADD COLUMN failure_kind text CHECK (failure_kind IN ('transient','permanent','unknown')),
    ADD UNIQUE (source_event_id, sequence);
CREATE UNIQUE INDEX builds_active_event ON builds (source_event_id) WHERE status IN ('pending','running');
CREATE INDEX builds_history ON builds (project_id, created_at DESC);
CREATE INDEX builds_log_expiry ON builds (updated_at) WHERE diagnostics <> '{}' AND status IN ('failed','succeeded');
COMMIT;
