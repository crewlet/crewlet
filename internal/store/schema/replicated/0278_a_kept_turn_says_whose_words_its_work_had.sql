-- A kept turn, and how an older one ended, say whose words from outside the company
-- came with their work, so that a colleague's work without them does not go on in the
-- session (ADR-0169, ADR-3915).
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EXECUTOR_LOG stream by its one applier, as 0073 states for
-- executor_sessions and 0252 for executor_ended_turns.
--
-- `worked_for_words` is '' where nobody's came, the key of the email conversation
-- they wrote in, or `untold` where that can't be told. A turn's own end says it once.
--
-- NO BACKFILL: no build that kept a session had an outsider write to an agent.
ALTER TABLE executor_sessions ADD COLUMN worked_for_words TEXT NOT NULL DEFAULT '';
ALTER TABLE executor_ended_turns ADD COLUMN worked_for_words TEXT NOT NULL DEFAULT '';
