-- +goose Up
CREATE TABLE IF NOT EXISTS spools (
    canvas_id    INTEGER NOT NULL,
    tray_id      INTEGER NOT NULL,
    present      BOOLEAN NOT NULL DEFAULT FALSE,
    material     TEXT NOT NULL DEFAULT '',
    color        TEXT NOT NULL DEFAULT '',
    name         TEXT NOT NULL DEFAULT '',
    brand        TEXT NOT NULL DEFAULT '',
    capacity_g   DOUBLE PRECISION NOT NULL DEFAULT 0,
    used_g       DOUBLE PRECISION NOT NULL DEFAULT 0,
    estimated_g  DOUBLE PRECISION NOT NULL DEFAULT 0,
    finished     BOOLEAN NOT NULL DEFAULT FALSE,
    low_notified BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (canvas_id, tray_id)
);

CREATE TABLE IF NOT EXISTS print_tally (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    job        TEXT NOT NULL DEFAULT '',
    filename   TEXT NOT NULL DEFAULT '',
    total_g    DOUBLE PRECISION NOT NULL DEFAULT 0,
    filaments  INTEGER NOT NULL DEFAULT 0,
    progress   INTEGER NOT NULL DEFAULT 0,
    canvas_id  INTEGER NOT NULL DEFAULT 0,
    tray_id    INTEGER NOT NULL DEFAULT -1,
    ended      BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- +goose Down
DROP TABLE IF EXISTS print_tally;
DROP TABLE IF EXISTS spools;
