-- Every reanchor of a log is a row: what it made void, and the record that opened it.
--
-- # What was missing
--
-- The checkpoint row kept the rules of the reanchor that last placed it, in three
-- columns, so the next one overwrote them. One that leaves the checkpoint where it is
-- has the same records still to come, and applied what the one before had made void. One
-- range over both is no way out: the rows stood in the generation between, and what was
-- written there is their history.
--
-- Nor did anything name the generation record a reanchor appends ABOVE the checkpoint
-- it places. A checkpoint names the record it stands on, which every copy of the log
-- holds, so a node that stopped before its rows read the generation record, over a
-- broker restored again from that copy, could take another node's record of the same
-- number for its own, and apply that node's history over its rows.
--
-- # The shape
--
-- One row a reanchor, written in the transaction that places its checkpoint. A record is
-- void where any row says so: its generation lies strictly between from_generation and
-- generation, or it stands after stale_after in one below generation. Zero is no such
-- sequence.
--
-- Until the checkpoint reaches opener_seq, the log must hold the record stored there at
-- opener_stored_at; the instant because another node's can land on the very sequence.
-- Zero is NO SUCH RECORD: the log keeps none, or an earlier build placed the checkpoint.
--
-- WHEN A ROW GOES: with a reanchor that puts the checkpoint past all it judged (a
-- restored or a rebuilt log's), or that does a lost one again. Never by age: a node that
-- was away can still write in an old generation. An operator's hand adds each.
--
-- Not on the checkpoint row, and dropped from there, so one place says it. A snapshot
-- carries this table with the checkpoint it belongs to.
CREATE TABLE statelog_reanchored (
    stream           TEXT    NOT NULL,
    generation       INTEGER NOT NULL,      -- the one it opened
    from_generation  INTEGER NOT NULL,      -- the one its rows stood at before
    stale_after      INTEGER NOT NULL,
    opener_seq       INTEGER NOT NULL,
    opener_stored_at INTEGER NOT NULL,      -- the broker's instant, micros
    PRIMARY KEY (stream, generation)
);
INSERT INTO statelog_reanchored (stream, generation, from_generation, stale_after, opener_seq, opener_stored_at)
    SELECT stream, void_before, void_after, stale_after, 0, 0 FROM statelog_cursor WHERE void_before > 0;
ALTER TABLE statelog_cursor DROP COLUMN void_after;
ALTER TABLE statelog_cursor DROP COLUMN void_before;
ALTER TABLE statelog_cursor DROP COLUMN stale_after;
