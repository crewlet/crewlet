-- A reanchor's row says where it stopped judging, and which later one ended it.
--
-- # What was missing
--
-- A row makes void what stands past its generation record, by sequence. Restored a second time from a longer copy,
-- the log holds there what it held before that reanchor. The row went on calling it void, so a node that read the log
-- again left out records that every other node had applied, and nobody was told.
--
-- # The shape
--
-- ended_from is the sequence from which the row's rules by sequence judge nothing any more, and ended_by the generation
-- whose record says so. 0 is a row that stands. What the row abandoned stays void: that is said of generations.
--
-- WHAT BOUNDS IT: two numbers a reanchor.
--
-- A snapshot copies this table with the checkpoint it belongs to.
ALTER TABLE statelog_reanchored ADD COLUMN ended_from INTEGER NOT NULL DEFAULT 0;
ALTER TABLE statelog_reanchored ADD COLUMN ended_by INTEGER NOT NULL DEFAULT 0;
