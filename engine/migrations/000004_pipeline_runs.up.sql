BEGIN;

-- The old field cannot identify a service when a snapshot contains two.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM builds
        WHERE pipeline_run IS NOT NULL
          AND (SELECT count(*) FROM jsonb_object_keys(config_snapshot->'services')) <> 1
    ) THEN
        RAISE EXCEPTION 'cannot assign legacy pipeline_run to a service; resolve ambiguous builds before migration';
    END IF;
END;
$$;

ALTER TABLE builds
    ADD COLUMN pipeline_runs JSONB NOT NULL DEFAULT '{}'::jsonb
        CHECK (jsonb_typeof(pipeline_runs) = 'object'),
    ADD COLUMN pipeline_run_cleanup JSONB NOT NULL DEFAULT '{}'::jsonb
        CHECK (jsonb_typeof(pipeline_run_cleanup) = 'object');

UPDATE builds
SET pipeline_runs = jsonb_build_object(
    (SELECT service FROM jsonb_object_keys(config_snapshot->'services') AS service LIMIT 1),
    pipeline_run
),
    pipeline_run_cleanup = jsonb_build_object(
        (SELECT service FROM jsonb_object_keys(config_snapshot->'services') AS service LIMIT 1),
        false
    )
WHERE pipeline_run IS NOT NULL;

ALTER TABLE builds DROP COLUMN pipeline_run;
ALTER TABLE builds DROP CONSTRAINT builds_check;
UPDATE builds SET image_digests = '{}'::jsonb WHERE image_digests IS NULL;
ALTER TABLE builds ALTER COLUMN image_digests SET DEFAULT '{}'::jsonb;
ALTER TABLE builds ALTER COLUMN image_digests SET NOT NULL;

COMMIT;
