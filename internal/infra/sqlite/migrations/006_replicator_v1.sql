-- +goose Up
-- Every record belongs to a printer. The records of 001-005 are of the one
-- printer there was, whose ID the database did not know: they get the
-- reserved ID prt_legacy_default, which the daemon changes to the printer's
-- own ID before it serves anything (ResolvePrimaryPrinter). A database without
-- records gets no such printer.

CREATE TABLE printers (
    printer_id   TEXT NOT NULL PRIMARY KEY,
    display_name TEXT NOT NULL DEFAULT '',
    driver       TEXT NOT NULL DEFAULT 'elegoo_cc2',
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);

-- The daemon's own printer: one row at most. It is never guessed from the
-- rows of printers.
CREATE TABLE daemon_identity (
    id                 INTEGER PRIMARY KEY CHECK (id = 1),
    primary_printer_id TEXT NOT NULL REFERENCES printers(printer_id)
        CHECK (primary_printer_id <> 'prt_legacy_default')
);

INSERT INTO printers (printer_id, created_at, updated_at)
SELECT 'prt_legacy_default', strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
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

-- SQLite cannot change a table's keys, so each is made again and its rows
-- copied. The AUTOINCREMENT counters are carried over: they can be ahead of the
-- highest number in the table, where rows were deleted.
DROP INDEX idx_state_transitions_entity;
DROP INDEX idx_lifetime_jobs_end;

ALTER TABLE spools RENAME TO spools_old;
CREATE TABLE spools (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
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
    PRIMARY KEY (printer_id, canvas_id, tray_id)
);
INSERT INTO spools (printer_id, canvas_id, tray_id, present, material, color, name, brand, capacity_g, used_g, estimated_g, finished, low_notified, updated_at)
SELECT 'prt_legacy_default', canvas_id, tray_id, present, material, color, name, brand, capacity_g, used_g, estimated_g, finished, low_notified, updated_at FROM spools_old;
DROP TABLE spools_old;

ALTER TABLE print_tally RENAME TO print_tally_old;
CREATE TABLE print_tally (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    job        TEXT NOT NULL DEFAULT '',
    filename   TEXT NOT NULL DEFAULT '',
    total_g    REAL NOT NULL DEFAULT 0,
    filaments  INTEGER NOT NULL DEFAULT 0,
    progress   INTEGER NOT NULL DEFAULT 0,
    canvas_id  INTEGER NOT NULL DEFAULT 0,
    tray_id    INTEGER NOT NULL DEFAULT -1,
    ended      INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (printer_id)
);
INSERT INTO print_tally (printer_id, job, filename, total_g, filaments, progress, canvas_id, tray_id, ended, updated_at)
SELECT 'prt_legacy_default', job, filename, total_g, filaments, progress, canvas_id, tray_id, ended, updated_at FROM print_tally_old;
DROP TABLE print_tally_old;

ALTER TABLE spool_changes RENAME TO spool_changes_old;
CREATE TABLE spool_changes (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    id         TEXT NOT NULL,
    job        TEXT NOT NULL DEFAULT '',
    exception  INTEGER NOT NULL DEFAULT 0,
    canvas_id  INTEGER NOT NULL DEFAULT 0,
    from_tray  INTEGER NOT NULL DEFAULT -1,
    to_tray    INTEGER NOT NULL DEFAULT -1,
    state      INTEGER NOT NULL DEFAULT 0,
    reason     TEXT NOT NULL DEFAULT '',
    used_g     REAL NOT NULL DEFAULT 0,
    capacity_g REAL NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (printer_id, id)
);
INSERT INTO spool_changes (printer_id, seq, id, job, exception, canvas_id, from_tray, to_tray, state, reason, used_g, capacity_g, created_at, updated_at)
SELECT 'prt_legacy_default', seq, id, job, exception, canvas_id, from_tray, to_tray, state, reason, used_g, capacity_g, created_at, updated_at FROM spool_changes_old;
DELETE FROM sqlite_sequence WHERE name = 'spool_changes';
INSERT INTO sqlite_sequence (name, seq) SELECT 'spool_changes', seq FROM sqlite_sequence WHERE name = 'spool_changes_old';
DROP TABLE spool_changes_old;

ALTER TABLE state_transitions RENAME TO state_transitions_old;
CREATE TABLE state_transitions (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    entity_type TEXT NOT NULL,
    entity_id   TEXT NOT NULL,
    from_state  TEXT NOT NULL,
    to_state    TEXT NOT NULL,
    trigger     TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    actor_subject TEXT NOT NULL DEFAULT '',
    actor_type    TEXT NOT NULL DEFAULT '',
    metadata_json TEXT NOT NULL DEFAULT ''
);
INSERT INTO state_transitions (printer_id, id, entity_type, entity_id, from_state, to_state, trigger, created_at)
SELECT 'prt_legacy_default', id, entity_type, entity_id, from_state, to_state, trigger, created_at FROM state_transitions_old;
DELETE FROM sqlite_sequence WHERE name = 'state_transitions';
INSERT INTO sqlite_sequence (name, seq) SELECT 'state_transitions', seq FROM sqlite_sequence WHERE name = 'state_transitions_old';
DROP TABLE state_transitions_old;

