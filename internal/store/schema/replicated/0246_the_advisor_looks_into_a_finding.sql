-- The Advisor's model looks into a finding by itself, and what it found is kept on it.
--
-- advisor_findings.look is what it found, as its record carried it (advisordomain.Look as JSON; '' for none), and looked_at the log's own stamp of that. An episode opened before its key's look_until starts with the look of looked_episode, the episode looked into, so a condition that comes and goes is looked into once in that span.
-- advisor_runs.findings is the episodes such a run looks into, as a JSON array of their ids. Its row is written as it begins, and requested_at is the log's stamp of that.
--
-- WHO HAS TO AGREE ON IT: every data node, identically; written by the advisor applier from the records version 7 added (advisordomain.RecordVersion), which a build before it retains.
ALTER TABLE advisor_findings ADD COLUMN look TEXT NOT NULL DEFAULT '';
ALTER TABLE advisor_findings ADD COLUMN looked_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE advisor_keys ADD COLUMN looked_episode TEXT;
ALTER TABLE advisor_keys ADD COLUMN look_until INTEGER;
ALTER TABLE advisor_runs ADD COLUMN findings TEXT NOT NULL DEFAULT '[]';
CREATE INDEX advisor_runs_looks_idx ON advisor_runs (requested_at, run_id) WHERE kind = 'look'; -- the looks, newest first
