BEGIN;

ALTER TABLE deliveries
    DROP CONSTRAINT deliveries_status_check,
    ADD CONSTRAINT deliveries_status_check CHECK (
        status IN ('pending', 'publishing', 'published', 'superseded')
        OR (status = 'review' AND attempts > 0 AND last_error IS NOT NULL)
    );

CREATE INDEX deliveries_review ON deliveries (build_id) WHERE status = 'review';

COMMIT;
