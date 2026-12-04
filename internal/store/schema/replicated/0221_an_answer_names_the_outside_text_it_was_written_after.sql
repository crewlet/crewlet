-- The source of the text from outside the company an Ask Crewlet answer was written after (a provenance source, ADR-0186);
-- empty for none and on every message of the person's. A later turn whose history window or summary carries such an answer
-- is told of it, so it never counts as a turn no outside text reached.
-- WHO HAS TO AGREE ON IT: every data node, derived from the assistant log by its one applier.
ALTER TABLE assistant_messages ADD COLUMN outside TEXT NOT NULL DEFAULT '';
