-- +goose Up
CREATE TABLE IF NOT EXISTS maintenance_intervals (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    hours   INTEGER NOT NULL,
    set_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS maintenance_records (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    done_at    TEXT NOT NULL,
    lifetime_s INTEGER NOT NULL,
    basis      TEXT NOT NULL DEFAULT 'live',
    note       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS maintenance_reminders (
    mark_h     INTEGER NOT NULL,
    record_id  INTEGER NOT NULL DEFAULT 0,
    lifetime_s INTEGER NOT NULL,
    notified   INTEGER NOT NULL DEFAULT 0,
    posted_at  TEXT NOT NULL,
    PRIMARY KEY (record_id, mark_h)
);

-- +goose Down
DROP TABLE IF EXISTS maintenance_reminders;
DROP TABLE IF EXISTS maintenance_records;
DROP TABLE IF EXISTS maintenance_intervals;
