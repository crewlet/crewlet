-- A conversation's box is sealed to the object store when it has to move
-- (ADR-0204): when its next turn lands on another node, or its node needs the
-- room.
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EXECUTOR_LOG stream by its one applier, as 0073 states for
-- executor_sessions: the next turn may launch on any node and restore it.
--
-- executor_box_archives: the sealed archive of the box a turn left, one row
-- beside the turn's executor_sessions row, at most one per turn. It goes with
-- that row's session (every release of it, the retention and the seat's
-- removal), at a restore, at the seat's archive budget, seven days after the
-- log named it and at a change of its seat's setup. `object` is the column
-- internal/objstore/references declares (executordomain.BoxArchiveReferences,
-- EXPENDABLE: kept from collection while named, and nothing else).
-- `base_kind` is `delta` (the box's home less the cached home `base_key`
-- names) or `whole`; `image_id`, `harness` and `cell` are what a restore must
-- match; `setup` the digest of the seat's image and setup steps as the
-- revision stated them; `box_since` the box's first attach, on the attaching
-- node's clock, which a restore's age reads, and `made_at` the broker instant
-- of the record that first named it (`store.EncodeTime`), which the age sweep
-- reads on the log's clock (ADR-0210); `left_out` the JSON list of paths its
-- box's credential scan removed (at most 32) and `left_out_more` how many
-- more, which the restoring turn's lead tells; `taken_by` the next turn that took it,
-- '' while none has; `version` the record's packed position, as every row of
-- the domain keeps one.
CREATE TABLE executor_box_archives (
    agent_handle     TEXT    NOT NULL,
    turn_id          TEXT    NOT NULL,
    conversation_key TEXT    NOT NULL,
    object           TEXT    NOT NULL,
    object_hash      TEXT    NOT NULL,
    object_size      INTEGER NOT NULL,
    base_kind        TEXT    NOT NULL,
    base_key         TEXT    NOT NULL DEFAULT '',
    image_id         TEXT    NOT NULL DEFAULT '',
    harness          TEXT    NOT NULL,
    cell             TEXT    NOT NULL,
    setup            TEXT    NOT NULL,
    box_since        INTEGER NOT NULL,
    made_at          INTEGER NOT NULL,
    left_out         TEXT    NOT NULL DEFAULT '[]',
    left_out_more    INTEGER NOT NULL DEFAULT 0,
    taken_by         TEXT    NOT NULL DEFAULT '',
    version          INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, turn_id)
);
CREATE INDEX executor_box_archives_object_idx ON executor_box_archives (object); -- the collector
CREATE INDEX executor_box_archives_made_idx ON executor_box_archives (agent_handle, made_at, turn_id); -- the seat's budget, oldest first, ties by turn
CREATE INDEX executor_box_archives_aged_idx ON executor_box_archives (made_at); -- the age sweep
