# ADR-0167: A busy seat's wake from its run's requester, about the run's work, joins the running run

- **Status:** superseded
- **Superseded-by:** ADR-3065
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestARequestersFollowUpJoinsTheRunOnceAndItsDeliveryIsSkippedNamingTheTurn`
  - `internal/engine.TestAWakeTheRunReadBindsItsTurnAndSpeaksForNoOther`
  - `internal/engine.TestAnUnreadOrRefusedWakeRunsAsATurnOfItsOwn`
  - `internal/engine.TestAWakeIsClaimedByTheKeysItsDeliveryIsDroppedBy`
  - `internal/engine.TestARouterLivesWhileItsSeatIsBusyAndEndsWithTheEngine`
  - `internal/engine.TestTheRoutersOutcomesAndRulesAreClosed`
  - `internal/sandbox.TestTheSeatsRouterIsToldWhenItsRunsHoldItAndWhenTheSeatGoes`
  - `internal/queue/memory.TestConformance`
  - `internal/queue/jetstream.TestConformance`
  - `internal/coord/kv.TestFleetContract`
  - `internal/usage.TestASeatsDayNamesTheFieldsItCarries`
  - `internal/store.TestTheTurnLedgerIsReadOffTheRecordsThatEndTurns`
  - `internal/engine.TestAWakeIsAboutWhatARunWroteByExactIdentity`
  - `internal/engine.TestAWakeAboutARecordTheRunWroteReachesTheRunningRun`
  - `internal/sandbox.TestPendingStoreContract`
  - `internal/events/types.TestAWrittenSetHoldsEachRecordOnceAndDropsNothingAtItsBound`
  - `internal/agent/builtin.TestAWriteRecordsWhatItWroteOnceItLanded`
  - `internal/api/mcpbridge.TestABridgedCallRecordsWhatItCommitted`
  - `internal/chatlet.TestAReplyIsStampedWithTheConversationThePostRecords`
  - `internal/engine.TestAMessageHandedBackRunsAsItsWritersOwnTurn`
  - `internal/engine.TestAMessageReadAndKeptBindsTheTurnsDeliveryCheck`
  - `internal/engine.TestEveryWriterAReadWakeOwesAnAnswerHoldsTheTurn`
  - `internal/engine.TestAHandedBackMessageIsWorkedOnce`
  - `internal/engine.TestAClaimAfterAHandBackDropsNothing`
  - `internal/engine.TestNoDropFollowsAHandBackWhicheverKeyWouldDropIt`
  - `internal/engine.TestNoHandBackFollowsADropWhicheverKeyDroppedIt`
  - `internal/engine.TestAHandBackMarkedAsDispatchDecidesKeepsTheDelivery`
  - `internal/engine.TestAClaimAfterADropDoesNotLetTheMessageBeHandedBack`
  - `internal/engine.TestADeliveryWhoseMarksCannotBeReadIsKept`
  - `internal/engine.TestAHandedBackMessageOwesTheRunNothing`
  - `internal/engine.TestHandBackRefusesAMessageTheJobWasNeverHanded`
  - `internal/engine.TestAMessageAlreadyDroppedAsJoinedIsNotHandedBack`
  - `internal/engine.TestAHandBackAndADropAtOnceNeverBothStand`
  - `internal/engine.TestAMessageWhoseOwnTurnRanIsNotHandedBack`
  - `internal/engine.TestAMessageTakenOverIsWorkedOnlyOnceAnswered`
  - `internal/engine.TestAMessageHandedBackMayBeHandedBackByAnotherRun`
  - `internal/sandbox.TestAnEndingSettlesARecordHoldingWakesAlone`
  - `internal/chatlet.TestAHandedBackMessagesReceiptSaysItWaitsForItsOwnTurn`
  - `internal/engine.TestARunThatEndsWithoutAnsweringAMessageGivesItBackOnce`
  - `internal/engine.TestAnAnsweredMessageIsNotGivenBack`
  - `internal/engine.TestAStoppersOwnMessageEndsWithTheStop`
  - `internal/engine.TestACompletedTurnGivesBackOnlyWhatItDidNotAnswer`
  - `internal/engine.TestARunIsToldOfTheRunThatReadItsMessageBefore`
  - `internal/agent/turn.TestEachRoundsAnswersAreKeptByRound`
  - `internal/engine.TestAnEndingAfterTheDropsMarkExpiredGivesBackTheCopy`
  - `internal/engine.TestADropAsItsRunEndsNeverLosesTheMessage`
  - `internal/engine.TestAForgedCopyIsNeverPublished`
  - `internal/engine.TestAnEndingThatCannotGiveAMessageBackFails`
  - `internal/engine.TestAJoinedDeliveryWithNoCopyKeptIsNotDropped`
  - `internal/sandbox.TestACopyOfADroppedDeliveryLastsAsLongAsItsRun`
  - `internal/engine.TestADropAcrossItsRunsEndingRunsTheMessageOnce`
  - `internal/engine.TestANodeThatDiesBeforeItsDropsMarkRunsTheMessageOnce`
  - `internal/engine.TestAStopEndsAMessageAnotherRunHandedBack`
  - `internal/engine.TestAnEndingWaitsForAMessagesKeyAndNotForEver`
  - `internal/engine.TestAMessageWhoseKeyComesBackIsGivenBack`
  - `internal/engine.TestACopyTakenAndNotPublishedYetHoldsItsDelivery`
  - `internal/engine.TestADropWhoseMarkMayStandKeepsItsCopy`
  - `internal/engine.TestTwoRunsThatEndAcrossEachOtherAreBothTold`
  - `internal/engine.TestAnAnswerCountsFromTheFirstReplyThatSawTheMessage`
  - `internal/sandbox.TestANoteIsSeenWhenItsRecordSaysAndNeverBeforeItsServe`
  - `internal/sandbox/executor.TestANoteIsSeenOnTheNodesClockWhereverItsBoxsStands`
  - `internal/sandbox/executor.TestAGrokTakeCountsTheCallsTheBridgeSurelyLoggedSinceIt`
  - `internal/api/mcpbridge.TestEveryUnloggedAnswerSaysTheCallWasNotRun`
  - `internal/incarnation.TestInstantsAreOrderedOnOneClockAlone`
  - `internal/engine.TestTheEnginesRunStoreNamesItsClock`
  - `internal/sandbox.TestATakeIsSeenJustBeforeTheCallsMadeSinceIt`
  - `internal/sandbox/executor.TestARecordDatesANoteBetweenItsStepAndTheReplyThatReadIt`
  - `internal/sandbox/executor.TestANoteItsRecordDoesNotDateIsHeldAtNoTime`
  - `internal/api/mcpbridge.TestAReadsElapsedTimesDateItsNotesByTheNodesClock`
- **Cost-when-tried:** before this record every wake reaching a seat whose executor run held it waited for the run to end, the requester's own follow-up ("use staging, not production") included, so a run of an hour worked the whole hour on what the follow-up corrected and a second turn then started over the result.
- **Tag-status:** unreleased

## The decision

**While one of a seat's executor runs holds the seat, the node holding it reads the seat's held inbox without consuming it and hands the run each wake its own requester wrote about its work.** A wake joins iff all of: its type is one the completion ledger keys (`inbox.Ledgered`) and not a delegated review or a colleague's ask or answer, each answered on a channel of its own that a run's turn answers only for its trigger; it is not a schedule's fire, an instance of its own; the ledger records none of its keys worked; its requester, credential and whom-for, composed with the functions dispatch composes a turn's requester with over that one wake, equal the run's, which names one; and its conversation is the run's, or its work item is the run's own (a non-empty one). The rule that matched (`conversation` or `work_item`) is named on the counter and the log line. No model decides anything here.

**Filed as a wake item** of the run's current job (ADR-0067's wake amendment), keyed by exactly the keys its delivery is dropped by, its words read as the turn's own ask reads them. The store dedupes by wake id, so a read made again files nothing twice; a refusal of the record (closed, spent, too large) leaves the wake queued and is never retried within that job. **The claim is the read**, unless the run hands the wake back (amendment below): once a step of the run is shown reading the wake, its keys and a join mark are recorded worked by the run's turn, the person's queued line is taken down, and when the inbox is let go its delivery is skipped `joined`, naming that turn. **A read wake binds the turn as its own trigger would**: the obligation its delivery would have put on a turn of its own (`ReplyFor`, sealed with the wake) is merged into the resumed turn's as a partition's are, so the delivery check and the review hold the turn to answering it. **And its conversation is read through it**: at the claim, the moment the run read it, the seat's seen-through mark for the wake's thread moves to the wake's record (ADR-0120), since its delivery is never a turn's to record; a later wake there at or below it that asks nothing is absorbed. A wake filed and never read is not claimed and runs as a turn of its own, as every wake did before; a relaunch's next read files it to the new job.

**One router per busy seat**, on the node holding the seat, from the moment a run holds it until none does, the seat is let go or the engine stops. It reads at once (mail already waiting), on a nudge from a best-effort stream subscription on the inbox and its lane and when the seat's dispatch goes idle, and at least every two minutes; never while a dispatch of the seat runs, since the turn that launched the run records its own triggers worked as it returns.

## Why the obvious alternatives are wrong

**Another writer's related message joining on this rule.** A run is held to one requester's apps (ADR-0109), and a partition to one writer for that reason; handing it another writer's words as its requester's would read them under the first's ceiling. Which of those may join, and as what, is ADR-0168's.

**Watching the seat's waiting channel, or deciding at the producer.** The waiting channel carries only a person's priority-lane wakes, without writer or words; the producers are six, on other nodes, and none sees mail already waiting when the run starts. The inbox is the one place every wake is, so the queue's backlog read became contract (`EventQueue.Backlog`), lane first, at most a limit, consuming and spending nothing, possibly with mail already acked, which the ledger check covers.

**Claiming at the filing.** A wake filed and never read would be dropped unworked. The claim at the read keeps the old behaviour as the fallback: whatever the run did not read runs on its own.

## Amendment: the other wakes about the run's work are triaged

Another writer's wake about the run's work, or a lead's, is no longer left alone: [ADR-0168](0168-a-busy-seats-other-wakes-are-triaged-and-the-engine-gates-the-choice.md) triages what this rule leaves and gates the choice. This rule still decides first and its joins are unchanged.

## Amendment: a wake about a record the run wrote joins too

**A third fixed rule, checked after the conversation and the work item: the requester's wake about a record the run created or wrote joins** (`wrote` on the counter), under every other condition above. The run keeps the set of those records on its bridged call log: each call's record step folds in the records its committed writes named (a work item it filed, updated or commented on; a change it opened, edited, reviewed, commented on, rebased or merged; a chat thread it posted in; a page it saved or remarked on; an artifact it remarked on), read with a write's own answer by the tool that made it, and only for a write that landed. Every opening of the log keeps the set, so it lives as long as the call log does: through a park, a relaunch, a new round and a takeover. Reads, refused and failed writes name nothing.

**Each record is named exactly as a wake about it is**: a work item by `<backend>:<id>`, the identity the wake is charged by, and every other record by the conversation identity its wakes are stamped with, from the producing domain's own function (a change's, a chat thread's at the thread grain, never the writer-split partition key; a direct conversation's line; a page's; an artifact's). Membership is an equality, never a likeness: a model's or a matcher's similarity would let a wake's own words claim a run's work, and an inexact match joins another person's thread to the run. The set holds 128 records, the bulk threshold `turnctx.MaxWritten` defends, each id at most 256 bytes, about 200 KiB of the log's rest at their worst; past it a record is refused, nothing held is dropped, and the run says so once.

**What no bridged call writes is not in it**: a push the box makes over git and a change its collection opens (the collection names a change by reference, not by the identity its wakes carry), and a held call a person approved, which the resume makes.

Another writer's wake about a written record is ADR-0168's candidate.

## Amendment: a seat runs up to its cap of runs

A seat holds up to its cap of runs, one per conversation (ADR-0169); its inbox is held once its runs hold every slot, its router reads it while any run holds, and a wake a run's steps read makes its conversation that run's.

## Amendment: the router's decisions are shared with the screen of a flowing inbox

Below the seat's cap its inbox flows (ADR-0169), so a wake reaches the dispatcher while a run holds the seat: the screen routes it to the run it relates to on this rule, as the router would, under the router's own memo and lock, so one wake read by both is filed and triaged once, and then sets it aside until the run leaves. The router still runs while any run holds the seat, reading mail the dispatcher has not taken; the backlog read skips what its client holds aside, decided already.

## Amendment: a run hands back a message it cannot answer

**A run may hand back any wake its current job was handed** (`hand_back_message`, by the id stated under its heading), its requester's included: one whose ask lies beyond the run's task. The store marks the wake handed back, all or nothing, refusing one its job was never served and any once the run's ending is decided; a wake an earlier job read is refused, since a park between let its delivery go, and so is a meet's message, whose delivery its meet settled as the run took it, so no turn of its own would run it. **The hand-back undoes the claim**: the ledger records the wake handed back by the run's turn before the store marks it, so a write lost between them runs it twice at worst and never drops it; its delivery runs as its writer's own turn and is recorded worked by that turn once, its receipt waits for that turn (`handed_back`, replacing `joined`), `agent_turn_joined` records it `handed_back`, and the run's own claim landing after it records nothing. **A run is refused a message with no turn of its own left to run**: below the seat's cap the inbox flows while a run works, so dispatch may drop a joined delivery before the run hands it back. The hand-back and the drop take one create-only ledger key, so only the first of them stands. Any other drop (its message answered in its thread by a later turn, its conversation read past it) records nothing: dispatch reads the hand-back's mark before every drop, and the hand-back asks again what drops the delivery once it is marked, so whichever comes second sees the first. A delivery whose marks cannot be read is kept. A message another run handed back it may hand back too. **A run that reads a message after its hand-back settles it only by a turn that completes with its answer delivered**, never by the read: a run lost, stopped or abandoned, whatever it had answered, leaves the writer's own turn to run, so the message is answered twice at worst and never by nobody. The run owes it nothing: the resumed turn's obligation leaves it out, and a continued session is told it was handed back. **Every answer a read wake owes binds the turn**: the turn's obligation holds one answer per surface or item, and the delivery check is met only when each is delivered.

## Amendment: a run that ends without answering gives back what it read

**The claim at the read is undone by an ending that did not answer.** A run lost, stopped or abandoned gives back every message its steps read, and a completed one each whose owed answer was not delivered, by the hand-back's own mark: the message runs once as its writer's own turn, or is read by another run it joins, told of the first and the last run that read it and how each ended. A stopper's own messages end with the stop, on the run or in its turn's frame, since given back they would restart the work just stopped; one an earlier run had handed back is recorded worked, and the ending fails until it is.

**Which messages were answered is judged one by one** (`turn.AnswersOf`), and written on the record with the turn's end: a delivery on the backend the writer waits on counts by a call a later round than the read's made itself, or in the read's own round where the model wrote its call with the message in front of it: in the first reply after the request that carried the message, or a later one (`sandbox.NoteRead.Seen`, never before the serve). A call a later round's log took late, or kept no line of, may be the read's own round's (`turn.GivenAnswer.Own`), so it is judged as one. A call a person approved is judged by when it was held. A round is a whole job, so counting all of it would lose a message that arrived after the answer; the last round alone would give back what a sent-back round answered; and the read's confirmation is no such instant, since calls of the step in flight as the message is served, written before it, still start after it, and it comes after the first reply's. **The instant is the session record's that confirms the message**, handed on as how long ago it was on the box's clock and dated back from the node's, so a box's clock standing behind loses nothing (`executor.sawInBox`); a record with no times is dated by the calls the bridge logged since, a refused one never counted, since the bridge logs not every refusal. Where the record says none, no call of the round counts: twice at worst, never lost. **Two processes' clocks are never compared**: a read, a serve and a call each name the process whose clock dated them (`incarnation.Instant`), and an answer of the read's own round counts only on the read's clock. So a message runs twice, and none is lost, where the node restarted or the seat moved between its read and its answer in one job, or before a record read only at the job's end was read. Two known gaps. A box's clock set forward between the request and the reading makes the request look older than it was, so an answer written before the message was seen may count, as may one where the node's own clock was set back between it and the read. And a subagent still running in the background as the message is read is not told apart, so a call it makes afterwards counts though it never saw the message. The turn's own `Delivered` is no answer to a message, since it says nothing of when.

**A drop as joined keeps a copy first, beside the run's record** (`coord.RunDropped`), because a parked run lets the inbox go and a drop there is otherwise the last anybody has of the message. Not in the completion ledger: nothing bounds a park, and a ledger entry lasts seven days. Not on the record itself, whose bytes are budgeted. The copy is sealed in a domain of its own to the turn and the message, since an ending publishes it as somebody's words. What started the run is copied there too, for a run that gives its work away ([ADR-3065](3065-every-message-about-a-running-runs-work-joins-it.md#a-run-that-ends-by-giving-its-work-to-another-run-of-its-seat)).

**The copies' part decides whether the copy runs or the delivery.** The drop writes its copy and then its mark. The ending writes its marks, then takes the copies in one compare-and-swap that closes the part, whatever the marks answered. A copy taken is published and its delivery recorded worked; a drop whose mark lost takes its copy back, and drops the delivery only where it is too late to. A copy taken and not yet recorded worked, or a mark whose state the ledger does not answer, is undecided: the delivery goes back and is asked again, since the ending may yet publish the copy or give it up. Marks alone, in either order, run a message twice or never.

**An ending waits fifteen minutes for a key its node does not hold**, a missing key being no forgery. Nothing else bounds an ending's retries, and the seat's whole inbox waits behind one: long enough for a rolling restart or the seat's move to reach a node with the key, and past it one message is given up rather than the seat left deaf: marked handed back, so a delivery the inbox still holds runs, and lost only where it was dropped.

**A given-back thread message joins no other run but one it was given to; a direct conversation's can.** The run's read recorded the thread message under its chat key, which is create-only, so a second run's claim would be refused and the message would run beside it. One a run gave another waits beside that one, whose ending settles it.

**Giving back at the park** would answer sooner and start a second turn on words the parked one still works with. **Telling the writer the run was lost** leaves them to ask again, and an agent writer has nobody to do so.
