# ADR-2865: A run's harness finishes its own passes after the turn

- **Status:** accepted
- **Authority:** `internal/sandbox`
- **Enforced-by:**
  - `internal/sandbox.TestPendingStoreContract`
  - `internal/sandbox.TestAnEndingWaitsInFinishingForItsPassesAndGoesOnAtTheirEnd`
  - `internal/sandbox.TestTheCollectionAtOverChargesOnlyPastTheAnswer`
  - `internal/sandbox.TestARelaunchWaitsForItsTurnsPassesAndCollectsThem`
  - `internal/sandbox.TestAnAnnouncingEndingCutsThePassesInItsOwnRead`
  - `internal/sandbox.TestPassesLostWithTheirHostPublishTheAnswersSpend`
  - `internal/sandbox.TestAFinishingRunKeepsItsKeysAcrossItsMoveUntilItEnds`
  - `internal/sandbox.TestAStopLeavesEveryRunItDoesNotEndAsItWas`
  - `internal/sandbox.TestTheWatchReadsOnlyCappedRunsItsNodeDrives`
  - `internal/sandbox.TestTheFilerAndTheBoxsTakesShareOnePredicate`
  - `internal/api/livestate.TestAFinishingRunStaysUntilItsPassesEnd`
  - `internal/engine.TestASecondTurnNeverStartsInAFinishingRunsConversation`
  - `internal/engine.TestAWaitParksAndIsAnsweredOnEachWayItsRunLeaves`
  - `internal/sandbox.TestAJobItsBoxSaysIsFinishingIsRecordedInItsPassesThenAnswered`
  - `internal/sandbox.TestAFrameAndAnEndingDecidedUnderItChargeAndPublishOnce`
  - `internal/sandbox.TestAJobInItsPassesIsHeldToItsTurnCap`
  - `internal/sandbox.TestTwoNodesCollectingOneJobsPassesChargeAndPublishThemOnce`
  - `internal/sandbox.TestThePassesPollWritesTheirVerdictThenAnnouncesIt`
  - `internal/engine.TestOnlyUnreadMailHastensAFinishingRunsPasses`
  - `internal/sandbox.TestAPassesCollectionWhoseRecordFailsHandsItsChargeBack`
  - `internal/sandbox.TestACollectionWhoseClaimWasTakenOverIsBusyAndHandsItsChargeBack`
  - `internal/sandbox.TestARunInItsPassesParksOnWhatItAsked`
  - `internal/sandbox.TestPassesCutAfterAGoodAnswerLeaveASuccessfulLaunch`
  - `internal/sandbox.TestTheAnswersVerdictIsTheLaunchsWhateverItsBoxHoldsAtOver`
  - `internal/sandbox.TestPassesCutBeforeTheAnswerWasReadLeaveItAGoodOne`
  - `internal/sandbox/executor.TestAQwenRunInItsPassesIsJudgedByItsTurn`
  - `internal/sandbox.TestAWholeClaimHandedBackIsAnnouncedAgain`
  - `internal/sandbox.TestPassesNobodyCanReadAreGivenUp`
  - `internal/sandbox.TestPassesEndedBeforeTheirHostWentAreAnnouncedByTheWatch`
  - `internal/sandbox.TestARetiredSeatsRunHasItsPassesCut`
  - `internal/sandbox.TestARetirementCutsThePassesOfAFinishingRun`
  - `internal/sandbox.TestAJobLostAtItsAnswersReadTakesItsPassesWithIt`
  - `internal/sandbox.TestAMessageShortensThePassesARelaunchWaitsOn`
  - `internal/sandbox.TestAJobWhosePassesWereEndedIsAskedToEndOnce`
  - `internal/sandbox.TestAMessageTheEndingGivesBackShortensThePasses`
  - `internal/sandbox.TestAnEndingThatFailsAfterItsPassesWereCollectedIsRetried`
  - `internal/sandbox.TestACollectionWhoseAnswerWasLostStillEndsTheRun`
  - `internal/sandbox.TestPassesCutShortLeaveTheSessionWhole`
  - `internal/sandbox.TestPassesLostWithTheirBoxNameTheMemoryUntaken`
  - `internal/engine.TestEveryMessageAnEndingWaitsOnShortensThePasses`
  - `internal/sandbox/executor.TestAnOpenCodeRunsServerIsHeldForItsTidyUp`
  - `internal/sandbox/executor.TestOpenCodesTidyUpGetsNothingOfTheRuns`
  - `internal/sandbox/executor.TestOpenCodesTidyUpIsNoStepOfARuns`
- **Tag-status:** unreleased

## The decision

**A harness that runs passes of its own after a turn (saving its memory,
reviewing its skills) runs them, and the turn does not wait.** Its runner
writes a marker as its turn's answer is ready, naming the passes and their
bound. The node that launched the box records them on the run's row once
(`RunPasses`), its bound counted on the store's clock, and announces the
turn's answer at once; the claim reads only the answer (`BoxReadAnswer`),
charges it, records that charge in a write of its own, and resumes the turn.

**A pass may begin beside the turn and go on past it.** OpenCode tidies its memory up
in a session of its own from its server's start, and that server ends with the run. So
the run's script holds the server once the answer is out, for as long as the tidy-up
works. Sharing it, the tidy-up is given the run's tools and its standing instructions
too, the one to write the run's report among them (measured on 2.7.0): the run's plugin
takes both out of its requests, or it would answer for the run.

**The row's verdict is the authority; the announcement is a nudge.** The
launching node's poll writes how the passes ended (done, cut at their bound or
the turn's cap, lost with their box), and a stop or another ending writes its
own; the first end stands. Their end is announced as `executor_passes_over`,
and whoever acts reads the row.

