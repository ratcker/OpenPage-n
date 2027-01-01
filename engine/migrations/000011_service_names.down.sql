BEGIN;

ALTER TABLE builds DROP CONSTRAINT builds_failed_service_check;
ALTER TABLE builds ADD CONSTRAINT builds_check CHECK (
    failed_service IS NULL OR (
        status IN ('running', 'failed')
        AND failed_service IN ('frontend', 'backend')
        AND pipeline_runs ? failed_service
        AND NOT (image_digests ? failed_service)
    )
);

COMMIT;
