BEGIN;

ALTER TABLE builds DROP CONSTRAINT builds_check;
ALTER TABLE builds ADD CONSTRAINT builds_failed_service_check CHECK (
    failed_service IS NULL OR (
        status IN ('running', 'failed')
        AND (config_snapshot->'services' ? failed_service) IS TRUE
        AND pipeline_runs ? failed_service
        AND NOT (image_digests ? failed_service)
    )
);

COMMIT;
