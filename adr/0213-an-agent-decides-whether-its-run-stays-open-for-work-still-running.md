# ADR-0213: An agent decides whether its run stays open for work still running

- **Status:** accepted
- **Authority:** `internal/sandbox`
- **Enforced-by:**
  - `internal/sandbox.TestAnAgentThatNeverAnswersIsLeftToTheDefaultPolicy`
  - `internal/sandbox.TestAHoldEndsAtTheFirstCheckNobodyAnswers`
  - `internal/sandbox.TestAnAgentsOwnWaitNeverPutsTheCheckOff`
  - `internal/sandbox.TestAnAgentThatCannotAnswerIsNotAsked`
  - `internal/sandbox.TestARunWhoseBoxStopsReportingIsEnded`
  - `internal/sandbox.TestAPersonsQuestionKeepsTheHold`
  - `internal/sandbox.TestAHeldRunThatAskedAPersonEndsOnceItsBoxRestsSince`
  - `internal/api/mcpbridge.TestAHoldThatCannotBeAnsweredIsAskedAgain`
  - `internal/api/mcpbridge.TestTheChoiceIsListedOnlyToARunThatIsAsked`
  - `internal/engine.TestAHoldIsCheckedAsTheSeatSays`
  - `internal/config.TestAHeldRunIsAlwaysChecked`
  - `internal/sandbox.TestAHeldRunsQuestionIsPutOnceAcrossAFailedPublish`
  - `internal/sandbox.TestAHeldRunsAnswerIsResumedOnlyWhereItsAgentNeverHadIt`
  - `internal/sandbox.TestAQuestionPutWhileHeldOutlivesAnEndingThatCanParkIt`
  - `internal/sandbox.TestAWithdrawalIsAnnouncedOnceItIsDecided`
  - `internal/sandbox.TestAWithdrawalIsAnnouncedAsItsRowEnds`
  - `internal/sandbox/executor.TestAHeldKimiRunAsksTheEngineAndEndsOnItsWord`
  - `internal/sandbox/executor.TestAKimiNoteDuringATurnKimiOpenedWaitsForIt`
  - `internal/sandbox/executor.TestAPendingKimiCronJobIsNamedInTheEndReport`
  - `internal/sandbox/executor.TestAHeldQwenRunAsksTheEngineAndEndsOnItsWord`
  - `internal/sandbox/executor.TestAHeldQwenRunSaysTheEnginesNoteOnlyThroughTheGate`
  - `internal/sandbox/executor.TestAHeldQwenRunNamesTheCronFireItsNoteCrossed`
  - `internal/sandbox/executor.TestAQwenNoteQwenCodeHoldsIsNotLost`
  - `internal/sandbox/executor.TestAnOpenCodeNoteQueuedBehindALongTurnIsNotLost`
  - `internal/notehelper.TestANoteSentWhileTheHookHoldsReachesTheAgentAtOnce`
  - `internal/sandbox/executor.TestAClaudeRunThatAsksIsGivenAStopHookThatOutlastsItsHold`
  - `internal/sandbox/executor.TestAClaudeRunEndedWithASubAgentAtWorkEndedWellOnlyByItsMark`
  - `internal/sandbox/executor.TestAHeldHermesRunAsksTheEngineAndEndsOnItsWord`
  - `internal/sandbox/executor.TestATurnOfHermessOwnIsOnTheRunsRecord`
  - `internal/notehelper.TestANoteThatCrossesTheRunsEndIsReadBeforeIt`
  - `internal/sandbox.TestARunWaitingForAPersonGoesOnInItsMeetAndThenWaitsAgain`
  - `internal/sandbox.TestAJobAMeetCarriedOnThatFailsWaitsForItsPersonAgain`
  - `internal/sandbox.TestAnAnswerReachesItsRunWhateverAMeetIsDoingWithIt`
  - `internal/sandbox.TestAMeetThatCannotCarryARunOnIsGivenUpNotTheRun`
  - `internal/sandbox.TestAnOlderPeerReadsARunToBeCarriedOnInAMeetAsWaitingForItsPerson`
  - `internal/engine.TestOnlyTheRunThatPostsWhatAMeetCameToGoesOnWithItsClose`
- **Tag-status:** unreleased

## The decision

**A run whose main agent ends its turn with sub-agents or shells still running
is held open, or ended, by what that agent chose.** It chooses with
`finish_run`: `end` stops all of it, `keep_open` waits for the work it names.
The box asks the engine as its main agent comes to rest, naming what still
runs; the engine answers from the choice on the run's record: put this note to
the agent, hold, or end.

**A choice is for the work its agent knew of**: what its turn, from rest to
rest, and those before it started, or the work it named. A box says how long ago
the turn that started a piece of work opened, an age and never an instant, since
its clock is not the engine's. Work of a later turn is asked about, and where a
box can't tell, the choice covers it.

**Silence loses no more than it did.** An agent that chose nothing is asked
twice. Then the default policy applies, one rule for every harness: its
sub-agents are waited for, its shells end with the run. An agent with fewer
than the two agent steps an ask costs left under its cap is not asked.

**Nothing bounds a hold in all.** Every check interval (two hours unless the
company or the seat says otherwise) the agent is asked again, and the hold goes
on only while it answers that it should. A check nobody answers ends the run,
and so does any other note its agent could not be given for a whole interval.
A limit on the whole hold would cut a long build its agent is right to wait
for, and one long enough not to would leave a hung command holding a seat for
most of a day.

