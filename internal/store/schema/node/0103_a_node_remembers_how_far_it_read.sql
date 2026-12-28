-- How far this node ever read each log, in the database that no adoption replaces.
--
-- # What was missing
--
-- Its row in the positions register says the same, but lies in the broker. A broker put back from an older copy brings
-- an older row, and where the replicated database is gone too, nothing said that the node had read more: it started
-- over, read the shorter log to its end and served.
--
-- # The shape
--
-- One row per log, moved forward alone (statelog.StoodSince): the record at the furthest checkpoint these rows ever
-- stood at, by the log's own creation instant, the generation, the sequence and when the broker stored it.
--
-- Or, with a sequence of zero, that nobody can say: the rows held nothing, and what could have said more couldn't be
-- read (unread holds why). The rows fill up again by the log while that is open, so it can't be told from them later.
--
-- asked is that the node asks about that record and nobody has decided. A trim can remove its place on the log in the
-- meantime, which would read as a record that is only a snapshot's to bring back.
--
-- gone_* names the furthest record that somebody gave up on this node while the others served the log without it. No
-- generation of the log says so, and an older snapshot still names that record, so without this it would ask again.
--
-- WHO HAS TO AGREE ON IT: this node alone. It is what the node knows of itself, derived from no log, and is written
-- with the heartbeat where it moved.
CREATE TABLE statelog_read_to (
    stream            TEXT    NOT NULL PRIMARY KEY,
    stream_created_at INTEGER NOT NULL,
    generation        INTEGER NOT NULL,
    seq               INTEGER NOT NULL,
    stored_at         INTEGER NOT NULL,
    unread            TEXT    NOT NULL DEFAULT '',
    asked             INTEGER NOT NULL DEFAULT 0,
    gone_stream_created_at INTEGER NOT NULL DEFAULT 0,
    gone_generation   INTEGER NOT NULL DEFAULT 0,
    gone_seq          INTEGER NOT NULL DEFAULT 0,
    gone_stored_at    INTEGER NOT NULL DEFAULT 0,
    CHECK (seq = 0 OR unread = ''),
    CHECK (seq > 0 OR unread <> '' OR gone_seq > 0)
);
