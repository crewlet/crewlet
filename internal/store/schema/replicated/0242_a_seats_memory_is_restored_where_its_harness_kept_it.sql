-- A seat's memory is restored where its harness said it kept it: a run whose
-- harness kept a memory directory elsewhere than its launch placed it (a
-- setting the box could not read moved it) records that place, and the seat's
-- next launch restores the set there too (internal/sandbox/executor's
-- memoryplace.go; executordomain record version 24).
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EXECUTOR_LOG stream by its one applier, as 0229 states for the
-- seat's harness files: a seat's next launch may run on any node. Every column
-- is copied from a harness apply's `placed` and the position and broker
-- instant it applied at. A person's delete (`harness_unplace`) or the seat's
-- removal deletes a row. It names no object, so internal/objstore/references
-- declares none of its columns.
--
-- executor_harness_places: one row per (seat, harness, dir), `dir` a memory
-- directory's path as the set stores it, `place` where its harness kept it,
-- relative to the box's home, by the turn whose take said so (`turn_id`), whose
-- provenance row executor_harness_turns keeps while a place names it. Replaced
-- only by an apply naming another place.
--
-- NO BACKFILL: no record written before this build places a directory.
CREATE TABLE executor_harness_places (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    dir          TEXT    NOT NULL,
    place        TEXT    NOT NULL,
    turn_id      TEXT    NOT NULL,
    at           INTEGER NOT NULL,
    version      INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness, dir)
);
