BEGIN;

ALTER TABLE projects
    ADD COLUMN lifecycle TEXT NOT NULL DEFAULT 'active',
    ADD COLUMN cleanup_step SMALLINT NOT NULL DEFAULT 0,
    ADD COLUMN deletion_requested_at TIMESTAMPTZ,
    ADD COLUMN deletion_completed_at TIMESTAMPTZ,
    ADD CONSTRAINT projects_deletion_state_check CHECK (
        (lifecycle = 'active' AND cleanup_step = 0
         AND deletion_requested_at IS NULL AND deletion_completed_at IS NULL)
        OR
        (lifecycle = 'deleting' AND NOT enabled AND cleanup_step BETWEEN 0 AND 3
         AND deletion_requested_at IS NOT NULL AND deletion_completed_at IS NULL)
        OR
        (lifecycle = 'deleted' AND NOT enabled AND cleanup_step = 4
         AND deletion_requested_at IS NOT NULL AND deletion_completed_at IS NOT NULL)
    );

CREATE INDEX projects_deletion_queue
    ON projects (deletion_requested_at, id) WHERE lifecycle = 'deleting';

COMMIT;
