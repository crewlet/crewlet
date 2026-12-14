-- The Advisor's retention and its alarm window cut on the advisor log's own stamps, never on an instant another node's clock wrote into a record (ADR-0203, ADR-0210): the applier stamps each row with its record's broker instant, and an alarm episode keeps how long it stood as the one tracker that saw its raise and its clear measured it.
-- WHO HAS TO AGREE ON IT: every data node, identically; written by the advisor applier from each record's broker instant, and from a clear's `stood_for`, which only a record at version 5 (advisordomain.RecordVersion) carries, so a build before it retains such a record rather than applies it.
-- 0 is a stamp nobody took (a standing episode's clear, a run not yet recorded), which no cut and no window counts. NULL stood_for_micros is a clear that carried no span, which never reads as quick.
-- run_started is a deep run's start on the fleet's time, minted once before it ran and carried on its progress lines from version 5, so a holder closing the run after its writer stopped records that start rather than reading its own clock; 0 on a line an older build wrote, which the closer records as a run of no length ending when it closes it.
ALTER TABLE advisor_alarm_episodes ADD COLUMN raised_logged_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE advisor_alarm_episodes ADD COLUMN cleared_logged_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE advisor_alarm_episodes ADD COLUMN stood_for_micros INTEGER;
ALTER TABLE advisor_run_progress ADD COLUMN logged_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE advisor_run_progress ADD COLUMN run_started INTEGER NOT NULL DEFAULT 0;
ALTER TABLE advisor_run_checkpoint ADD COLUMN logged_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE advisor_runs ADD COLUMN recorded_at INTEGER NOT NULL DEFAULT 0;

-- THE ROWS ALREADY KEPT take their stamps from the instants their records carried, which no broker stamp beside them replaces: each node holds the same rows, so each backfills the same values. A clear's span is its two instants' difference, which one tracker took; one that is not positive keeps none.
UPDATE advisor_alarm_episodes SET raised_logged_at = raised_at;
UPDATE advisor_alarm_episodes SET cleared_logged_at = cleared_at,
    stood_for_micros = CASE WHEN cleared_at > raised_at THEN cleared_at - raised_at END
    WHERE cleared_at IS NOT NULL;
UPDATE advisor_run_progress SET logged_at = at;
UPDATE advisor_run_checkpoint SET logged_at = at;
UPDATE advisor_runs SET recorded_at = ended_at WHERE status != '';

-- The retention's and the window's cuts read the stamps; the instants' indexes served only those.
DROP INDEX advisor_alarm_episodes_cleared_idx;
DROP INDEX advisor_run_progress_at_idx;
DROP INDEX advisor_run_checkpoint_at_idx;
CREATE INDEX advisor_alarm_episodes_cleared_logged_idx ON advisor_alarm_episodes (cleared_logged_at);
CREATE INDEX advisor_run_progress_logged_idx ON advisor_run_progress (logged_at);
CREATE INDEX advisor_run_checkpoint_logged_idx ON advisor_run_checkpoint (logged_at);
CREATE INDEX advisor_runs_recorded_idx ON advisor_runs (recorded_at) WHERE status != '';
