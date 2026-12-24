-- What the Advisor did by itself for a finding is kept on the finding's history (ADR-3361).
--
-- advisor_finding_history.act is the request, as its record carried it (advisordomain.Act as JSON), on a line whose event is `acted`, and '' on every other. A request has two lines: one written before it is sent, and one once it was answered.
--
-- WHO HAS TO AGREE ON IT: every data node, identically; written by the advisor applier from records that need the field `Op act` (advisordomain's versioned fields), which a build before it retains.
ALTER TABLE advisor_finding_history ADD COLUMN act TEXT NOT NULL DEFAULT '';
