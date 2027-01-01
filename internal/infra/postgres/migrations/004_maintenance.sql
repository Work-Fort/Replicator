-- +goose Up
CREATE TABLE IF NOT EXISTS maintenance_intervals (
    id      BIGSERIAL PRIMARY KEY,
    hours   INTEGER NOT NULL,
    set_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS maintenance_records (
    id         BIGSERIAL PRIMARY KEY,
    done_at    TIMESTAMPTZ NOT NULL,
    lifetime_s BIGINT NOT NULL,
    basis      TEXT NOT NULL DEFAULT 'live',
    note       TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS maintenance_reminders (
    mark_h     INTEGER NOT NULL,
    record_id  BIGINT NOT NULL DEFAULT 0,
    lifetime_s BIGINT NOT NULL,
    notified   BOOLEAN NOT NULL DEFAULT FALSE,
    posted_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (record_id, mark_h)
);

-- +goose Down
DROP TABLE IF EXISTS maintenance_reminders;
DROP TABLE IF EXISTS maintenance_records;
DROP TABLE IF EXISTS maintenance_intervals;
