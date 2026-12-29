-- The rows name every record that was left out because it builds on what a reanchor gave up.
--
-- # What was missing
--
-- Rows that went on without a record can meet a later one on the log that builds on it: a post in a room whose
-- creation was lost. It is left out, on every node. A line in the log of each node was its only trace, so nobody who
-- asked later could tell how much the decision had taken along.
--
-- # The shape
--
-- One row a record, by its sequence, with what the answers about a log's tail say of one: its "kind", "subject",
-- "writer", "op_id" and "stored_at" (the broker's instant, micros). "generation" is the one it was WRITTEN in.
--
-- ROWS, AND NO COUNT, which goes wrong as soon as a node goes on from a backup: it has read some of them already,
-- or stands on a log that lost some. A row is there once however often its record is read, goes in with the
-- checkpoint that passes the record and out with one placed where the log doesn't hold it.
--
-- WHAT BOUNDS IT: only records written before a generation was opened, by a node that still had what was given up,
-- and only those that these rows have read. A healthy log has none, and none is added once the last such record is
-- read. A trim of the log leaves them, since they say what is missing from the rows, not what is on the log.
--
-- The primary key is every statement's index: a record's row, the ones from a sequence on, and all of a log's, which
-- a node reads once as it starts.
--
-- A snapshot copies this table with the checkpoint it belongs to.
CREATE TABLE statelog_left_out (
    stream     TEXT    NOT NULL,
    seq        INTEGER NOT NULL,
    generation INTEGER NOT NULL,
    kind       TEXT    NOT NULL,
    subject    TEXT    NOT NULL,
    writer     TEXT    NOT NULL,
    op_id      TEXT    NOT NULL,
    stored_at  INTEGER NOT NULL,
    PRIMARY KEY (stream, seq)
);
