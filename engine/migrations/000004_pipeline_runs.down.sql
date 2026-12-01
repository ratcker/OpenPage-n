BEGIN;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM builds
        WHERE (SELECT count(*) FROM jsonb_object_keys(pipeline_runs)) > 1
           OR (status <> 'succeeded' AND image_digests <> '{}'::jsonb)
           OR pipeline_run_cleanup->>'frontend' = 'true'
           OR pipeline_run_cleanup->>'backend' = 'true'
    ) THEN
        RAISE EXCEPTION 'cannot restore the old build schema without losing PipelineRuns, partial digests, or cleanup confirmations';
    END IF;
END;
$$;

ALTER TABLE builds ADD COLUMN pipeline_run TEXT;
UPDATE builds
SET pipeline_run = (SELECT value FROM jsonb_each_text(pipeline_runs) LIMIT 1)
WHERE pipeline_runs <> '{}'::jsonb;

ALTER TABLE builds DROP COLUMN pipeline_runs;
ALTER TABLE builds DROP COLUMN pipeline_run_cleanup;
ALTER TABLE builds ALTER COLUMN image_digests DROP NOT NULL;
ALTER TABLE builds ALTER COLUMN image_digests DROP DEFAULT;
UPDATE builds SET image_digests = NULL WHERE status <> 'succeeded';
ALTER TABLE builds ADD CONSTRAINT builds_check
    CHECK ((status = 'succeeded') = (image_digests IS NOT NULL));

COMMIT;
