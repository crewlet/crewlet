-- The copy of each harness file a running job has saved, as its box holds it
-- (internal/executordomain's harnesssaved.go, ADR-0211).
--
-- WHO HAS TO AGREE ON IT: every data node, identically, as 0229 says of the
-- set's other tables: a save writes its rows in the record that writes the files,
-- so the job's next save, and its final take, on whichever node, compare the box
-- with what the job saved last rather than with what its launch restored.
-- `launch` is the job's launch; `base` the box's copy as JSON
-- (executorkeep.FileBase), empty for a file the box no longer holds; `stored` the
-- digest the set's file had once the save landed, empty for none; `refused` the
-- digest of a text of the job's another's stood in the place of, which is left
-- beside the set once and never again, but where `unkept` is 1, for a text kept
-- nowhere for want of room alone; `since` the position the job had a text of the
-- file by, 0 where its launch gave it one, so a person's delete before it is of
-- another run's note; `saved_at` the
-- record's broker instant and `version` its packed position. A job's rows go with
-- its final take, or once they are past the operation ledger's horizon, and with
-- the seat.
CREATE TABLE executor_harness_saved (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    launch       TEXT    NOT NULL,
    path         TEXT    NOT NULL,
    base         TEXT    NOT NULL,
    stored       TEXT    NOT NULL,
    refused      TEXT    NOT NULL,
    unkept       INTEGER NOT NULL,
    since        INTEGER NOT NULL,
    saved_at     INTEGER NOT NULL,
    version      INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness, launch, path)
);

-- How many runs were shown a text kept beside the set and ended without merging
-- it: past executorkeep.HarnessUnmergedRuns no launch shows it any more.
ALTER TABLE executor_harness_unmerged ADD COLUMN shown INTEGER NOT NULL DEFAULT 0;

-- Where a person last deleted a file of a set, and an entry of one: a job launched
-- before that and not told of it writes back no note it had there, whoever has written
-- the file again since. `file` and `entry` are the packed position of each delete, 0
-- for none, and `at` the newer one's broker instant, by which a row goes once it is
-- past the operation ledger's horizon, or past what a set keeps, and with the seat.
CREATE TABLE executor_harness_deletes (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    path         TEXT    NOT NULL,
    file         INTEGER NOT NULL,
    entry        INTEGER NOT NULL,
    at           INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness, path)
);
