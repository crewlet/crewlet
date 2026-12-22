-- The rows name every record they hold.
--
-- # What was missing
--
-- A node a reanchor passed adopts a peer's snapshot, which replaces its whole
-- database. Whether that loses a write only it has was asked of positions, and a
-- position names no history: a broker restored twice, or an empty one before the
-- old came back, gives one sequence to different records. Nothing kept said which:
-- the operation ledger forgets after a month, or an hour for a sign-in, holds no
-- record this build could not read and none without an operation id, and an anchor
-- keeps only the last record of a subject.
--
-- # The shape
--
-- One row a record consumed from a log that claims identity, whatever it then did:
-- applied, dropped by a gate, or retained unread. Position and broker instant
-- together name one record of one history. Not the framework's own (a barrier, a
-- trimmed record), which write nothing a node could lose, and not one of a
-- generation a reanchor made void, which these rows do not hold.
--
-- It is DIVERGENT, as a ledger is: a record applied before a reanchor on one node and
-- after it on another has two positions, and each node removes its own rows once
-- the trim has passed them, but for the newest.
--
-- The primary key is every statement's index: a record's row, the newest one, and
-- the range the sweep removes.
CREATE TABLE statelog_consumed (
    stream    TEXT    NOT NULL,
    position  INTEGER NOT NULL,             -- composed: generation, then sequence
    stored_at INTEGER NOT NULL,             -- the broker's instant, micros
    PRIMARY KEY (stream, position)
);
