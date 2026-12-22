-- A review that marked a step of its run becomes an index seek.
--
-- A phase record's `step_marks` are the steps its review marked, and
-- store.ExtractTags lifts the problems they name into the row's tags. The
-- Advisor counts a week of them every hour, and few reviews mark anything: read
-- through the tags, that walked every phase record of the week, each row the
-- whole prompt and response of its phase, to find those few.
--
-- `step_marked` is 1 on a row that carries the tag and 0 on every other,
-- written from the tag, so the two can never disagree. A flag beside the tag
-- and not a copy of it, because the filter needs a value to be equal to: a
-- range over `event_time` alone is what the primary key already offers.
--
-- NO BACKFILL: no build before this one wrote a mark.
--
-- WHO HAS TO AGREE ON IT: this node alone, as every column of its event log.
ALTER TABLE crewlet_events ADD COLUMN step_marked INTEGER NOT NULL DEFAULT 0;

-- NEWEST FIRST, the listing's own ORDER BY, as 0088 gave meet_id; PARTIAL over
-- the rows that marked something, since almost no row in the log did.
CREATE INDEX IF NOT EXISTS crewlet_events_step_marked_idx
    ON crewlet_events (step_marked, event_time DESC, event_id DESC)
    WHERE step_marked = 1;
