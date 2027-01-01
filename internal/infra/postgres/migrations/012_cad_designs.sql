-- +goose Up
-- The live CAD designs. document is the design as it is after step, and is what
-- counts: the browsers only show it. A design whose port is not 0 may still be known
-- to Pylon, so nothing else may listen there. No token is ever stored.
CREATE TABLE cad_designs (
    id               TEXT NOT NULL PRIMARY KEY,
    title            TEXT NOT NULL,
    channel_id       TEXT NOT NULL,
    live_design_id   TEXT NOT NULL,
    message_id       BIGINT NOT NULL,
    endpoint_id      TEXT NOT NULL,
    preview_ref      TEXT NOT NULL,
    host             TEXT NOT NULL,
    port             INTEGER NOT NULL,
    owner_issuer     TEXT NOT NULL CHECK (owner_issuer <> ''),
    owner_subject    TEXT NOT NULL CHECK (owner_subject <> ''),
    live             BOOLEAN NOT NULL,
    generation       BIGINT NOT NULL CHECK (generation > 0),
    writer_type      TEXT NOT NULL CHECK (writer_type IN ('', 'agent', 'human')),
    writer_issuer    TEXT NOT NULL,
    writer_subject   TEXT NOT NULL,
    writer_since     TIMESTAMPTZ NOT NULL,
    step             BIGINT NOT NULL CHECK (step >= 0),
    step_digest      TEXT NOT NULL,
    step_result      TEXT NOT NULL,
    document_name    TEXT NOT NULL,
    document         TEXT NOT NULL,
    resume           TEXT NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL,
    updated_at       TIMESTAMPTZ NOT NULL
);
CREATE INDEX cad_designs_open ON cad_designs (id) WHERE live OR port <> 0;

-- What a person saved of one.
CREATE TABLE cad_checkpoints (
    id               TEXT NOT NULL PRIMARY KEY,
    design_id        TEXT NOT NULL REFERENCES cad_designs(id),
    step             BIGINT NOT NULL,
    document_name    TEXT NOT NULL,
    document         TEXT NOT NULL,
    saved_by_issuer  TEXT NOT NULL,
    saved_by_subject TEXT NOT NULL CHECK (saved_by_subject <> ''),
    saved_by_type    TEXT NOT NULL CHECK (saved_by_type = 'human'),
    created_at       TIMESTAMPTZ NOT NULL,
    UNIQUE (design_id, step)
);

-- +goose Down
-- The designs and what was saved of them are dropped.
DROP TABLE cad_checkpoints;
DROP TABLE cad_designs;
