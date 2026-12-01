BEGIN;

DROP INDEX projects_deletion_queue;

ALTER TABLE projects
    DROP CONSTRAINT projects_deletion_state_check,
    DROP COLUMN lifecycle,
    DROP COLUMN cleanup_step,
    DROP COLUMN deletion_requested_at,
    DROP COLUMN deletion_completed_at;

COMMIT;
