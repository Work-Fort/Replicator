-- +goose Up
-- The bytes of the stored files, where the artifact storage is the database
-- (artifact.backend: db). Empty with the other storages.
CREATE TABLE artifact_blobs (
    version    TEXT NOT NULL PRIMARY KEY, -- as in artifacts
    area       TEXT NOT NULL CHECK (area IN ('models', 'gcode', 'timelapses', 'snapshots')),
    -- FALSE: an upload on its way, whose size and digest are not known yet.
    committed  BOOLEAN NOT NULL DEFAULT FALSE,
    size_bytes BIGINT NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    sha256     TEXT NOT NULL DEFAULT '',
    created_us BIGINT NOT NULL -- microseconds since 1970, UTC
);
CREATE INDEX idx_artifact_blobs_unfinished ON artifact_blobs(created_us) WHERE NOT committed;

-- In pieces: one value holds 1 GB at most, and is always read and written whole.
CREATE TABLE artifact_blob_chunks (
    version    TEXT NOT NULL REFERENCES artifact_blobs(version) ON DELETE CASCADE,
    start_byte BIGINT NOT NULL CHECK (start_byte >= 0),
    data       BYTEA NOT NULL CHECK (octet_length(data) > 0),
    PRIMARY KEY (version, start_byte)
);

-- What the download links of that storage are signed with. A secret: who has it can
-- make a link to any stored file.
CREATE TABLE artifact_link_keys (
    id         INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    secret     BYTEA NOT NULL CHECK (octet_length(secret) = 32),
    created_us BIGINT NOT NULL
);

-- +goose Down
-- The files that are in the database are lost; their records in artifacts stay.
DROP TABLE artifact_link_keys;
DROP TABLE artifact_blob_chunks;
DROP TABLE artifact_blobs;
