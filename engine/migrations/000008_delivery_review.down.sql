BEGIN;

-- Resolve outstanding reviews before downgrading. Several uncertain attempts
-- cannot all be represented by the single publishing slot in the old schema.
ALTER TABLE deliveries
    DROP CONSTRAINT deliveries_status_check,
    ADD CONSTRAINT deliveries_status_check CHECK (
        status IN ('pending', 'publishing', 'published', 'superseded')
    );

DROP INDEX deliveries_review;

COMMIT;
