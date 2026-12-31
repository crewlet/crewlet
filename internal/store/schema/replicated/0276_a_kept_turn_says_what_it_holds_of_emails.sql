-- A kept turn, how an older one ended, and a follow-up say what they hold of their
-- agent's emails, so that whoever may not see those is not shown them in the
-- agent's past either (ADR-3915, ADR-0073).
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EXECUTOR_LOG stream by its one applier, as 0073 states for
-- executor_sessions, 0252 for executor_ended_turns and 0239 for the follow-ups.
--
-- `emails` is '' for a turn that no email's words reached, the key of the one
-- email conversation it has, or a word: `written` for emails that it began itself,
-- `email` for several conversations and `site` for what a site sent, which is for
-- no other turn. The applier adds the turn's own conversation, and what a later
-- record says to what an earlier one did. No index: a read of a seat's rows walks
-- them by its own order and leaves out what it may not show.
--
-- NO BACKFILL: no build that kept a session gave an agent an email.
ALTER TABLE executor_sessions ADD COLUMN emails TEXT NOT NULL DEFAULT '';
ALTER TABLE executor_ended_turns ADD COLUMN emails TEXT NOT NULL DEFAULT '';
ALTER TABLE executor_followups ADD COLUMN emails TEXT NOT NULL DEFAULT '';
