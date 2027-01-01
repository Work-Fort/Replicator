-- +goose Up
CREATE TABLE IF NOT EXISTS maintenance_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    done_at    TEXT NOT NULL,
    lifetime_s INTEGER NOT NULL,
    basis      TEXT NOT NULL DEFAULT 'live',
    task       TEXT NOT NULL,
    note       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS maintenance_log;
