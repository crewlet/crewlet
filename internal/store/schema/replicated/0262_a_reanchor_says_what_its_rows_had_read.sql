-- A reanchor's row says how far its rows had read the log, and what they went on without.
--
-- # What was missing
--
-- A generation record said that a generation was opened, not over which rows. A node whose
-- database was replaced since then met its own record with rows that didn't know it. Nothing
-- told that apart from a reanchor that stopped half way, nor which records every other node had
-- dropped, so the node could neither read the log again nor say what was lost.
--
-- # The shape
--
-- held is the checkpoint those rows stood at, as JSON {"stream_created_at", "generation", "seq",
-- "stored_at"}. {} is NOT KNOWN: a row from before this column, whose reanchor a node that
-- follows the log again asks its operator about.
--
-- lacked_from is, for a restored log's reanchor, the first record those rows went on without.
-- It and every one up to opener_seq is void, but for the evictions and readmissions. 0 is none.
--
-- evicted is a JSON list of who stood evicted at opener_seq, which rows that read the log again
-- take as they pass it: a restored log lost gates that only the generation record states. null
-- for rows that stood there themselves, [] for nobody evicted.
--
-- WHEN A ROW GOES has changed: a restored log's reanchor keeps the rows before it, since its
-- generation record states them all. They judge nothing from its opener_seq on. A log built
-- again still starts with none. WHAT BOUNDS IT: an operator's hand adds each.
--
-- A snapshot copies this table with the checkpoint it belongs to.
ALTER TABLE statelog_reanchored ADD COLUMN held TEXT NOT NULL DEFAULT '{}';
ALTER TABLE statelog_reanchored ADD COLUMN lacked_from INTEGER NOT NULL DEFAULT 0;
ALTER TABLE statelog_reanchored ADD COLUMN evicted TEXT NOT NULL DEFAULT 'null';
