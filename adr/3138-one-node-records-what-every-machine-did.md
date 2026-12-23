# ADR-3138: One node records what every machine did, on the Advisor's log

- **Status:** accepted
- **Authority:** `internal/advisordomain`
- **Enforced-by:**
  - `internal/engine.TestAMachineThatIsGoneIsInNoLaterMinute`
  - `internal/engine.TestAMinuteHoldsEachReadingOfAMachineOnce`
  - `internal/engine.TestAMinuteTheLogRefusesIsWrittenAgain`
  - `internal/advisordomain.TestWhatAMachineDidAddsUpInEverySpan`
  - `internal/advisordomain.TestAMinuteOfTheMachinesDeliveredAgainAddsNothing`
  - `internal/advisordomain.TestAMachinesFinerRowsGoAsItGainsNewOnes`
  - `internal/advisordomain.TestAWeekOfFiftyMachinesFitsTheLog`
- **Measured:** a day of the records is 0.92 MB of the log and 1.15 MB more for each node. Each data node's operation ledger keeps a row of about 150 bytes for each record for 30 days: 6.5 MB for a record a minute.
- **Tag-status:** unreleased

## The decision

What each node's machine did is kept for 30 days in the replicated estate, so
that it can be read when the machine is gone. **One node at a time writes it, for
all of them.** The holder of the `machine-history` duty reads every node's newest
reading off its node status row every 15 seconds, adds each reading once to that
node's minute, and when a minute is over writes one record of it to the Advisor's
log. A reading counts only once the holder has seen the node's row move: a row
outlives its node by a while, and one that stands still says nothing about now.

Each data node adds a record's figures to a row of each width they are kept by.
What a record holds is sums, so the rows can be added up again into any wider
span, and the widths and how long each is kept are on the record, so every copy
drops the same rows whichever build applies it.

**What it gives up is the holder's own end.** The minute the holder was counting
dies with it, and nobody counts until a peer takes the duty: about a minute and a
half. A fleet of one loses its last minute whenever it stops.

## Why the obvious alternative is wrong

The obvious shape is each node writing its own. A machine that dies takes with it
what it had not written yet, which is the minute people come back to read. And
every record is a row of every data node's operation ledger for 30 days, so a
record a minute from each node costs each data node 6.5 MB a node, more than the
history itself.

The other shape is to keep nothing and ask each node for its own days, as a turn's
detail is read (ADR-0021). That cannot ask a node that is gone.

## What this does not decide

What a machine's figures are (`internal/machine`), who may read them, and how they
are shown.
