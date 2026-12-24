-- A schedule's history (usage.ScheduleHistory) is paged by when each fire was
-- DUE, newest first, and folds the fires one schedule missed in a row into one
-- row. A node that comes back records every fire of the gap at once, so in the
-- order they were recorded a run between two misses can be read before or after
-- both of them.
--
-- The company feed and the advisor still page `usage_schedule_runs` by
-- `fired_at` (0076), through `usage_schedule_runs_newest_idx`. Nothing pages
-- one schedule in that order any more, so its index is this one's.
--
-- Each index holds the whole order, or the planner sorts the 181-day horizon
-- for one page, as 0076 says.

DROP INDEX usage_schedule_runs_schedule_idx;
CREATE INDEX usage_schedule_runs_due_idx
    ON usage_schedule_runs (scheduled_at, fired_at, node, scope_type, scope_id, name, target);  -- a page of every schedule's history
CREATE INDEX usage_schedule_runs_schedule_due_idx
    ON usage_schedule_runs (scope_type, scope_id, name, scheduled_at, fired_at, node, target);  -- one schedule's history, and the rest of a fold
