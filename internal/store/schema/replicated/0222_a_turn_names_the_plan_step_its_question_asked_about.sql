-- The plan step a plan's own question asked about (ADR-0186), by its plan, step id and act; empty
-- for a question the person wrote. The drawer and every later turn read that question as the plan's.
-- WHO HAS TO AGREE ON IT: every data node, derived from the assistant log by its one applier.
ALTER TABLE assistant_turns ADD COLUMN asked_plan TEXT NOT NULL DEFAULT '';
ALTER TABLE assistant_turns ADD COLUMN asked_step TEXT NOT NULL DEFAULT '';
ALTER TABLE assistant_turns ADD COLUMN asked_act TEXT NOT NULL DEFAULT '';
