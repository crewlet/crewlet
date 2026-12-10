-- A seat's day keeps its working time, and a node's day its working time per agent, which the usage totals' `busy_seconds` counts (internal/usage, record version 11; ADR-0204): a turn's segments and the parks between them, its executor's box run included, less the time its run waited on a person's answer.
-- WHO HAS TO AGREE ON IT: every data node, identically; copied from a seat record's `turns.working_ms` and a meters record's `meters.agents` by the usage applier, and only a record at version 11 carries either, so a build before it retains such a record rather than applies it.
-- NULL working time is a seat-day whose record counted none.
ALTER TABLE usage_turns ADD COLUMN working_ms INTEGER;

-- NEVER SWEPT, like usage_meter_days beside it: the totals' per-agent figures (the sum of every row of an agent) lose nothing when a day's other rows go at usage.History. One row per (node, day, agent) the day counted working time for, replaced with its node-day's meters under the head row's version.
-- An agent is its seat's derived id (ADR-0013), which no revision moves; a seat removed or renamed keeps its rows, so its total stays as it was.
-- Class: DIVERGENT, like every row table of the usage domain.
CREATE TABLE usage_meter_agent_days (
    day        TEXT    NOT NULL,   -- period's day label on the company clock
    node       TEXT    NOT NULL,   -- the node whose day it is
    agent_id   TEXT    NOT NULL,   -- the seat's derived id
    working_ms INTEGER NOT NULL,   -- the agent's working time that day on the node
    PRIMARY KEY (day, node, agent_id)
);
