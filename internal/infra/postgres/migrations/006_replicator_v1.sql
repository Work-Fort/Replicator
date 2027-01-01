-- +goose Up
-- Every record belongs to a printer. The records of 001-005 are of the one
-- printer there was, whose ID the database did not know: they get the
-- reserved ID prt_legacy_default, which the daemon changes to the printer's
-- own ID before it serves anything (ResolvePrimaryPrinter). A database without
-- records gets no such printer.

CREATE TABLE printers (
    printer_id   TEXT PRIMARY KEY,
    display_name TEXT NOT NULL DEFAULT '',
    driver       TEXT NOT NULL DEFAULT 'elegoo_cc2',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- The daemon's own printer: one row at most. It is never guessed from the
-- rows of printers.
CREATE TABLE daemon_identity (
    id                 INTEGER PRIMARY KEY CHECK (id = 1),
    primary_printer_id TEXT NOT NULL REFERENCES printers(printer_id)
        CHECK (primary_printer_id <> 'prt_legacy_default')
);

INSERT INTO printers (printer_id, created_at, updated_at)
SELECT 'prt_legacy_default', NOW(), NOW()
WHERE EXISTS (SELECT 1 FROM spools)
   OR EXISTS (SELECT 1 FROM print_tally)
   OR EXISTS (SELECT 1 FROM spool_changes)
   OR EXISTS (SELECT 1 FROM state_transitions)
   OR EXISTS (SELECT 1 FROM lifetime_baselines)
   OR EXISTS (SELECT 1 FROM lifetime_jobs)
   OR EXISTS (SELECT 1 FROM lifetime_milestones)
   OR EXISTS (SELECT 1 FROM maintenance_intervals)
   OR EXISTS (SELECT 1 FROM maintenance_records)
   OR EXISTS (SELECT 1 FROM maintenance_reminders)
   OR EXISTS (SELECT 1 FROM maintenance_log);

-- The columns are added and the keys changed in place, so the sequences stay
-- as they are.
ALTER TABLE spools ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE spools SET printer_id = 'prt_legacy_default';
ALTER TABLE spools ALTER COLUMN printer_id SET NOT NULL;
ALTER TABLE spools DROP CONSTRAINT spools_pkey;
ALTER TABLE spools ADD PRIMARY KEY (printer_id, canvas_id, tray_id);

ALTER TABLE print_tally ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE print_tally SET printer_id = 'prt_legacy_default';
ALTER TABLE print_tally ALTER COLUMN printer_id SET NOT NULL;
ALTER TABLE print_tally DROP COLUMN id; -- and with it the key and the check
ALTER TABLE print_tally ADD PRIMARY KEY (printer_id);

ALTER TABLE spool_changes ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE spool_changes SET printer_id = 'prt_legacy_default';
ALTER TABLE spool_changes ALTER COLUMN printer_id SET NOT NULL;
ALTER TABLE spool_changes DROP CONSTRAINT spool_changes_id_key;
ALTER TABLE spool_changes ADD CONSTRAINT spool_changes_printer_id_id_key UNIQUE (printer_id, id);

ALTER TABLE state_transitions ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE state_transitions SET printer_id = 'prt_legacy_default';
ALTER TABLE state_transitions ALTER COLUMN printer_id SET NOT NULL;
ALTER TABLE state_transitions ADD COLUMN actor_subject TEXT NOT NULL DEFAULT '';
ALTER TABLE state_transitions ADD COLUMN actor_type TEXT NOT NULL DEFAULT '';
ALTER TABLE state_transitions ADD COLUMN metadata_json TEXT NOT NULL DEFAULT '';

ALTER TABLE lifetime_baselines ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE lifetime_baselines SET printer_id = 'prt_legacy_default';
ALTER TABLE lifetime_baselines ALTER COLUMN printer_id SET NOT NULL;

ALTER TABLE lifetime_jobs ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE lifetime_jobs SET printer_id = 'prt_legacy_default';
ALTER TABLE lifetime_jobs ALTER COLUMN printer_id SET NOT NULL;
ALTER TABLE lifetime_jobs DROP CONSTRAINT lifetime_jobs_pkey;
ALTER TABLE lifetime_jobs ADD PRIMARY KEY (printer_id, task_id);

ALTER TABLE lifetime_milestones ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE lifetime_milestones SET printer_id = 'prt_legacy_default';
ALTER TABLE lifetime_milestones ALTER COLUMN printer_id SET NOT NULL;
ALTER TABLE lifetime_milestones DROP CONSTRAINT lifetime_milestones_pkey;
ALTER TABLE lifetime_milestones ADD PRIMARY KEY (printer_id, hours);

ALTER TABLE maintenance_intervals ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE maintenance_intervals SET printer_id = 'prt_legacy_default';
ALTER TABLE maintenance_intervals ALTER COLUMN printer_id SET NOT NULL;

ALTER TABLE maintenance_records ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE maintenance_records SET printer_id = 'prt_legacy_default';
ALTER TABLE maintenance_records ALTER COLUMN printer_id SET NOT NULL;

ALTER TABLE maintenance_reminders ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE maintenance_reminders SET printer_id = 'prt_legacy_default';
ALTER TABLE maintenance_reminders ALTER COLUMN printer_id SET NOT NULL;
ALTER TABLE maintenance_reminders DROP CONSTRAINT maintenance_reminders_pkey;
ALTER TABLE maintenance_reminders ADD PRIMARY KEY (printer_id, record_id, mark_h);

ALTER TABLE maintenance_log ADD COLUMN printer_id TEXT REFERENCES printers(printer_id);
UPDATE maintenance_log SET printer_id = 'prt_legacy_default';
ALTER TABLE maintenance_log ALTER COLUMN printer_id SET NOT NULL;

DROP INDEX idx_state_transitions_entity;
DROP INDEX idx_lifetime_jobs_end;
CREATE INDEX idx_spool_changes_printer ON spool_changes(printer_id, seq DESC);
CREATE INDEX idx_state_transitions_entity ON state_transitions(printer_id, entity_type, entity_id);
CREATE INDEX idx_lifetime_baselines_printer ON lifetime_baselines(printer_id, id DESC);
CREATE INDEX idx_lifetime_jobs_end ON lifetime_jobs(printer_id, end_time);
CREATE INDEX idx_maintenance_intervals_printer ON maintenance_intervals(printer_id, id DESC);
CREATE INDEX idx_maintenance_records_printer ON maintenance_records(printer_id, id DESC);
CREATE INDEX idx_maintenance_log_printer ON maintenance_log(printer_id, done_at DESC, id DESC);

-- +goose Down
-- Back to the schema of 005. The printer's ID and what 005 has no column for
-- (a transition's actor and metadata) are dropped: set printer.id to the same
-- ID before migrating up again.
-- The schema of 005 holds one printer's records. With records of several the
-- constraint fails, and the rollback changes nothing.
CREATE TABLE migration_006_down (
    printers INTEGER NOT NULL,
    CONSTRAINT rollback_needs_records_of_one_printer_only CHECK (printers <= 1)
);
INSERT INTO migration_006_down (printers)
SELECT COUNT(*) FROM (
    SELECT printer_id FROM spools
    UNION SELECT printer_id FROM print_tally
    UNION SELECT printer_id FROM spool_changes
    UNION SELECT printer_id FROM state_transitions
    UNION SELECT printer_id FROM lifetime_baselines
    UNION SELECT printer_id FROM lifetime_jobs
    UNION SELECT printer_id FROM lifetime_milestones
    UNION SELECT printer_id FROM maintenance_intervals
    UNION SELECT printer_id FROM maintenance_records
    UNION SELECT printer_id FROM maintenance_reminders
    UNION SELECT printer_id FROM maintenance_log
) AS owners;
DROP TABLE migration_006_down;

DROP INDEX idx_spool_changes_printer;
DROP INDEX idx_state_transitions_entity;
DROP INDEX idx_lifetime_baselines_printer;
DROP INDEX idx_lifetime_jobs_end;
DROP INDEX idx_maintenance_intervals_printer;
DROP INDEX idx_maintenance_records_printer;
DROP INDEX idx_maintenance_log_printer;

ALTER TABLE spools DROP CONSTRAINT spools_pkey;
ALTER TABLE spools DROP COLUMN printer_id;
ALTER TABLE spools ADD PRIMARY KEY (canvas_id, tray_id);

ALTER TABLE print_tally DROP CONSTRAINT print_tally_pkey;
ALTER TABLE print_tally DROP COLUMN printer_id;
ALTER TABLE print_tally ADD COLUMN id INTEGER NOT NULL DEFAULT 1 CHECK (id = 1);
ALTER TABLE print_tally ALTER COLUMN id DROP DEFAULT;
ALTER TABLE print_tally ADD PRIMARY KEY (id);

ALTER TABLE spool_changes DROP CONSTRAINT spool_changes_printer_id_id_key;
ALTER TABLE spool_changes ADD CONSTRAINT spool_changes_id_key UNIQUE (id);
ALTER TABLE spool_changes DROP COLUMN printer_id;

ALTER TABLE state_transitions DROP COLUMN printer_id;
ALTER TABLE state_transitions DROP COLUMN actor_subject;
ALTER TABLE state_transitions DROP COLUMN actor_type;
ALTER TABLE state_transitions DROP COLUMN metadata_json;

ALTER TABLE lifetime_baselines DROP COLUMN printer_id;

ALTER TABLE lifetime_jobs DROP CONSTRAINT lifetime_jobs_pkey;
ALTER TABLE lifetime_jobs DROP COLUMN printer_id;
ALTER TABLE lifetime_jobs ADD PRIMARY KEY (task_id);

ALTER TABLE lifetime_milestones DROP CONSTRAINT lifetime_milestones_pkey;
ALTER TABLE lifetime_milestones DROP COLUMN printer_id;
ALTER TABLE lifetime_milestones ADD PRIMARY KEY (hours);

ALTER TABLE maintenance_intervals DROP COLUMN printer_id;

ALTER TABLE maintenance_records DROP COLUMN printer_id;

ALTER TABLE maintenance_reminders DROP CONSTRAINT maintenance_reminders_pkey;
ALTER TABLE maintenance_reminders DROP COLUMN printer_id;
ALTER TABLE maintenance_reminders ADD PRIMARY KEY (record_id, mark_h);

ALTER TABLE maintenance_log DROP COLUMN printer_id;

CREATE INDEX idx_state_transitions_entity ON state_transitions(entity_type, entity_id);
CREATE INDEX idx_lifetime_jobs_end ON lifetime_jobs(end_time);

DROP TABLE daemon_identity;
DROP TABLE printers;
