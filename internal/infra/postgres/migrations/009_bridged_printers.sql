-- +goose Up
-- The printers that are reached through a bridge, and whose they are. The owner is
-- the identity that the issuer vouched for when the printer was first bridged, and
-- never changes. There is no place here for an address, a serial number or a
-- credential of the printer: they stay on the user's machine.
CREATE TABLE bridged_printers (
    printer_id    TEXT NOT NULL PRIMARY KEY REFERENCES printers(printer_id)
        CHECK (printer_id <> 'prt_legacy_default'),
    owner_issuer  TEXT NOT NULL CHECK (owner_issuer <> ''),
    owner_subject TEXT NOT NULL CHECK (owner_subject <> '')
);

-- +goose Down
-- Whose the printers are is dropped. The printers and their queues stay.
DROP TABLE bridged_printers;
