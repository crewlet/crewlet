-- The plan step a turn worked in the person's desktop browser (ADR-0186), by its plan and step id;
-- empty for every other turn. The drawer draws such a turn inside its step.
-- WHO HAS TO AGREE ON IT: every data node, derived from the assistant log by its one applier.
ALTER TABLE assistant_turns ADD COLUMN browser_plan TEXT NOT NULL DEFAULT '';
ALTER TABLE assistant_turns ADD COLUMN browser_step TEXT NOT NULL DEFAULT '';
