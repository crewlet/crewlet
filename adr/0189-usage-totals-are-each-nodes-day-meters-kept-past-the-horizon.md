# ADR-0189: Usage totals are each node's day meters, kept past the horizon, under an epoch a restore renews

- **Status:** accepted
- **Authority:** `internal/usage`
- **Enforced-by:**
  - `internal/usage.TestEachNodesDayIsCountedOnceAndTheTotalsAreTheirSum`
  - `internal/usage.TestTheTotalsOutliveTheHorizonAndNeverFall`
  - `internal/usage.TestARestartedNodeNeverPublishesItsMetersBelowTheFleets`
  - `internal/usage.TestADaysMetersCountEveryTurnTokenAndToolCallBeforeTheCap`
  - `internal/engine.TestARestoreMintsTheUsageTotalsANewEpochAndKeepsTheirSource`
  - `internal/api.TestTheUsageTotalsAreCountedUnderTheStoredSeries`
- **Measured:** a meters record is 458 bytes encoded with eleven-digit figures, one per (node, company day), so the usage log's census grows by nodes times days and never by seats; a three-node fleet adds about 1,100 rows a year to `usage_meter_days`, which nothing sweeps.
- **Tag-status:** unreleased

## The decision

**The company's cumulative usage (`GET /operate/v1/usage/totals`) is the sum of
every node-day's meters**: each data node's usage publisher derives, with the
day's seat and person records and from the same derivation, one `meters` record
for its whole day (ended turns, their busy time, input and output tokens, and
MCP tool calls counted before a seat-day's entries are capped), publishes it
joined with what the fleet holds as every usage record is, and every applier
replaces the node-day's row in `usage_meter_days` under its monotone position
guard. **The horizon never sweeps that table**, so the 181-day sweep, a restart,
a drain and a node leaving lower nothing, and a node joining adopts the rows
with the rest of the estate. The record is version 10: a build that cannot read
it retains it and applies it once upgraded, so no node's rows depend on which
build swept a day.

**The totals are counted in a series the coordination store keeps**: a source
minted once with the estate and an epoch, both create-if-absent entries of the
positions register's `usage_totals` class. `crewlet restore` mints a new epoch,
since a restore takes the totals back to the backup's; a restore by hand purges
the epoch's entry and the first read mints one. Nothing else renews it.

## Why the obvious alternative is wrong

The obvious alternative is to fold a day's rows into a running total in the
applier at the moment the horizon sweeps them. In a rolling upgrade an older
build sweeps the same day without folding it, so two data nodes would answer
different totals for ever, and a reader moving between them would see the
totals fall. A table derived from the live rows at apply time fails the same
way. Records that only a build reading version 10 applies keep every copy
identical by construction.

A running total kept per node is wrong for the reason ADR-0020 gives for
deltas: a node that leaves can no longer carry its own total forward, and a
lost or repeated increment is a permanent miscount.

## What this does not decide

Which day a unit counts on, and on which node: that is ADR-0020's, and the
meters inherit it. It does not make the totals a linearizable read: the usage
log grants none, and an answer trails the log by the answering copy's lag.
