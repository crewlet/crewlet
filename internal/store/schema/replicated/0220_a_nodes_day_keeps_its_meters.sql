-- A node's day keeps its meters: what the usage totals count of it, every seat and person summed (internal/usage, kind `meters`, record version 10; ADR-0190).
-- WHO HAS TO AGREE ON IT: every data node, identically; written only by the usage applier from a meters record, which a build before version 10 retains rather than applies, and replaced under the head row's monotone version.
-- NEVER SWEPT: the applier's horizon leaves this table alone, so the totals (the sum of every row) lose nothing when a day's other rows go at usage.History. One row per (node, day), a census of nodes times days.
-- Class: DIVERGENT, like every row table of the usage domain.
CREATE TABLE usage_meter_days (
    day           TEXT    NOT NULL,   -- period's day label on the company clock
    node          TEXT    NOT NULL,   -- the node whose day it is, and the record's one writer
    agent_runs    INTEGER NOT NULL,   -- ended agent turns, failed ones included
    busy_ms       INTEGER NOT NULL,   -- the sum of those turns' durations
    input_tokens  INTEGER NOT NULL,   -- every model call's input, seats and people alike
    output_tokens INTEGER NOT NULL,
    tool_calls    INTEGER NOT NULL,   -- MCP tool calls, before a seat-day's entries are capped
    version       INTEGER NOT NULL,   -- the packed position of the record that wrote the day
    PRIMARY KEY (day, node)
);
