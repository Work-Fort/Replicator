-- +goose Up
CREATE TABLE IF NOT EXISTS maintenance_log (
    id         BIGSERIAL PRIMARY KEY,
    done_at    TIMESTAMPTZ NOT NULL,
    lifetime_s BIGINT NOT NULL,
    basis      TEXT NOT NULL DEFAULT 'live',
    task       TEXT NOT NULL,
    note       TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- +goose Down
DROP TABLE IF EXISTS maintenance_log;
