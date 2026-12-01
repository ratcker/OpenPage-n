ALTER TABLE builds ADD COLUMN failed_service TEXT CHECK (
    failed_service IS NULL OR (
        status IN ('running', 'failed')
        AND failed_service IN ('frontend', 'backend')
        AND pipeline_runs ? failed_service
        AND NOT (image_digests ? failed_service)
    )
);
