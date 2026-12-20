-- A meet between agent seats becomes a column of the event log, so every row
-- of one meet is an index seek.
--
-- Each change to a meet's record is one row (meet_called, meet_joined, ...,
-- meet_confirmed), and each carries the meet's id as `meet_id`, which
-- store.ExtractTags lifts into the row's tags. A meet's own page and a seat's
-- account of the meets it was in ask "every row of this meet", which read
-- through the tags walks the whole window.
--
-- WHO HAS TO AGREE ON IT: this node alone. It is a column of the node's own
-- audit log, derived by the writer from the event it stores (the same tag),
-- exactly as channel_id and answered_by are, so the column and the tag can
-- never name two different meets.
--
-- An empty string, never NULL, for a row of no meet: the shape every promoted
-- column has (0034, 0053), so a reader compares against '' and the partial
-- index below leaves those rows out. Not backfilled: no build before this one
-- wrote a meet's row.
ALTER TABLE crewlet_events ADD COLUMN meet_id TEXT NOT NULL DEFAULT '';

-- NEWEST FIRST, (meet_id, event_time DESC, event_id DESC), the listing's own
-- ORDER BY, as 0034 gave channel_id and for its reason; PARTIAL over the rows
-- that name a meet, since almost no row in the log does.
CREATE INDEX IF NOT EXISTS crewlet_events_meet_idx
    ON crewlet_events (meet_id, event_time DESC, event_id DESC)
    WHERE meet_id <> '';
