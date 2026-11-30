-- Where the person took each setup plan the conversation shows: stopped, skipped steps, last checks.
-- WHO HAS TO AGREE ON IT: every data node, derived from the assistant log by its one applier.
ALTER TABLE assistant_conversations ADD COLUMN plans_sealed TEXT NOT NULL DEFAULT '';
