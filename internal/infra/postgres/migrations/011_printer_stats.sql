-- +goose Up
-- The statistics of each printer (workfort.replicator.v1, stats.proto). Nothing of
-- before is counted up: what is not known stays NULL, and never becomes 0.

-- Whom a print is for, as an OpenID Connect issuer vouched for them: only ever a
-- person. The name is one that is safe to show, '' where there is none.
ALTER TABLE print_jobs ADD COLUMN person_issuer TEXT NOT NULL DEFAULT '';
ALTER TABLE print_jobs ADD COLUMN person_subject TEXT NOT NULL DEFAULT '';
ALTER TABLE print_jobs ADD COLUMN person_name TEXT NOT NULL DEFAULT '';
-- When the printer began and ended the print, in microseconds since 1970, UTC.
-- NULL: it never began, or that is not known.
ALTER TABLE print_jobs ADD COLUMN started_us BIGINT;
ALTER TABLE print_jobs ADD COLUMN ended_us BIGINT;
ALTER TABLE print_jobs ADD COLUMN duration_s BIGINT;
-- The last layer that the printer reported, 0 where that is not known.
ALTER TABLE print_jobs ADD COLUMN last_layer INTEGER NOT NULL DEFAULT 0;
CREATE INDEX idx_print_jobs_started ON print_jobs(printer_id, started_us) WHERE started_us IS NOT NULL;

-- Since when each number is counted, and the filament of all prints, whatever
-- becomes of the spools. NULL: not counted yet.
CREATE TABLE printer_stats (
    printer_id           TEXT NOT NULL PRIMARY KEY REFERENCES printers(printer_id)
        CHECK (printer_id <> 'prt_legacy_default'),
    prints_since_us      BIGINT, -- every print that began since is known, from the printer's history
    queue_since_us       BIGINT, -- the prints of the queue have their times and people
    filament_total_g     DOUBLE PRECISION CHECK (filament_total_g >= 0),
    filament_since_us    BIGINT,
    CHECK ((filament_total_g IS NULL) = (filament_since_us IS NULL))
);

-- Where the filament of one print of the queue went, in grams. Not readable: its
-- G-code says too little, and it counts nowhere.
CREATE TABLE print_filament (
    job_id     TEXT NOT NULL PRIMARY KEY REFERENCES print_jobs(job_id),
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    readable   BOOLEAN NOT NULL,
    part_g     DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (part_g >= 0),
    supports_g DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (supports_g >= 0),
    failed_g   DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (failed_g >= 0),
    purge_g    DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (purge_g >= 0)
);
CREATE INDEX idx_print_filament_printer ON print_filament(printer_id);

-- +goose Down
-- The statistics are dropped. The jobs, the history and the spools stay.
DROP TABLE print_filament;
DROP TABLE printer_stats;
DROP INDEX idx_print_jobs_started;
ALTER TABLE print_jobs DROP COLUMN last_layer;
ALTER TABLE print_jobs DROP COLUMN duration_s;
ALTER TABLE print_jobs DROP COLUMN ended_us;
ALTER TABLE print_jobs DROP COLUMN started_us;
ALTER TABLE print_jobs DROP COLUMN person_name;
ALTER TABLE print_jobs DROP COLUMN person_subject;
ALTER TABLE print_jobs DROP COLUMN person_issuer;
