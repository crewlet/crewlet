-- A turn segment's completion is found by its working span too.
--
-- The usage totals' `busy_seconds` counts a turn's working time (ADR-0207):
-- its segments and the parks between them, its executor's box run included,
-- less the time its run waited on a person's answer. Every `turn_completed`
-- states the park it resumed from or closed (`park`), so it states one
-- stretch of that time: from the park's counted start, or the segment's own
-- start on a turn's first, to the segment's end. node/0076 finds a segment by
-- its span; these find a working stretch the same way, since a park can begin
-- days before the record that states it (store.DB.usageBusy).
--
-- `work_start` is the stretch's start in the store's microseconds, `work_ms`
-- its length, and `wait_from_ms` and `wait_ms` the part of it the run waited
-- on a person, as milliseconds from its start, so a day's share of each is
-- cut on one grid. 0 on every other row and on a completion stating no span.
--
-- WHO HAS TO AGREE ON IT: this node alone, like the rows it describes (ADR-0021).
--
-- NOTHING IS BACKFILLED: a row written before keeps 0, and the days it counted
-- keep the figures the fleet already holds of them (internal/usage's join).
ALTER TABLE crewlet_events ADD COLUMN work_start   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE crewlet_events ADD COLUMN work_ms      INTEGER NOT NULL DEFAULT 0;
ALTER TABLE crewlet_events ADD COLUMN wait_from_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE crewlet_events ADD COLUMN wait_ms      INTEGER NOT NULL DEFAULT 0;

-- PARTIAL over `work_ms > 0`, as node/0076's are over `segment_ms > 0`.
CREATE INDEX crewlet_events_work_start_idx
    ON crewlet_events (work_start) WHERE work_ms > 0;
CREATE INDEX crewlet_events_work_ms_idx
    ON crewlet_events (work_ms) WHERE work_ms > 0;
