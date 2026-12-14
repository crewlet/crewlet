-- A seat's harness files travel with it (internal/executordomain, record
-- version 16; its package doc, "A seat's harness files").
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EXECUTOR_LOG stream by its one applier, as 0073 states for
-- executor_sessions: a seat's next turn may run on any node, and a person's
-- delete has to stick on every one. Every column is copied from a harness
-- record (put, remove, an apply of a turn's diff, an entry's removal) and the
-- position and broker instant it applied at. The seat's removal deletes them.
--
-- executor_harness_files: one row per (seat, harness, path), the file a
-- harness wrote for its own seat (`kind`: memory, skill or instructions),
-- split into entries by `format`. `digest` is its SHA-256, `size` its length,
-- `kept_bytes` what it costs its set's bound. `content` holds it inline, or is
-- NULL and `object` names the sealed object holding it, the column
-- internal/objstore/references declares (executordomain.HarnessFileReferences),
-- so the collector keeps it while the row names it. `written_by` is the
-- record's actor and `written_at` its broker instant; `version` the record's
-- packed position.
CREATE TABLE executor_harness_files (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    path         TEXT    NOT NULL,
    kind         TEXT    NOT NULL,
    format       TEXT    NOT NULL,
    digest       TEXT    NOT NULL,
    size         INTEGER NOT NULL,
    kept_bytes   INTEGER NOT NULL,
    content      TEXT,
    object       TEXT,
    object_hash  TEXT    NOT NULL DEFAULT '',
    object_size  INTEGER NOT NULL DEFAULT 0,
    content_key  TEXT    NOT NULL DEFAULT '',
    written_by   TEXT    NOT NULL,
    written_at   INTEGER NOT NULL,
    version      INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness, path)
);
CREATE INDEX executor_harness_files_object_idx ON executor_harness_files (object); -- the collector, the audit and the backup

-- executor_harness_entries: one row per entry of a file, keyed as its format
-- keys it (`entry_key`, '' for a file kept whole), naming the turn that wrote
-- it (`turn_id`, '' for an entry a record's actor wrote whole). Each record
-- writing a file replaces its rows.
CREATE TABLE executor_harness_entries (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    path         TEXT    NOT NULL,
    entry_key    TEXT    NOT NULL,
    turn_id      TEXT    NOT NULL DEFAULT '',
    version      INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness, path, entry_key)
);
CREATE INDEX executor_harness_entries_turn_idx ON executor_harness_entries (agent_handle, harness, turn_id); -- whether an entry still names a turn

-- executor_harness_turns: what each turn an entry names had read: `authors`
-- (JSON, at most executorkeep.TurnAuthorsMax), `more_authors` past them,
-- `outside` whether any is outside the company, `web` whether it read web
-- content nothing attributes. It goes once no entry of the set names it.
CREATE TABLE executor_harness_turns (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    turn_id      TEXT    NOT NULL,
    authors      TEXT    NOT NULL DEFAULT '[]',
    more_authors INTEGER NOT NULL DEFAULT 0,
    outside      INTEGER NOT NULL DEFAULT 0,
    web          INTEGER NOT NULL DEFAULT 0,
    at           INTEGER NOT NULL,
    version      INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness, turn_id)
);

-- executor_harness_left_out: what a set's newest apply left out, by the turn
-- whose capture it was: `files` (JSON, executorkeep.LeftOuts' named files) and
-- `more` past them. An apply leaving nothing out deletes the row.
CREATE TABLE executor_harness_left_out (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    turn_id      TEXT    NOT NULL,
    files        TEXT    NOT NULL DEFAULT '[]',
    more         INTEGER NOT NULL DEFAULT 0,
    at           INTEGER NOT NULL,
    version      INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness)
);
