-- +goose Up
CREATE TABLE IF NOT EXISTS spool_changes (
    seq        BIGSERIAL PRIMARY KEY,
    id         TEXT NOT NULL UNIQUE,
    job        TEXT NOT NULL DEFAULT '',
    exception  INTEGER NOT NULL DEFAULT 0,
    canvas_id  INTEGER NOT NULL DEFAULT 0,
    from_tray  INTEGER NOT NULL DEFAULT -1,
    to_tray    INTEGER NOT NULL DEFAULT -1,
    state      INTEGER NOT NULL DEFAULT 0,
    reason     TEXT NOT NULL DEFAULT '',
    used_g     DOUBLE PRECISION NOT NULL DEFAULT 0,
    capacity_g DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS state_transitions (
    id          BIGSERIAL PRIMARY KEY,
    entity_type TEXT NOT NULL,
    entity_id   TEXT NOT NULL,
    from_state  TEXT NOT NULL,
    to_state    TEXT NOT NULL,
    trigger     TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_state_transitions_entity ON state_transitions(entity_type, entity_id);

-- +goose Down
DROP INDEX IF EXISTS idx_state_transitions_entity;
DROP TABLE IF EXISTS state_transitions;
DROP TABLE IF EXISTS spool_changes;
