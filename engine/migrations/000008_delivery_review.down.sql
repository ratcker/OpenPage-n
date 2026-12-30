BEGIN;

-- Перед откатом нужно разрешить все случаи review. В прежней схеме только одна
-- доставка может находиться в состоянии publishing.
ALTER TABLE deliveries
    DROP CONSTRAINT deliveries_status_check,
    ADD CONSTRAINT deliveries_status_check CHECK (
        status IN ('pending', 'publishing', 'published', 'superseded')
    );

DROP INDEX deliveries_review;

COMMIT;
