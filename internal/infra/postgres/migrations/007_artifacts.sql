-- +goose Up
-- The files Replicator stores. The bytes are in the artifact storage, under
-- version; this is what is known of them.
CREATE TABLE artifacts (
    artifact_id  TEXT COLLATE "C" NOT NULL PRIMARY KEY,
    printer_id   TEXT REFERENCES printers(printer_id)
        CHECK (printer_id <> 'prt_legacy_default'), -- NULL: belongs to none
    kind         TEXT NOT NULL,
    filename     TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size_bytes   BIGINT NOT NULL CHECK (size_bytes > 0),
    sha256       TEXT NOT NULL,
    version      TEXT NOT NULL UNIQUE,
    created_by   TEXT NOT NULL DEFAULT '',
    created_us   BIGINT NOT NULL, -- microseconds since 1970, UTC
    -- adding: the object is not there yet; live; retired: the object is to be
    -- removed, and then the row.
    state        TEXT NOT NULL CHECK (state IN ('adding', 'live', 'retired'))
);
CREATE INDEX idx_artifacts_list ON artifacts(state, created_us DESC, artifact_id);
CREATE INDEX idx_artifacts_printer ON artifacts(printer_id, state);

-- +goose Down
-- The files stay in the artifact storage.
DROP TABLE artifacts;
