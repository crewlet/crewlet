-- A record states the NAMES of the fields a reader must know, not one number
-- (internal/statelog's package doc, "A record names the fields it needs"), so
-- what a checkpoint's rows were applied from is a set of names.
--
-- `applied_fields` is the JSON array of every versioned field the records this
-- file's rows were APPLIED from on the stream needed, sorted, written in the
-- transaction that applied them; '[]' where every one was in the base format.
-- A record a gate dropped or that was retained wrote no row and adds nothing.
-- It travels inside every snapshot and backup of the file, and replaces 0035's
-- `applied_version`. A row written before this column takes '[]': every build
-- that reads names reads every field there was before them.
--
-- WHO HAS TO AGREE ON IT: this copy alone, as the checkpoint is the copy's own.
ALTER TABLE statelog_cursor ADD COLUMN applied_fields TEXT NOT NULL DEFAULT '[]';
ALTER TABLE statelog_cursor DROP COLUMN applied_version;

-- A retained record's `version` goes with the number. What a reader lacks is read
-- again from the retained bytes, whose envelope every build decodes, so a build
-- that has since learnt a field never names it. LOCAL tables, each node's own; no
-- index names the column.
ALTER TABLE tracker_log_deferred DROP COLUMN version;
ALTER TABLE vectors_log_deferred DROP COLUMN version;
ALTER TABLE pages_log_deferred DROP COLUMN version;
ALTER TABLE usage_log_deferred DROP COLUMN version;
ALTER TABLE iam_log_deferred DROP COLUMN version;
ALTER TABLE artifacts_log_deferred DROP COLUMN version;
ALTER TABLE artifactdata_log_deferred DROP COLUMN version;
ALTER TABLE assistant_log_deferred DROP COLUMN version;
ALTER TABLE chat_log_deferred DROP COLUMN version;
ALTER TABLE executor_log_deferred DROP COLUMN version;
ALTER TABLE code_log_deferred DROP COLUMN version;
ALTER TABLE access_log_deferred DROP COLUMN version;
ALTER TABLE atlas_log_deferred DROP COLUMN version;
ALTER TABLE advisor_log_deferred DROP COLUMN version;