ALTER TABLE lifetime_baselines RENAME TO lifetime_baselines_old;
CREATE TABLE lifetime_baselines (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    baseline_s  INTEGER NOT NULL,
    verified_at TEXT NOT NULL,
    created_at  TEXT NOT NULL
);
INSERT INTO lifetime_baselines (printer_id, id, baseline_s, verified_at, created_at)
SELECT 'prt_legacy_default', id, baseline_s, verified_at, created_at FROM lifetime_baselines_old;
DELETE FROM sqlite_sequence WHERE name = 'lifetime_baselines';
INSERT INTO sqlite_sequence (name, seq) SELECT 'lifetime_baselines', seq FROM sqlite_sequence WHERE name = 'lifetime_baselines_old';
DROP TABLE lifetime_baselines_old;

ALTER TABLE lifetime_jobs RENAME TO lifetime_jobs_old;
CREATE TABLE lifetime_jobs (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    task_id     TEXT NOT NULL,
    name        TEXT NOT NULL DEFAULT '',
    begin_time  INTEGER NOT NULL,
    end_time    INTEGER NOT NULL,
    duration_s  INTEGER NOT NULL,
    status      INTEGER NOT NULL DEFAULT 0,
    recorded_at TEXT NOT NULL,
    PRIMARY KEY (printer_id, task_id)
);
INSERT INTO lifetime_jobs (printer_id, task_id, name, begin_time, end_time, duration_s, status, recorded_at)
SELECT 'prt_legacy_default', task_id, name, begin_time, end_time, duration_s, status, recorded_at FROM lifetime_jobs_old;
DROP TABLE lifetime_jobs_old;

ALTER TABLE lifetime_milestones RENAME TO lifetime_milestones_old;
CREATE TABLE lifetime_milestones (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    hours      INTEGER NOT NULL,
    total_s    INTEGER NOT NULL,
    notified   INTEGER NOT NULL DEFAULT 0,
    reached_at TEXT NOT NULL,
    PRIMARY KEY (printer_id, hours)
);
INSERT INTO lifetime_milestones (printer_id, hours, total_s, notified, reached_at)
SELECT 'prt_legacy_default', hours, total_s, notified, reached_at FROM lifetime_milestones_old;
DROP TABLE lifetime_milestones_old;

ALTER TABLE maintenance_intervals RENAME TO maintenance_intervals_old;
CREATE TABLE maintenance_intervals (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    hours   INTEGER NOT NULL,
    set_at  TEXT NOT NULL
);
INSERT INTO maintenance_intervals (printer_id, id, hours, set_at)
SELECT 'prt_legacy_default', id, hours, set_at FROM maintenance_intervals_old;
DELETE FROM sqlite_sequence WHERE name = 'maintenance_intervals';
INSERT INTO sqlite_sequence (name, seq) SELECT 'maintenance_intervals', seq FROM sqlite_sequence WHERE name = 'maintenance_intervals_old';
DROP TABLE maintenance_intervals_old;

