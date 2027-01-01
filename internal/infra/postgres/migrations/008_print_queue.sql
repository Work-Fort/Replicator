-- +goose Up
-- The print queues (workfort.replicator.v1, queue.proto), and the issuer of an
-- actor in the audit log: a subject is unique only together with it.

ALTER TABLE state_transitions ADD COLUMN actor_issuer TEXT NOT NULL DEFAULT '';

-- What only ever grows, for each printer. No number is given twice, also not
-- after a restart.
CREATE TABLE printer_queue_state (
    printer_id            TEXT NOT NULL PRIMARY KEY REFERENCES printers(printer_id)
        CHECK (printer_id <> 'prt_legacy_default'),
    queue_version         BIGINT NOT NULL DEFAULT 1 CHECK (queue_version >= 1),
    connection_generation BIGINT NOT NULL DEFAULT 0 CHECK (connection_generation >= 0),
    pause_generation      BIGINT NOT NULL DEFAULT 0 CHECK (pause_generation >= 0)
);

CREATE TABLE print_jobs (
    job_id                TEXT COLLATE "C" NOT NULL PRIMARY KEY,
    printer_id            TEXT NOT NULL REFERENCES printers(printer_id)
        CHECK (printer_id <> 'prt_legacy_default'),
    position              INTEGER NOT NULL, -- from 1, the head; 0: ended
    status                TEXT NOT NULL CHECK (status IN ('queued', 'awaiting_confirmation', 'dispatching',
        'printing', 'paused', 'completed', 'failed', 'cancelled', 'dispatch_unknown')),
    source_artifact_id    TEXT NOT NULL DEFAULT '', -- '': not known
    printable_artifact_id TEXT NOT NULL,
    printable_sha256      TEXT NOT NULL,
    options_json          TEXT NOT NULL,
    options_hash          TEXT NOT NULL,
    created_by            TEXT NOT NULL,
    created_us            BIGINT NOT NULL, -- microseconds since 1970, UTC
    updated_us            BIGINT NOT NULL,
    dispatch_fence_reason TEXT NOT NULL DEFAULT '',
    attempt_id            TEXT NOT NULL DEFAULT '',
    printer_job_uuid      TEXT NOT NULL DEFAULT '',
    reconciled_no_id      BOOLEAN NOT NULL DEFAULT FALSE,
    pause_generation      BIGINT NOT NULL DEFAULT 0,
    pause_conn_gen        BIGINT NOT NULL DEFAULT 0,
    pause_consumed        BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK ((position = 0) = (status IN ('completed', 'failed', 'cancelled'))),
    CHECK ((dispatch_fence_reason <> '') = (status = 'dispatch_unknown'))
);
CREATE INDEX idx_print_jobs_queue ON print_jobs(printer_id, position);
CREATE INDEX idx_print_jobs_ended ON print_jobs(printer_id, updated_us DESC, job_id);
CREATE INDEX idx_print_jobs_uuid ON print_jobs(printer_id, printer_job_uuid) WHERE printer_job_uuid <> '';
-- Never more than one start or print per printer.
CREATE UNIQUE INDEX idx_print_jobs_running ON print_jobs(printer_id)
    WHERE status IN ('dispatching', 'printing', 'paused', 'dispatch_unknown');

-- The token is a secret: only its digest is here.
CREATE TABLE confirmation_challenges (
    token_sha256          TEXT NOT NULL PRIMARY KEY CHECK (LENGTH(token_sha256) = 64),
    printer_id            TEXT NOT NULL REFERENCES printers(printer_id),
    job_id                TEXT COLLATE "C" NOT NULL REFERENCES print_jobs(job_id),
    queue_version         BIGINT NOT NULL,
    connection_generation BIGINT NOT NULL,
    printable_sha256      TEXT NOT NULL,
    options_hash          TEXT NOT NULL,
    bound_human_issuer    TEXT NOT NULL CHECK (bound_human_issuer <> ''),
    bound_human_subject   TEXT NOT NULL CHECK (bound_human_subject <> ''),
    expires_us            BIGINT NOT NULL,
    state                 TEXT NOT NULL CHECK (state IN ('active', 'used', 'replaced', 'invalidated', 'expired'))
);
CREATE UNIQUE INDEX idx_confirmation_challenges_active ON confirmation_challenges(printer_id) WHERE state = 'active';

-- +goose Down
-- The queues and who vouched for an actor are dropped.
DROP TABLE confirmation_challenges;
DROP TABLE print_jobs;
DROP TABLE printer_queue_state;
ALTER TABLE state_transitions DROP COLUMN actor_issuer;
