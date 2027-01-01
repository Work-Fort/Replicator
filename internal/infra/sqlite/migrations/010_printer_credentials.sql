-- +goose Up
-- The access codes that were changed through the API, encrypted (AES-256-GCM) with
-- a key that is not in the database: kid names it. One that is here is used in place
-- of the configured one. Never of a bridged printer.
CREATE TABLE printer_credentials (
    printer_id TEXT NOT NULL PRIMARY KEY REFERENCES printers(printer_id)
        CHECK (printer_id <> 'prt_legacy_default'),
    kid        TEXT NOT NULL CHECK (kid <> ''),
    nonce      BLOB NOT NULL CHECK (length(nonce) = 12),
    ciphertext BLOB NOT NULL CHECK (length(ciphertext) > 16),
    updated_at TEXT NOT NULL
);

-- +goose Down
-- The changed access codes are dropped: the configured one is used again.
DROP TABLE printer_credentials;
