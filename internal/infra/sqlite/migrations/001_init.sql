-- +goose Up
CREATE TABLE IF NOT EXISTS spools (
    canvas_id    INTEGER NOT NULL,
    tray_id      INTEGER NOT NULL,
    present      INTEGER NOT NULL DEFAULT 0,
    material     TEXT NOT NULL DEFAULT '',
    color        TEXT NOT NULL DEFAULT '',
    name         TEXT NOT NULL DEFAULT '',
    brand        TEXT NOT NULL DEFAULT '',
    capacity_g   REAL NOT NULL DEFAULT 0,
    used_g       REAL NOT NULL DEFAULT 0,
    estimated_g  REAL NOT NULL DEFAULT 0,
    finished     INTEGER NOT NULL DEFAULT 0,
    low_notified INTEGER NOT NULL DEFAULT 0,
    updated_at   TEXT NOT NULL,
    PRIMARY KEY (canvas_id, tray_id)
);

CREATE TABLE IF NOT EXISTS print_tally (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    job        TEXT NOT NULL DEFAULT '',
    filename   TEXT NOT NULL DEFAULT '',
    total_g    REAL NOT NULL DEFAULT 0,
    filaments  INTEGER NOT NULL DEFAULT 0,
    progress   INTEGER NOT NULL DEFAULT 0,
    canvas_id  INTEGER NOT NULL DEFAULT 0,
    tray_id    INTEGER NOT NULL DEFAULT -1,
    ended      INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS print_tally;
DROP TABLE IF EXISTS spools;