ALTER TABLE maintenance_records RENAME TO maintenance_records_old;
CREATE TABLE maintenance_records (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    done_at    TEXT NOT NULL,
    lifetime_s INTEGER NOT NULL,
    basis      TEXT NOT NULL DEFAULT 'live',
    note       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
INSERT INTO maintenance_records (printer_id, id, done_at, lifetime_s, basis, note, created_at)
SELECT 'prt_legacy_default', id, done_at, lifetime_s, basis, note, created_at FROM maintenance_records_old;
DELETE FROM sqlite_sequence WHERE name = 'maintenance_records';
INSERT INTO sqlite_sequence (name, seq) SELECT 'maintenance_records', seq FROM sqlite_sequence WHERE name = 'maintenance_records_old';
DROP TABLE maintenance_records_old;

ALTER TABLE maintenance_reminders RENAME TO maintenance_reminders_old;
CREATE TABLE maintenance_reminders (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    mark_h     INTEGER NOT NULL,
    record_id  INTEGER NOT NULL DEFAULT 0,
    lifetime_s INTEGER NOT NULL,
    notified   INTEGER NOT NULL DEFAULT 0,
    posted_at  TEXT NOT NULL,
    PRIMARY KEY (printer_id, record_id, mark_h)
);
INSERT INTO maintenance_reminders (printer_id, mark_h, record_id, lifetime_s, notified, posted_at)
SELECT 'prt_legacy_default', mark_h, record_id, lifetime_s, notified, posted_at FROM maintenance_reminders_old;
DROP TABLE maintenance_reminders_old;

ALTER TABLE maintenance_log RENAME TO maintenance_log_old;
CREATE TABLE maintenance_log (
    printer_id TEXT NOT NULL REFERENCES printers(printer_id),
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    done_at    TEXT NOT NULL,
    lifetime_s INTEGER NOT NULL,
    basis      TEXT NOT NULL DEFAULT 'live',
    task       TEXT NOT NULL,
    note       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
INSERT INTO maintenance_log (printer_id, id, done_at, lifetime_s, basis, task, note, created_at)
SELECT 'prt_legacy_default', id, done_at, lifetime_s, basis, task, note, created_at FROM maintenance_log_old;
DELETE FROM sqlite_sequence WHERE name = 'maintenance_log';
INSERT INTO sqlite_sequence (name, seq) SELECT 'maintenance_log', seq FROM sqlite_sequence WHERE name = 'maintenance_log_old';
DROP TABLE maintenance_log_old;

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

ALTER TABLE spools RENAME TO spools_old;
CREATE TABLE spools (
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
INSERT INTO spools (canvas_id, tray_id, present, material, color, name, brand, capacity_g, used_g, estimated_g, finished, low_notified, updated_at)
SELECT canvas_id, tray_id, present, material, color, name, brand, capacity_g, used_g, estimated_g, finished, low_notified, updated_at FROM spools_old;
DROP TABLE spools_old;

ALTER TABLE print_tally RENAME TO print_tally_old;
CREATE TABLE print_tally (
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
INSERT INTO print_tally (id, job, filename, total_g, filaments, progress, canvas_id, tray_id, ended, updated_at)
SELECT 1, job, filename, total_g, filaments, progress, canvas_id, tray_id, ended, updated_at FROM print_tally_old;
DROP TABLE print_tally_old;

ALTER TABLE spool_changes RENAME TO spool_changes_old;
CREATE TABLE spool_changes (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    id         TEXT NOT NULL,
    job        TEXT NOT NULL DEFAULT '',
    exception  INTEGER NOT NULL DEFAULT 0,
    canvas_id  INTEGER NOT NULL DEFAULT 0,
    from_tray  INTEGER NOT NULL DEFAULT -1,
    to_tray    INTEGER NOT NULL DEFAULT -1,
    state      INTEGER NOT NULL DEFAULT 0,
    reason     TEXT NOT NULL DEFAULT '',
    used_g     REAL NOT NULL DEFAULT 0,
    capacity_g REAL NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (id)
);
INSERT INTO spool_changes (seq, id, job, exception, canvas_id, from_tray, to_tray, state, reason, used_g, capacity_g, created_at, updated_at)
SELECT seq, id, job, exception, canvas_id, from_tray, to_tray, state, reason, used_g, capacity_g, created_at, updated_at FROM spool_changes_old;
DELETE FROM sqlite_sequence WHERE name = 'spool_changes';
INSERT INTO sqlite_sequence (name, seq) SELECT 'spool_changes', seq FROM sqlite_sequence WHERE name = 'spool_changes_old';
DROP TABLE spool_changes_old;

ALTER TABLE state_transitions RENAME TO state_transitions_old;
CREATE TABLE state_transitions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    entity_type TEXT NOT NULL,
    entity_id   TEXT NOT NULL,
    from_state  TEXT NOT NULL,
    to_state    TEXT NOT NULL,
    trigger     TEXT NOT NULL,
    created_at  TEXT NOT NULL
);
INSERT INTO state_transitions (id, entity_type, entity_id, from_state, to_state, trigger, created_at)
SELECT id, entity_type, entity_id, from_state, to_state, trigger, created_at FROM state_transitions_old;
DELETE FROM sqlite_sequence WHERE name = 'state_transitions';
INSERT INTO sqlite_sequence (name, seq) SELECT 'state_transitions', seq FROM sqlite_sequence WHERE name = 'state_transitions_old';
DROP TABLE state_transitions_old;

ALTER TABLE lifetime_baselines RENAME TO lifetime_baselines_old;
CREATE TABLE lifetime_baselines (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    baseline_s  INTEGER NOT NULL,
    verified_at TEXT NOT NULL,
    created_at  TEXT NOT NULL
);
INSERT INTO lifetime_baselines (id, baseline_s, verified_at, created_at)
SELECT id, baseline_s, verified_at, created_at FROM lifetime_baselines_old;
DELETE FROM sqlite_sequence WHERE name = 'lifetime_baselines';
INSERT INTO sqlite_sequence (name, seq) SELECT 'lifetime_baselines', seq FROM sqlite_sequence WHERE name = 'lifetime_baselines_old';
DROP TABLE lifetime_baselines_old;

ALTER TABLE lifetime_jobs RENAME TO lifetime_jobs_old;
CREATE TABLE lifetime_jobs (
    task_id     TEXT NOT NULL,
    name        TEXT NOT NULL DEFAULT '',
    begin_time  INTEGER NOT NULL,
    end_time    INTEGER NOT NULL,
    duration_s  INTEGER NOT NULL,
    status      INTEGER NOT NULL DEFAULT 0,
    recorded_at TEXT NOT NULL,
    PRIMARY KEY (task_id)
);
INSERT INTO lifetime_jobs (task_id, name, begin_time, end_time, duration_s, status, recorded_at)
SELECT task_id, name, begin_time, end_time, duration_s, status, recorded_at FROM lifetime_jobs_old;
DROP TABLE lifetime_jobs_old;

ALTER TABLE lifetime_milestones RENAME TO lifetime_milestones_old;
CREATE TABLE lifetime_milestones (
    hours      INTEGER NOT NULL,
    total_s    INTEGER NOT NULL,
    notified   INTEGER NOT NULL DEFAULT 0,
    reached_at TEXT NOT NULL,
    PRIMARY KEY (hours)
);
INSERT INTO lifetime_milestones (hours, total_s, notified, reached_at)
SELECT hours, total_s, notified, reached_at FROM lifetime_milestones_old;
DROP TABLE lifetime_milestones_old;

ALTER TABLE maintenance_intervals RENAME TO maintenance_intervals_old;
CREATE TABLE maintenance_intervals (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    hours   INTEGER NOT NULL,
    set_at  TEXT NOT NULL
);
INSERT INTO maintenance_intervals (id, hours, set_at)
SELECT id, hours, set_at FROM maintenance_intervals_old;
DELETE FROM sqlite_sequence WHERE name = 'maintenance_intervals';
INSERT INTO sqlite_sequence (name, seq) SELECT 'maintenance_intervals', seq FROM sqlite_sequence WHERE name = 'maintenance_intervals_old';
DROP TABLE maintenance_intervals_old;

ALTER TABLE maintenance_records RENAME TO maintenance_records_old;
CREATE TABLE maintenance_records (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    done_at    TEXT NOT NULL,
    lifetime_s INTEGER NOT NULL,
    basis      TEXT NOT NULL DEFAULT 'live',
    note       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
INSERT INTO maintenance_records (id, done_at, lifetime_s, basis, note, created_at)
SELECT id, done_at, lifetime_s, basis, note, created_at FROM maintenance_records_old;
DELETE FROM sqlite_sequence WHERE name = 'maintenance_records';
INSERT INTO sqlite_sequence (name, seq) SELECT 'maintenance_records', seq FROM sqlite_sequence WHERE name = 'maintenance_records_old';
DROP TABLE maintenance_records_old;

ALTER TABLE maintenance_reminders RENAME TO maintenance_reminders_old;
CREATE TABLE maintenance_reminders (
    mark_h     INTEGER NOT NULL,
    record_id  INTEGER NOT NULL DEFAULT 0,
    lifetime_s INTEGER NOT NULL,
    notified   INTEGER NOT NULL DEFAULT 0,
    posted_at  TEXT NOT NULL,
    PRIMARY KEY (record_id, mark_h)
);
INSERT INTO maintenance_reminders (mark_h, record_id, lifetime_s, notified, posted_at)
SELECT mark_h, record_id, lifetime_s, notified, posted_at FROM maintenance_reminders_old;
DROP TABLE maintenance_reminders_old;

ALTER TABLE maintenance_log RENAME TO maintenance_log_old;
CREATE TABLE maintenance_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    done_at    TEXT NOT NULL,
    lifetime_s INTEGER NOT NULL,
    basis      TEXT NOT NULL DEFAULT 'live',
    task       TEXT NOT NULL,
    note       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
INSERT INTO maintenance_log (id, done_at, lifetime_s, basis, task, note, created_at)
SELECT id, done_at, lifetime_s, basis, task, note, created_at FROM maintenance_log_old;
DELETE FROM sqlite_sequence WHERE name = 'maintenance_log';
INSERT INTO sqlite_sequence (name, seq) SELECT 'maintenance_log', seq FROM sqlite_sequence WHERE name = 'maintenance_log_old';
DROP TABLE maintenance_log_old;

CREATE INDEX idx_state_transitions_entity ON state_transitions(entity_type, entity_id);
CREATE INDEX idx_lifetime_jobs_end ON lifetime_jobs(end_time);

DROP TABLE daemon_identity;
DROP TABLE printers;
