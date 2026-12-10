# ADR-0202: Busy time is counted a segment at a time, on the days its seconds fall on, while the segment runs

- **Status:** accepted
- **Authority:** `internal/usage`
- **Enforced-by:**
  - `internal/usage.TestARunningTurnsBusyTimeIsCountedAsItRunsAndSettlesToItsDuration`
  - `internal/usage.TestANodeStoppedMidTurnKeepsWhatItCountedAndCountsNothingTwice`
  - `internal/store.TestATurnsBusyTimeIsItsSegmentsSpansOnTheDaysTheyFallOn`
  - `internal/store.TestARunningSegmentCountsUntilItsRecordStatesItsSpan`
  - `internal/store.TestAKeptSettleOfALongSegmentMarksTheDayItStarted`
  - `internal/engine.TestASegmentRunsFromItsStartUntilItsCompletion`
- **Measured:** reading a busy day's segments (forty seats, a thousand turns) adds about 30 ms to its derivation (207 against 177 ms, `internal/store.BenchmarkUsageForDay` at `-benchtime 10x -count 3` on twelve vCPUs of an AMD EPYC Rome), inside the 150 ms a derived day may add to the fifteen-second tick; a day a running segment overlaps is derived every tick, as a day whose turns keep moving its fingerprint already is.
- **Tag-status:** unreleased

## The decision

**A seat-day's busy time (`busy_ms`, and so the totals' `compute_seconds`) is
the part of every turn segment's span that falls inside the day**, whatever
turn the segment belongs to and whether that turn has ended. A segment is one
stretch a turn holds a seat: from its `agent_turn_started` to its
`turn_completed`, parked or ending. Each completion states its own start and
span and is kept by exactly one data node, so each data node counts the
segments it keeps (`internal/store`'s usage day), a segment across midnight
counts on both days, and a turn's days hold exactly the duration its tally
states once its last segment is in. What a turn's tally says is unchanged, and
so is every other turn statistic: a turn still counts as run, with its
duration, on the day it ends.

**A segment still running counts from its start to each flush.** The engine
keeps the segments its process runs, entered as a segment's start is published
and left as its completion is, each under the instant its start record states
(`internal/engine`'s `busySegments`), and hands them to the usage publisher
every tick. A day a running segment overlaps is derived on every tick rather
than when its fingerprint moves; its completion then states a span at least as
long, so the day never derives smaller, and the publisher's join with the
fleet's record covers the moment between the two.

**A segment's record changes the days before it.** The day before is
fingerprinted with every kept completion after it whose segment began inside
it, and a kept custody settle marks the day its oldest segment began, so a
segment counted at its end by a node that did not run it reaches every day it
touched.

**The park is not busy time.** The time a turn waits while its executor runs
in its box, or on a person, holds no seat and is not counted here, as the tally
never counted it. The box's own time is `box_seconds`, read from each pod's
record (ADR-0197).

## Why the obvious alternative is wrong

The obvious alternative keeps a turn's busy time on the day its tally lands and
adds a running figure beside it until then. The running figure has already been
published when the tally lands, every figure of a day only grows (ADR-0020's
join), and so the turn's seconds count twice: once while it ran, once at its
end. Settling it needs to know which seconds were counted where, which is the
per-segment split by another name.

A progress record written by the turn every few minutes would be a second
source of the same seconds, its cadence a knob, and a turn that stopped between
two of them would leave its days short of the tally.

## What this does not decide

A node without `data` publishes no day (ADR-0020), so its running segments
count only once their completions reach the data node that keeps them; their
seconds then land on the days they fell on, no fewer. A data node that stops
mid-segment keeps the seconds it published (ADR-0190 never lowers a total);
the day's later busy time fills them before it adds more, so a day ends at
the larger of the two, never their sum. Whether the executor's box run should
count as busy time is a change to what the meter means, not when it appears,
and is not made here.
