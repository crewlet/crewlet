-- A follow-up is found by the person it works for: the dashboard asks for
-- every pending follow-up working for its reader in one read across the
-- seats (`followups_for_me`, ADR-0212), not one read per seat.
--
-- `working_for_seat` is the seat its `working_for` names where that is a
-- seat, '' for every other kind, copied from the record as `working_for` is
-- (0239). A column and its index, not a decode of `working_for` per row: a
-- company's pending follow-ups are ten a seat, and a read polled each minute
-- from every open browser would decode all of them to find a reader's few.
--
-- NO BACKFILL: the follow-ups an older build applied name nobody here.
ALTER TABLE executor_followups ADD COLUMN working_for_seat TEXT NOT NULL DEFAULT '';

-- The read: one seat's follow-ups across every agent seat, by seat and id.
CREATE INDEX executor_followups_working_for
    ON executor_followups (working_for_seat, agent_handle, followup_id);
