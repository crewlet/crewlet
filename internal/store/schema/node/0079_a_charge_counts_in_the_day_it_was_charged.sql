-- A spend record's tokens count in the company day each was charged in.
--
-- A spend record (agent_phase_completed, executor_collected, auxiliary_spend)
-- names its spend per day its charges counted in (`spend_days`, by the label
-- the budget meter cut), and usage counts each share in that day: a phase
-- charged either side of midnight counts in both, as its budget did, and a
-- record published after midnight counts in the day it was charged in.
--
-- ONE ROW PER (record, day), written with the record in the same transaction
-- by EventLog.Append, as the party index (0016) is, and gone with it: on the
-- retention horizon and when custody moves a record away, both by the record's
-- identity, which leads the key. A day's spend seeks its label (the index
-- below), then the record by its own key. A spend record naming no day has no
-- row, and no day counts it; there is no backfill.
--
-- WHO HAS TO AGREE ON IT: this node alone (ADR-0021), as its event log.
CREATE TABLE crewlet_spend_days (
    event_time         INTEGER NOT NULL,
    event_id           TEXT    NOT NULL,
    charge_day         TEXT    NOT NULL,
    input_tokens       INTEGER NOT NULL,
    output_tokens      INTEGER NOT NULL,
    cache_read_tokens  INTEGER NOT NULL,
    cache_write_tokens INTEGER NOT NULL,
    total_tokens       INTEGER NOT NULL,
    calls              INTEGER NOT NULL,
    PRIMARY KEY (event_time, event_id, charge_day)
);

CREATE INDEX crewlet_spend_days_day_idx ON crewlet_spend_days (charge_day, event_time, event_id);

-- The oldest day a kept custody settle's spend was charged in, beside the
-- instant the mark keeps: a row settled today can count in yesterday.
ALTER TABLE usage_rederive ADD COLUMN label TEXT NOT NULL DEFAULT '';
