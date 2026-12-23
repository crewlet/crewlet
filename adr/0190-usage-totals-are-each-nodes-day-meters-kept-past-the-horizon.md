# ADR-0190: Usage totals are each node's day meters, kept past the horizon, under an epoch renewed whenever they go back

- **Status:** accepted
- **Authority:** `internal/usage`
- **Enforced-by:**
  - `internal/usage.TestEachNodesDayIsCountedOnceAndTheTotalsAreTheirSum`
  - `internal/usage.TestTheTotalsOutliveTheHorizonAndNeverFall`
  - `internal/usage.TestARestartedNodeNeverPublishesItsMetersBelowTheFleets`
  - `internal/usage.TestADaysMetersCountEveryTurnTokenAndToolCallBeforeTheCap`
  - `internal/engine.TestARestoreMintsTheUsageTotalsANewEpochAndKeepsTheirSource`
  - `internal/api.TestTheUsageTotalsAreCountedUnderTheStoredSeries`
  - `internal/api.TestAReaderMovingBetweenNodesNeverSeesATotalFall`
  - `internal/api.TestACaughtUpCopyHoldingLessBeginsANewEpoch`
  - `internal/usage.TestADaysMetersAreTheSumOfItsRowsAfterTheLogLostSome`
  - `internal/api.TestACopyHoldingARecordItCouldNotApplyNeverBeginsAnEpoch`
- **Measured:** a meters record is 458 bytes encoded with eleven-digit figures, one per (node, company day), so the usage log's census grows by nodes times days and never by seats; a three-node fleet adds about 1,100 rows a year to `usage_meter_days`, which nothing sweeps.
- **Tag-status:** unreleased

## The decision

**The company's cumulative usage (`GET /operate/v1/usage/totals`) is the sum of
every node-day's meters**: each data node's usage publisher sums the day's seat
and person records as it publishes them, each joined with what the fleet holds,
and adds what the fleet holds of every seat and person of the day its
derivation lost whole (ended turns, their busy time, input and output tokens,
and MCP tool calls counted before a seat-day's entries are capped), into one
`meters` record for its whole day, published joined with the fleet's as every
usage record is, and
every applier replaces the node-day's row in `usage_meter_days` under its
monotone position guard. **The horizon never sweeps that table**, so the
181-day sweep, a restart, a drain and a node leaving lower nothing, and a node
joining adopts the rows with the rest of the estate. The record is a kind
of its own (`Subject.Kind meters`): a build that cannot read it retains it and
applies it once upgraded, so no node's rows depend on which build swept a day.

**The totals are counted in a series the coordination store keeps**: a source
minted by the first read, and an epoch, both create-if-absent entries of the
positions register's `usage_totals` class. **The epoch carries the largest
totals answered under it** and the usage log position they were read at, raised
by compare-and-set on every answer, and every answer is the larger of the
answering copy's sum and those, meter by meter, so a reader moving between
nodes never sees a total fall. A copy whose applied prefix (never its
checkpoint, which moves past a record it retained without applying) is on the
mark's generation and at least as far as its position, yet holds less, proves
the totals went back, and it mints a new epoch. It cannot see a restore that
brought the mark back with the rows, nor one across a re-anchor of the usage
log, so a restore still renews the epoch itself. `crewlet restore` mints one too, since a restore takes the totals back
to the backup's; a restore by hand purges the epoch's entry and the first read
mints one.

**The kubernetes boxes' meters join the totals from the box meter**
([ADR-0197](0197-the-fleet-counts-every-kubernetes-box-once.md)), the fleet's
one counter in the coordination store rather than a node's day. Each answer
reads it after the epoch's mark, so it holds at least every box figure the
mark was raised to, and one that holds less proves the totals went back and
mints a new epoch, as a caught-up copy holding less does.

## Why the obvious alternative is wrong

The obvious alternative is to fold a day's rows into a running total in the
applier at the moment the horizon sweeps them. In a rolling upgrade an older
build sweeps the same day without folding it, so two data nodes would answer
different totals for ever, and a reader moving between them would see the
totals fall. A table derived from the live rows at apply time fails the same
way. Records that only a build reading the kind applies keep every copy
identical by construction.

A running total kept per node is wrong for the reason ADR-0020 gives for
deltas: a node that leaves can no longer carry its own total forward, and a
lost or repeated increment is a permanent miscount.

## What this does not decide

Which day a unit counts on, and on which node: that is ADR-0020's, and the
meters inherit it, a day published too high included. It does not make the
usage log's reads linearizable: the usage log grants none, so an answer can
trail what was published by the answering copy's lag, and only the epoch's
largest answered totals keep it from falling.
