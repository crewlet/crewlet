# ADR-0207: Busy seconds are a turn's wall time less its wait on a person, counted per agent

- **Status:** accepted
- **Authority:** `internal/usage`
- **Enforced-by:**
  - `internal/store.TestATurnsWorkingTimeIsItsWallTimeLessItsWaitOnAPerson`
  - `internal/store.TestARunningParkCountsToItsListingAndOnceByItsRecord`
  - `internal/sandbox.TestAParkIsCountedFromItsParkOrItsTakeOver`
  - `internal/sandbox.TestAParksWaitOnAPersonIsItsQuestionToItsAnswer`
  - `internal/sandbox.TestEveryWriteThatMovesARunToANewOwnerDatesTheTakeover`
  - `internal/engine.TestANodeCountsTheParksOfTheRunsItHoldsAndNoOther`
  - `internal/api.TestNoAgentsBusySecondsFallAcrossNodesAndTheAgentsSumToTheCompanys`
  - `internal/api.TestACaughtUpCopyHoldingLessOfAnAgentBeginsANewEpoch`
  - `internal/api.TestTheAgentsListStopsAtItsBoundAndSaysWhatItLeftOut`
  - `internal/api.TestACopyOnANewerGenerationHoldingLessOfAnAgentLeavesTheMarksPosition`
  - `internal/usage.TestADaysMetersCountEveryTurnTokenAndToolCallBeforeTheCap`
  - `internal/sandbox.TestAParkAfterAMeetsJobWaitsFromThatJobsEnd`
- **Measured:** reading a busy day's working stretches beside its segments (forty seats, a thousand turns) derives the day in 220 to 229 ms, and the same day with twenty-nine days recorded after it in 248 to 262 ms (`internal/store.BenchmarkUsageForDay` at `-benchtime 5x -count 2` on twelve vCPUs of an AMD EPYC Rome), against ADR-0202's 205 and 212 ms; the read seeks only the stretches overlapping the day.
- **Tag-status:** unreleased

## The decision

**The usage totals' `busy_seconds` is the wall time agent turns were in
progress, from each turn's start to its end, less the time its run waited on a
person's answer**, counted per agent and summed. The time a turn holds a seat
(`compute_seconds`, ADR-0202) is part of it, and so is the time it is parked on
its run: its executor running in its box, waiting for memory to start, or
waiting on what the engine answers (another run, its own calls). Waiting on a
person is the gauges read's notion, `sandbox.PendingRun.WaitsOnPerson`: a
question the engine does not carry on itself, from when it was asked to when
its answer is recorded, or a meet carries the run on beside it
([ADR-0213](0213-an-agent-decides-whether-its-run-stays-open-for-work-still-running.md#amendment-a-meet-carries-a-run-on-beside-its-question)),
whose job's end begins the wait again.

**Each segment's record states the park before it.** A run's record dates its
park (`parked_at`, the parking segment's measured end) and a takeover by a new
owner (`claimed_at`), which every write moving the run to another owner dates
(a fence, a claim to resume, a revived answer, a claimed or revived wait, a
relaunch); the park counts from the later of the two, so the seconds an owner
that left counted are never counted again by the next. A close of a parked
turn states its park only on the run's owner. The
`turn_completed` of the segment that resumes the turn, or of the close a
person's stop makes, carries that park (`park`: its start and the wait on a
person inside it). Its working stretch runs from the park's start to the
segment's end, so a turn's stretches abut and sum to its wall time less its
waits, each stated once, by the node that ran the segment, and counted on the
days it falls on exactly as ADR-0202 counts a segment (`internal/store`'s
usage day, indexed by node/0077).

**A park still running is counted by the node holding its seat**, from the
waiter's listing of the fleet's runs, which every node already reads each
pass: a parked run whose owner is this process counts from its park to the
listing's instant, a wait on a person still open cut out. Its resumed segment
counts the same park while it runs, and its record settles it; a park the
store holds the record of counts by that record alone.

**Per agent, kept past the sweep.** A seat-day's working time rides its
record (`turns.working_ms`) and every node-day's meters
record names each agent's (`meters.agents`, by the seat's derived id,
ADR-0013, a UUID; a seat under any other id names no agent), applied into
`usage_meter_agent_days`, which the horizon never sweeps, as ADR-0190 keeps
a node-day's meters. An agent's total is the sum of its node-days, each
joined by max; the epoch's high-water mark keeps each
agent's largest answered total beside the meters'; `busy_seconds` is the sum
of the agents' totals, each rounded down, so the agents sum to it exactly.
A seat removed, or renamed (a new handle derives a new id), keeps its total.
The answer lists at most 4,096 agents (`coord.MaxUsageAgents`), which keeps
the mark's entry under 256 KiB; past that it lists the largest totals and
says how many it left out, whose seconds stay in `busy_seconds`.

## Why the obvious alternative is wrong

The obvious alternative counts the box from each launch's own record
(`executor_collected` states a launch's start and duration) beside the seat
time. It leaves out every wait the engine answers, a run waiting on another
or on its own calls, which is the turn at work; and a launch overlaps the
segment that started it and ends before the resume begins, so the two would
need a per-turn union no node can form from the records it keeps.

Reading the parks off the run records in the coordination store when the
totals are asked would count what is parked now and forget it once the run's
record is deleted, which happens as the turn ends.

## What this does not decide

A run that fails without its turn resuming (`executor_failed`) states no
segment, so its last park is counted only as it passed, by the node holding
its seat; a node that did not count it then never does. A node without
`data` counts no park while it runs; the record of the segment that ends it
counts it when it reaches the data node that keeps it. An organisation
renamed mid-park derives new agent ids; the park is counted under the new id
when its record lands.
