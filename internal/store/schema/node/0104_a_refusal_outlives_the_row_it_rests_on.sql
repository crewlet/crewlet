-- What a peer's row in the positions register showed: of a log that this node refuses over it, or of every log once that
-- row can't be read.
--
-- # What was missing
--
-- A row that becomes unreadable takes nothing back that it showed, and a running node remembers it. A node that was
-- started again beside such a row knew nothing of it, and where the log didn't say it either, as after a restore from
-- an older copy, it served the log again and took writes that are lost if that peer's rows are the ones kept. Nor did it
-- notice a log that lost, later, what only that peer had read.
--
-- # The shape
--
-- One row per log and peer: where the peer stood by its row, whether it said that the log diverged from its rows, the
-- furthest that it ever read the log (stood_*, all 0 where it doesn't say), and an instant at which it said so. Written
-- once this node refuses the log over that peer, and for each log as the peer's row stops reading. While that row can't be
-- read all of it stays. It goes once this node refuses the log over it no longer and the row reads again, or is gone,
-- as after a restore of the register. A node's removal leaves its row, and so what is kept here.
--
-- evicted_at IS THE EVICTION THE ROW SPOKE AGAINST, by the broker's instant, 0 for none: the peer had gone on after it.
-- Without it a node started again would take that eviction for one that stands, and go past what the peer wrote since.
--
-- READ FOR A ROW THAT IS THERE AND CAN'T BE READ, at a start: one that reads counts alone, whatever is kept here.
--
-- WHO HAS TO AGREE ON IT: this node alone. It is what this node last read of a row that every node reads for itself.
CREATE TABLE statelog_peer_shown (
    stream            TEXT    NOT NULL,
    peer              TEXT    NOT NULL,
    said_at           INTEGER NOT NULL,
    stream_created_at INTEGER NOT NULL,
    generation        INTEGER NOT NULL,
    seq               INTEGER NOT NULL,
    stored_at         INTEGER NOT NULL,
    diverged          INTEGER NOT NULL,
    evicted_at        INTEGER NOT NULL,
    stood_stream_created_at INTEGER NOT NULL,
    stood_generation        INTEGER NOT NULL,
    stood_seq               INTEGER NOT NULL,
    stood_stored_at         INTEGER NOT NULL,
    PRIMARY KEY (stream, peer)
);