**The answer's verdict is the launch's.** Whether the run succeeded, its error
and which report it gave are settled as its answer is read, and kept on the row
(`RunPasses.Verdict`); the collection at their end adds only spend, passes,
session and memory. Asking a job in its passes to end is how the engine ends the
passes, never an end of the run: a job in them is judged by the status its
marker states and its turn's own requests, so what it asked a person stands. Nor
does it cut the session off, which the turn had ended by itself. The row holds
the report's digest, not its text: a report the box no longer holds as it was is
left out of the record, which says so.

**A turn that ends while its passes run waits for them in `finishing`.** Only
an ending that announces nothing (the turn came back) moves there: its record
holds no slot of the seat and keeps its keys, so its conversation's mail waits
aside as behind a run parked on another (ADR-0176), the box is kept from every
sweep and counted in the kept-box budget, and the ending goes on at their end:
the box read whole (`BoxReadPasses`), what the passes spent charged past what
the answer charged, the launch's one record published with the whole job's
spend, then kept or reclaimed. The announcement carries the collection alone: an
ending whose later step fails is kept for the node's own retry, as every ending
is; a copy that finds the passes collected goes on with an ending not kept. Every other ending (a stop, a loss, the cap, the
deadline) ends the passes with its own verdict and reads them in its own read.

**A relaunch of the same turn waits in its frame.** The store refuses a launch
over a job whose passes run; the frame settles its reservation, reads the row
on the capture tick, collects them once they hold a verdict or pass their bound
(the read ends them), records them lost where the box stays out of reach past
that bound, the job-end budget and the host grace, and opens again. It occupies
the seat's control loop as a resumed turn's run does; only the turn's deadline
fails it. A charge or record the frame made lands whatever ending was decided
under it, so the ending charges and publishes none of it again.

**One collection at a time.** Every collection of the passes claims them on
the row before it reads the box, under the seat's lease, and writes its charge
and record only under that claim. Another collection, on this node or another,
finds them busy and is retried; the seat's next holder takes a claim over as it
takes a claimed run. A collection that records nothing hands back what it
charged and published with its claim. The lease is the caller's: a retirement
ends a gone seat's runs under its own, which no seat host holds. So the job is charged and published
once, but for a holder whose lease lapses mid-read, whose charge the next
holder makes again, as it does an answer read's (#2872).

**A box nobody can read is given up**, by the collecting node's clock: a host
silent for the host grace, as a stop's read gives it up, any other failure after
a running job's give-up window. The passes are then collected unread, with the
answer's spend, a lower bound, and what the harness's memory changed named
untaken. Only the launching node announces an end, so once
it has left the fleet for the host grace the launch-node watch announces it, a
verdict written before it went included. A claim that took the passes whole and
read no box gives them back with its release, and a job lost at its answer's read
takes its passes with it in the write that records the loss.

**The cap holds the passes.** Their requests are the job's, so the turn cap's
watch counts a job in its passes as it counts a working one, and cuts them past
the cap; a marker the agent wrote takes the job out of nothing. What of them is an
agent's step is the runner's count to say. OpenCode's leaves the tidy-up out, which
would use up the steps of a turn that is not over. A cut or a stop
written while the job runs has the launching node's next poll ask it to end, for
its collection may wait on a turn that works for an hour. A colleague's
`wait_for_run` is answered from the end the turn owes as it ends, never held for
the passes.

**A waiting message brings their end forward, once.** The conversation's next
turn needs the box, so its message waits; the first one the run never read
leaves the passes 30 seconds, by moving their bound on the row, which the box's
node reads as it reads the harness's own. A later message, or the seat's next
holder, moves nothing. Mail that waited while the run worked is judged again as
the run comes to finishing, so a message the run read and answered cuts nothing.
One it read and never answered is given back by the ending, which waits on the
passes, so it leaves them the same 30 seconds from the turn's end, written
before the run moves to `finishing`, where a next holder asks nothing of it. So
does one sealed under a key the node does not hold, whose wait for the key runs
from the passes' end. The passes a
relaunch waits on are shortened the same way, from when its frame starts to wait.

**A launch waiting for their room does too, only where the answer is held up.**
The passes hold the run's room on its node, and a launch waiting for room holds
the turn slot and the control topic the answer is claimed through, so the two
could wait for each other until the passes' bound. An answer still unclaimed a
poll's interval after they began, with a launch waiting, leaves them 30 seconds.
One claimed in time leaves them whole, or a seat on a full node would never
finish writing down what it learned.

**How a pause and its kin end them.** A pause that stops running work stops
them; a pause that does not lets them run to their bound. Retiring the seat,
the turn's cap and its deadline cut them. A seat moving to another node goes
on: the next holder counts the run finishing. A restart of the box's node goes
on for a box that outlives it and loses the passes of one that does not.

## Why not the obvious alternatives

**Wait for the passes before answering.** A memory pass can take minutes, and
the person waits on work that is not theirs.

**Answer and kill the box.** The passes are the harness's own memory of the
turn; killed, the seat forgets what it learned.

**Hold the slot until they end.** The seat could start no other conversation
while a box saves notes, and the cap would count work nobody asked for.

**End them as a message comes.** A conversation with quick replies would never
have its memory saved: every reply would cut the turn before it. Thirty seconds
is a judgement, not a measurement.

**Let the message wait them out.** Minutes, on work that is not the writer's.

## Consequences

- A launch's record is published once, at their end, and counts in the windows
  of its first charge, so a launch's spend is one day on both counters.
- A message, a wake or a late call filed while the passes run would wait on a
  job that never reads it, so none is filed: the filer and the box's takes
  read one predicate (`PendingRun.TakesItems`). One filed between the marker
  and its record is carried by a relaunch or reported by the ending.
- The dashboard and the live state show the run as `finishing` until their end.
