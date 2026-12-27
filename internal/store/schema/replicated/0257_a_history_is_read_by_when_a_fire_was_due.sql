-- A schedule's history (usage.ScheduleHistory) is paged by when each fire was
-- DUE, newest first, and folds the fires one schedule missed in a row into one
-- row. A node that comes back records every fire of the gap at once, so in the
-- order they were recorded a run between two misses can be read before or after
-- both of them.
--
-- BY SCHEDULE, OUTCOME AND RUNNER FIRST, each of those in due order: a page steps
-- from one fold to the next by a seek, and counts a fold within its own range. In
-- due order alone it walked every fire of a fold to find the one before it, and
-- schedules due every five minutes, paused for the 181 days, are half a million.
--
-- The company feed and the advisor still page `usage_schedule_runs` by
-- `fired_at` (0076), through `usage_schedule_runs_newest_idx`. Nothing pages
-- one schedule in that order any more, so its index is this one's.

DROP INDEX usage_schedule_runs_schedule_idx;
CREATE INDEX usage_schedule_runs_line_idx
    ON usage_schedule_runs (scope_type, scope_id, name, outcome, target, scheduled_at, fired_at, node);  -- a page of the schedules' history, and each fold's count
