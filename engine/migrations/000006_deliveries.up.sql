BEGIN;

CREATE TABLE deliveries (
    id UUID PRIMARY KEY,
    build_id UUID NOT NULL UNIQUE REFERENCES builds (id),
    status TEXT NOT NULL CHECK (status IN ('pending', 'publishing', 'published', 'superseded')),
    attempts BIGINT NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    attempt_id UUID,
    last_error TEXT,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ,
    CHECK ((attempts = 0) = (attempt_id IS NULL)),
    CHECK (status NOT IN ('publishing', 'published') OR attempts > 0),
    CHECK ((status = 'published') = (published_at IS NOT NULL))
);

CREATE UNIQUE INDEX deliveries_single_publishing ON deliveries ((true)) WHERE status = 'publishing';
CREATE INDEX deliveries_pending_order ON deliveries (next_attempt_at, created_at, id) WHERE status = 'pending';

COMMIT;
