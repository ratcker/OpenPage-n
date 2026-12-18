BEGIN;
-- Refuse rollback if restoring uniqueness would require losing build history.
ALTER TABLE builds ADD UNIQUE (source_event_id);
DROP INDEX builds_log_expiry;
DROP INDEX builds_history;
DROP INDEX builds_active_event;
ALTER TABLE builds DROP COLUMN sequence, DROP COLUMN attempt, DROP COLUMN ready_at,
    DROP COLUMN diagnostics, DROP COLUMN failure_kind;
COMMIT;
