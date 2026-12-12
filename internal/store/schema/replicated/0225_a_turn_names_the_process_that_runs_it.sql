-- The process running a turn, its node's presence lease owner ({node}:{boot}): where a stop from
-- another node is addressed, which a node's drain does not take away as it does the lease. Empty
-- on a row an older build wrote, whose stop from another node is unavailable rather than guessed.
-- WHO HAS TO AGREE ON IT: every data node, derived from the assistant log by its one applier.
ALTER TABLE assistant_turns ADD COLUMN incarnation TEXT NOT NULL DEFAULT '';