**Waking later is no third choice.** A message, a colleague's answer, a watched
item and a schedule each start the seat's next turn already, so an agent that
wants one sets it and ends its run. A third value would be a second way to
write the same record.

**A question to a person keeps the hold.** It is put to them at once, once
across engines (a claim, a publish keyed by the job, a mark), and the run holds
on for its work; with nothing left running it parks on the question as an
unheld run does. Their answer, recorded in one write that finds the run held or
parked, is the agent's next note. A run that ends before its box records that
note given is resumed with the answer instead, so the agent has it once, never
twice. The question stays on the record until the box takes the answer, so a
run that parks first still waits on it.

**An end only the engine made keeps a question put; one that spends the turn
withdraws it.** A box gone silent, a script past its harness, or an end no
record explains parks the run on a question the person already has, even one
whose put was claimed and never marked, since its announcement may be out. The
turn cap and the wall-clock deadline leave no turn to act on an answer, so
there the question is withdrawn: cleared from the record in the collection that
ends the run, in the same write that marks it withdrawn and records a deadline's
end, so a retried collection decides as that one did; said in the run's report;
and then announced to the person, as an answer recorded `withdrawn` that closes
it: every collection that finds the mark publishes it, and so does the ending
that takes the row, each publish under one identity collapsing into one record,
never one for a question still waiting.

**A question only the run's end puts ends the hold**: a held call, or a
person's question no landed report put. A report the engine turns away holds
it no longer: once the box has tried to report at rest since it was asked, the
node that launched the run ends it, and it parks as if the box had been told to
end. A run that stopped for its own call or another run keeps nobody waiting
and had no warning: its sub-agents get one check interval.

## Why the engine answers, and not the box

The choice arrives over the run's bridge at whichever node holds the seat, and
a run outlives that node: state kept in the box would be read by nothing but
the box, and one answer per harness would be as many copies of one rule. On the
run's record, any node answers the same, and the dashboard shows what a run is
held for from the same fields.

**An unreachable engine is never the agent's silence, nor the box's.** A box
turned away, by a store that did not answer or a seat on its way to another
node, asks again. Only an answer, or a run that is over, ends it. An end is kept
on the record, so a box that lost it is told it again.

**A silent box is the engine's to end.** It can ask its agent nothing, so no
check would end its run. The node that launched it times the silence in its own
memory, so a node that was itself away does not read its absence as the box's.
Past the bound on every other silence of a run's host it asks the box when it
last tried to report, and ends the run only where that too is as long ago, or
where the box could not be read to say for as long again, recorded as that. A try
is no report, though: where none has landed for a whole check interval, the
agent was not asked again, and the run ends as that too. A report the engine
itself turned away, as while the seat moves, starts that interval over, three
intervals at most.

**An id nobody lists is asked about, not refused.** `finish_run` cannot tell a
mistyped id from work started in the same turn, which no box has listed yet. The
box's next list can, so the agent is told then, and until it answers the run is
held for everything.

## Consequences

- A runner asks only once it can list what runs, put a note in front of its
  resting agent and end its harness cleanly. Until then its run ends as its own
  script and its harness have it, which wait for sub-agents to differing
  degrees, and `finish_run` is not listed to it.
- A held seat is busy: its next message waits or reaches the run as a note, at
  once though its agent rests in a hook that waits on the engine, and a reply
  answering the question it put is the run's answer, not a message.
- A note never costs the harness a turn of its own: one that comes while the
  harness tells its agent of a task's end or fires a job it scheduled waits for
  that turn to end. Its schedulers stay on, so a job still pending as the run
  ends is named in its report: a later run of the session may fire it.
  A harness that starts a scheduled job's turn without asking (Qwen Code
  0.28.4) can still have one cross a note sent the same instant: it folds the
  job's prompt into the note's turn and may drop the fires queued behind it
  (measured). The run's report names them; firing such jobs through the seat's
  own follow-ups is #2806's.

## Amendment: a meet carries a run on beside its question

**A run parked on a question to a person is carried on by a meet's message, the question still put** ([ADR-0169](0169-a-seat-runs-up-to-its-cap-of-runs-one-per-conversation.md#amendment-a-run-that-waits-for-a-person-goes-on-in-a-meet)). The job this opens holds the question as a held run's does: an answer is recorded on the row as the job works and said to its agent, and the job's end parks the run on the question with nothing announced.

**The job ends in the wait it came from.** One that fails or is lost, and a meet that cannot be gone on with at all, leave the run out of its meets and waiting for its person: what a person was asked is no meet's to lose. What withdraws a question is what withdrew it before, and the agent, which may find the meet settled it.

**A question keeps one name for as long as it waits**: the job that asked it, on its announcements, on the run's row (`asked_in`) and in its answer. A person who reads it before the meet and answers after is answering what they read.

**Only a question answered in words is gone on beside.** One that asks leave to do something, a held call or a harness's own prompt, holds the step the run would take next.

**The close of a meet is no reason to go on**, but for the run that posts what the meet came to. Any other would open a job to be told that it may stop.

**Why not the obvious ways.** Closing the question for the meet and asking it again puts it to the person twice, and loses the answer they give between. A turn of its own beside the parked run, or a fork of its session, leaves two sessions that each know half of the work. A wait of its own for the meet on the row, in place of the question, would read to an older build as a run that waits for nobody.
