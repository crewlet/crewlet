-- A text of a seat's harness file that a take could not keep, because another
-- run or a person had changed the file first, is kept beside the set
-- (internal/executordomain's harnessunmerged.go, ADR-0211).
--
-- WHO HAS TO AGREE ON IT: every data node, identically, as 0229 says of the
-- set's other tables: each row is copied from the harness record whose apply left
-- the text out. `digest` is the text's SHA-256 and part of the key, so one text
-- left out twice is one row; `turn_id` the turn that wrote it, whose
-- executor_harness_turns row stays while one of these names it; `kept_at` the
-- record's broker instant and `version` its packed position. The writer bounds a
-- set's (executorkeep.HarnessUnmergedMax). A row goes for a newer one past the
-- bound, once the file says the same, by a person's delete, and with the seat.
CREATE TABLE executor_harness_unmerged (
    agent_handle TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    path         TEXT    NOT NULL,
    digest       TEXT    NOT NULL,
    kind         TEXT    NOT NULL,
    size         INTEGER NOT NULL,
    content      TEXT    NOT NULL,
    turn_id      TEXT    NOT NULL,
    kept_at      INTEGER NOT NULL,
    version      INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, harness, path, digest)
);
