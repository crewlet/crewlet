-- What a take left out is kept a row a take (internal/executordomain's
-- apply_harness.go, ADR-0211).
--
-- 0229 keyed executor_harness_left_out (agent_handle, harness), one row a set,
-- replaced or deleted by the set's next apply. A take no node could apply is
-- applied late, or ends unapplied, once its run is gone, so its row here is the
-- only word of what became of it, and the next apply may not take it.
--
-- WHO HAS TO AGREE ON IT: every data node, identically, as 0229 says of the
-- table. `op_id` is the operation of the record that wrote the row, so a record
-- applied again writes the same one, and an apply asked again reads back its
-- own; the rest is as 0229 has it. A set keeps its newest
-- executorkeep.HarnessLeftOutTakes, one for each job: a job's later take drops
-- the row of an earlier one. A take that left nothing out has a row, of no file
-- and none more, only while it is the newest of a set that lists others: with it
-- a reader tells what the seat's newest take left out from what is since past.
-- A seat's removal deletes them all.
--
-- CREATED AGAIN, EMPTY: no release has shipped 0229, and a row of it names no
-- operation to be keyed by. 0229 is not edited, since `schema_migrations` keys
-- on the filename.
DROP TABLE executor_harness_left_out;

CREATE TABLE executor_harness_left_out (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    op_id        TEXT    NOT NULL,
    turn_id      TEXT    NOT NULL,
    files        TEXT    NOT NULL DEFAULT '[]',
    more         INTEGER NOT NULL DEFAULT 0,
    at           INTEGER NOT NULL,
    version      INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness, op_id)
);
CREATE INDEX executor_harness_left_out_newest_idx ON executor_harness_left_out (agent_handle, harness, version); -- a set's takes, the newest first

-- What a late apply is of. A capture that waited lands as if it had when it was
-- filed, so a set's rows say the instant each was last changed AS OF: a late
-- record's filing (its `as_of`), any other record's own broker instant. A maximum
-- on a file, over the records that wrote it, and on a turn, over its records;
-- never lowered. 0 is the row's own `written_at` or `at`, which is every in-order
-- record's, so a row an older build wrote says the same.
--
-- A FILE REMOVED HAS NO ROW LEFT, so executor_harness_removals keeps the instant
-- each was changed or removed as of, until it is made again. Written by the same
-- records as the files' rows, on every data node alike, and deleted with the seat.
-- NO ROW SAYS UNKNOWN, never "not removed": an older build that applied the removal
-- wrote none, and a set's are dropped past the operation ledger's horizon and past
-- executorkeep.HarnessSetMaxRemovals. A late record is stamped at executor record
-- version 26, which an older build retains.
ALTER TABLE executor_harness_files ADD COLUMN as_of INTEGER NOT NULL DEFAULT 0;
ALTER TABLE executor_harness_turns ADD COLUMN as_of INTEGER NOT NULL DEFAULT 0;

CREATE TABLE executor_harness_removals (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    path         TEXT    NOT NULL,
    as_of        INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness, path)
);
