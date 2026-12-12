-- A turn segment's completion is found by its span.
--
-- Every `turn_completed`, parked or ending, states one segment: its start and
-- how long it held its seat. A day's busy time is the part of every segment's
-- span inside the day (ADR-0202), so the usage day asks which segments overlap
-- [start, end): those that start inside it or in the day's length before it,
-- and the few that last longer than the day (store.DB.usageBusy). Read out of
-- the payload, that question has no bound: a segment's record can fall on any
-- later day, so re-deriving an older day read every completion after it.
--
-- `segment_start` is the start in the store's microseconds and `segment_ms`
-- the span, filled when the row is written; 0 on every other row and on a
-- completion that states no span, which no day's busy time counts.
--
-- WHO HAS TO AGREE ON IT: this node alone, like the rows it describes (ADR-0021).
--
-- NOTHING IS BACKFILLED: a row written before keeps 0, and the days it counted
-- keep the figures the fleet already holds of them (internal/usage's join).
ALTER TABLE crewlet_events ADD COLUMN segment_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE crewlet_events ADD COLUMN segment_ms    INTEGER NOT NULL DEFAULT 0;

-- PARTIAL over `segment_ms > 0`, so only completions with a span have entries;
-- a statement states the predicate for the planner to consider them.
CREATE INDEX crewlet_events_segment_start_idx
    ON crewlet_events (segment_start) WHERE segment_ms > 0;
CREATE INDEX crewlet_events_segment_ms_idx
    ON crewlet_events (segment_ms) WHERE segment_ms > 0;
