-- +goose Up
CREATE TABLE IF NOT EXISTS lifetime_baselines (
    id          BIGSERIAL PRIMARY KEY,
    baseline_s  BIGINT NOT NULL,
    verified_at TIMESTAMPTZ NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS lifetime_jobs (
    task_id     TEXT PRIMARY KEY,
    name        TEXT NOT NULL DEFAULT '',
    begin_time  BIGINT NOT NULL,
    end_time    BIGINT NOT NULL,
    duration_s  BIGINT NOT NULL,
    status      INTEGER NOT NULL DEFAULT 0,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_lifetime_jobs_end ON lifetime_jobs(end_time);

CREATE TABLE IF NOT EXISTS lifetime_milestones (
    hours      INTEGER PRIMARY KEY,
    total_s    BIGINT NOT NULL,
    notified   BOOLEAN NOT NULL DEFAULT FALSE,
    reached_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- +goose Down
DROP TABLE IF EXISTS lifetime_milestones;
DROP INDEX IF EXISTS idx_lifetime_jobs_end;
DROP TABLE IF EXISTS lifetime_jobs;
DROP TABLE IF EXISTS lifetime_baselines;
