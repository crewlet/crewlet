-- What a peer's row in the positions register showed where this node refuses a log over it.
--
-- # What was missing
--
-- A row that becomes unreadable takes nothing back that it showed, and a running node remembers it. A node that was
-- started again beside such a row knew nothing of it, and where the log didn't say it either, as after a restore from
-- an older copy, it served the log again and took writes that are lost if that peer's rows are the ones kept.
--
-- # The shape
--
-- One row per log and peer, written while this node refuses the log over that peer and not otherwise: where the peer
-- stood by its row, whether it said that the log diverged from its rows, and an instant at which it said so. It goes
-- once the peer's row says otherwise, the peer is evicted, or this node's own rows are in a later generation.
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
    PRIMARY KEY (stream, peer)
);
