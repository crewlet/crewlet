-- An event names no agent-to-agent channel: the channels are gone, and agents
-- meet live instead (docs/concepts/meets.md).
--
-- `channel_id` (0001, indexed by 0034) held the channel an A2A event belonged
-- to, and the event listing's channel filter read it. No build writes an A2A
-- event now, so the column is '' on every row this build writes and nothing
-- reads it. A meet's rows are found by `meet_id` (0088).
--
-- The index goes first, since a column an index names cannot be dropped;
-- `ALTER TABLE … DROP COLUMN` then, not 0045's rebuild, for 0085's reason: no
-- trigger in this file is left to refuse the re-parse.
--
-- WHO HAS TO AGREE ON IT: this node alone, as every column of its event log.
DROP INDEX IF EXISTS crewlet_events_channel_idx;
ALTER TABLE crewlet_events DROP COLUMN channel_id;
