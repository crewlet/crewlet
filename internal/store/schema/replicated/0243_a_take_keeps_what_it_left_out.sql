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
