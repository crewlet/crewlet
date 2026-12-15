-- A seat's and a work item's spend count the runs they could not read whole.
--
-- `gapped` is how many of a cell's launches (usage_tokens) or of a ledger
-- row's turns' runs (usage_turn_ledger) had spend their runner could not read
-- whole, and `spend_gapped` how many of a task's turns (tracker_tasks), so a
-- sum of them reads "at least" its figure, or unknown where the figure is zero
-- (types.SpendGap). A count rather than a kind, so a sum over days, nodes or
-- tasks stays a SUM.
--
-- NO BACKFILL: no record written before this build carries it, and a record
-- carrying it is stamped at usage version 12 or tracker version 25, which an
-- older build retains rather than applies short.
--
-- WHO HAS TO AGREE ON IT: every data node, identically, as each table states:
-- the usage and tracker appliers write them from their logs.
ALTER TABLE usage_tokens ADD COLUMN gapped INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_turn_ledger ADD COLUMN gapped INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tracker_tasks ADD COLUMN spend_gapped INTEGER NOT NULL DEFAULT 0;
