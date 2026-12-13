-- A memory note says where on the access log its turn was told through.
--
-- `told_through` is the packed position (statelog's generation << 40 | seq)
-- of the turn's own told record, else what the turn's dispatch read through;
-- `told_stream` and `told_keyed_to` name the stream it is on, its creation
-- instant in the store's microseconds. The turn-start prefetch holds back a
-- capability note told through a position before the seat's latest told
-- access change, by the log's order and never by two nodes' clocks. 0 and ''
-- where unknown (a note written before this migration, or by a turn whose
-- told record never landed), which holds nothing back and marks nothing.
--
-- WHO HAS TO AGREE ON IT: whichever node holds the seat, as every diary
-- column; memsync carries all three with the row.
ALTER TABLE agent_diary ADD COLUMN told_stream TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_diary ADD COLUMN told_through INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_diary ADD COLUMN told_keyed_to INTEGER NOT NULL DEFAULT 0;
