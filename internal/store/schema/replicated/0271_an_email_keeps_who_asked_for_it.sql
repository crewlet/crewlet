-- An email that an agent writes first keeps whom it was written for. What becomes of it
-- is told to the agent in a turn for whoever asked for it, within what the turn that
-- wrote it held, and never for whoever was to get it (ADR-0109).
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EMAIL_LOG stream by its one applier, as 0267 states for the row.
--
-- `working_for` is that carrier's JSON, and NULL on every other email. It stands in the
-- clear, as in every table that keeps one: it names a seat or a credential of the
-- company's and says nothing of the other side. `working_for_account` is the account that
-- was in the seat then, and NULL where none was: whoever has the seat later did not ask
-- for the email. No index: nothing looks for an email by either.
--
-- NO BACKFILL: no released build has written an email.
ALTER TABLE email_messages ADD COLUMN working_for TEXT;
ALTER TABLE email_messages ADD COLUMN working_for_account TEXT;
