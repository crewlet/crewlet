-- A sealed box counts the restores in a row that came to no job, so one that
-- cannot be restored stops ending its conversation's launches
-- (docs/concepts/code-sandbox.md).
--
-- WHO HAS TO AGREE ON IT: every data node, identically; copied from a take's
-- and a return's record by the executor's applier.
--
-- NO BACKFILL: a row no counted take wrote was tried by none.
ALTER TABLE executor_box_archives ADD COLUMN tries INTEGER NOT NULL DEFAULT 0;
