-- A turn's end names the work item it was charged to and whom it worked for
-- (ADR-0176's amendment "a run carried on is told what its seat did meanwhile").
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EXECUTOR_LOG stream by its one applier, as 0073 states for the rest of
-- executor_sessions.
--
-- `work_item` is the item's reference (`backend:id`), '' for a turn charged to
-- none; `worked_for_kind` and `worked_for` are whom the turn worked for, '' where
-- its end did not say.
ALTER TABLE executor_sessions ADD COLUMN work_item TEXT NOT NULL DEFAULT '';
ALTER TABLE executor_sessions ADD COLUMN worked_for_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE executor_sessions ADD COLUMN worked_for TEXT NOT NULL DEFAULT '';
CREATE INDEX executor_sessions_work_item_idx ON executor_sessions (agent_handle, work_item, end_seq)
    WHERE work_item <> '';  -- the turns of a seat that ended on one work item since a position
