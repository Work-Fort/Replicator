-- +goose Up
CREATE TABLE IF NOT EXISTS lifetime_baselines (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    baseline_s  INTEGER NOT NULL,
    verified_at TEXT NOT NULL,
    created_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS lifetime_jobs (
    task_id     TEXT PRIMARY KEY,
    name        TEXT NOT NULL DEFAULT '',
    begin_time  INTEGER NOT NULL,
    end_time    INTEGER NOT NULL,
    duration_s  INTEGER NOT NULL,
    status      INTEGER NOT NULL DEFAULT 0,
    recorded_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_lifetime_jobs_end ON lifetime_jobs(end_time);

CREATE TABLE IF NOT EXISTS lifetime_milestones (
    hours      INTEGER PRIMARY KEY,
    total_s    INTEGER NOT NULL,
    notified   INTEGER NOT NULL DEFAULT 0,
    reached_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS lifetime_milestones;
DROP INDEX IF EXISTS idx_lifetime_jobs_end;
DROP TABLE IF EXISTS lifetime_jobs;
DROP TABLE IF EXISTS lifetime_baselines;
