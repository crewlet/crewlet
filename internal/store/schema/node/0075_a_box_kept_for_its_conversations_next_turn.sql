-- A box kept after its turn for its conversation's next turn (ADR-0204).
--
-- One row per box this node keeps where it ran once its turn ended: the turn
-- whose session a next turn continues in it, what that turn's launch must
-- match to take it (harness, cell, image, setup key), the bytes it holds,
-- when it was kept and first attached, the paths the credential scan removed,
-- and the turn that took it or why it is gone. A take is one conditional
-- update of taken_by, so one next turn wins.
--
-- WHO HAS TO AGREE ON IT: this node alone. Only the node that ran a box
-- reaches it, so no other node's record could name it.
CREATE TABLE kept_boxes (
    box          TEXT    PRIMARY KEY,
    seat         TEXT    NOT NULL,
    handle       TEXT    NOT NULL,
    turn         TEXT    NOT NULL,
    harness      TEXT    NOT NULL,
    placement    TEXT    NOT NULL,
    image_id     TEXT    NOT NULL,
    setup_key    TEXT    NOT NULL,
    bytes        INTEGER NOT NULL,
    kept_at      INTEGER NOT NULL,
    box_since    INTEGER NOT NULL,
    removed      TEXT    NOT NULL,
    removed_more INTEGER NOT NULL,
    taken_by     TEXT    NOT NULL,
    gone         TEXT    NOT NULL
);
CREATE INDEX kept_boxes_turn ON kept_boxes (turn);
