# ADR-3065: Every comment and stated event about a running run's work joins it, and the engine says who wrote it

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestEveryWakeAboutARunsWorkJoinsItWhoeverWroteIt`
  - `internal/engine.TestALeadsMessageJoinsTheRunItWasMeantForOrNone`
  - `internal/engine.TestABusySeatsWakesAskNoModel`
  - `internal/engine.TestAHeldSeatsRunIsHandedNothingUntilTheLift`
  - `internal/engine.TestOnlyACapOrAHoldKeepsAWakeAboutItsWorkFromARun`
  - `internal/engine.TestAnOutsidersWordsNeverChangeWhoTheEngineSaysWroteThem`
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
  - `internal/engine.TestAWaitingPersonIsToldWhyOncePerWake`
  - `internal/notify.TestAWaitingMessageIsToldWhyItWaits`
  - `internal/agent/prompts.TestAWakeItemStatesItsWriterTheirRelationAndWhoseAppsTheRunHolds`
  - `internal/engine.TestAPersonsMessageTakenByARunningTurnSaysSoOnItsReceipt`
  - `internal/engine.TestASameThreadDuplicateStillJoinsTheRunningRun`
  - `internal/chatlet.TestAReceiptSaysARunningTurnTookItsMessage`
  - `internal/engine.TestAMessageAboutTwoRunsWorkJoinsOneOfThem`
  - `internal/engine.TestAMessageHeldPastItsRunsEndRunsAfterTheResume`
  - `internal/engine.TestAWakeScreenedAsItsSeatIsPausedReachesItsRunAtTheResume`
  - `internal/engine.TestAFailedCheckOnARunsOwnChangeReachesTheRun`
  - `internal/engine.TestAnotherWritersCommentReachesTheRunWithItsWriterStated`
  - `internal/chatlet.TestATakeThisBuildDoesNotKnowStaysAValue`
  - `internal/notify.TestEverySourceSaysWhatARunIsToldOfItsWakes`
  - `internal/engine.TestACommentOnARunThatTakesNothingNowIsKeptForIt`
  - `internal/engine.TestAMessageARunReadIsHandedToNoOther`
  - `internal/engine.TestACommentTheRecordDidNotAnswerForIsOfferedAgain`
  - `internal/engine.TestAnEventAboutARunsWorkWaitsOnItAndIsHandedOverWhereStated`
  - `internal/engine.TestACommentInAConversationARunAlreadyReadJoinsIt`
  - `internal/engine.TestAPersonWhoseCommentDoesNotReachItsRunIsToldWhyOnce`
  - `internal/engine.TestWhatACommentIsOnIsShownApartFromItsWords`
  - `internal/engine.TestAMessagePastARunsCapIsLeftToATurnOfItsOwn`
  - `internal/sandbox.TestARunsNextJobHandsBackWhatWaitedOnTheLast`
  - `internal/engine.TestWhatAParkedRunWaitsForIsHandedToNoOther`
  - `internal/engine.TestACommentIsForTheRunWhoseConversationItIsIn`
  - `internal/engine.TestAStopBehindLongCommentsIsShownWholeAndFirst`
  - `internal/engine.TestAWakeItemShowsEveryMessageItsReadClaims`
  - `internal/engine.TestAWriterIsToldNoRunTakesTheirMessageOnlyOnceNoneCan`
  - `internal/engine.TestAMessageStartsBesideARunThatNoLongerHoldsItsWork`
  - `internal/engine.TestAMessageACutWaitHasNoRoomForIsToldToItsWriter`
  - `internal/notify.TestAParsersDeclarationOfACommentReachesTheInbox`
  - `internal/engine.TestEveryPairOfRunsAMessageIsAbout`
  - `internal/engine.TestTheEnginesWordInAMeetWaitsForAFullRun`
  - `internal/engine.TestAWriterIsToldOnceTheMeetsRecordAnswers`
  - `internal/engine.TestACloseACutWaitWasHandedEndsTheMeetForItsRun`
  - `internal/engine.TestARunWithItsAnswerComesAfterTheOneAtWork`
  - `internal/engine.TestAMembersLastMessageReachesTheRunThoughTheMeetIsOver`
  - `internal/engine.TestAWaitInAMeetHearsTheWordSetAsideForItsRun`
  - `internal/engine.TestACommentAFullRunRefusedIsHandedOverOnceItEnds`
  - `internal/engine.TestAStopWrittenAsARunIsAboutToWaitReachesTheRunItWaitsFor`
  - `internal/engine.TestAWaitInAMeetHearsWhatComesAsItsJobEnds`
  - `internal/engine.TestASecondMessageForAWaitThatHeardOneWaitsForTheNextJob`
  - `internal/engine.TestAMessageForARunOnItsOwnCallsWaitsForItsNextJob`
  - `internal/engine.TestALeaveTheMeetsRecordDidNotTakeIsTriedAgainBehindTheMail`
  - `internal/engine.TestAMessageTheRunsRowDidNotAnswerForArrivesOnce`
  - `internal/engine.TestALastMessageBehindTheCloseReachesTheNextJob`
  - `internal/agent/prompts.TestAnEventIsToldAsWhatHappenedAndAsNobodysWords`
  - `internal/notify.TestWhatAnEventStatesIsBoundedAndCountsWhatItLeavesOut`
  - `internal/gitlet.TestEveryReasonStatesWhatHappenedToItsChange`
  - `internal/artifactsdomain.TestAThreadsEndIsStatedAndItsRemarksAreNot`
  - `internal/engine.TestAFailedCheckReachesTheRunWhoseBoxMadeTheCommit`
  - `internal/engine.TestTheSeatsBoxesAreAskedOneQuestionAtATime`
  - `internal/engine.TestABoxThatDoesNotAnswerHoldsUpNoOtherMail`
  - `internal/engine.TestEveryCheckArrivesOnceBesideTheQuestion`
  - `internal/engine.TestAQuestionEndsWithWhatItIsFor`
  - `internal/sandbox.TestACommitIsTheBoxsThatCreatedIt`
  - `internal/engine.TestAnEventRefusedForRoomRunsThoughALaterWordWasRead`
  - `internal/engine.TestAFiledEventNobodyReadRunsThoughALaterMessageWasRead`
  - `internal/engine.TestARunIsToldWhatItsTurnOwes`
  - `internal/engine.TestAMootStateNoticeJoinsNoRun`
  - `internal/engine.TestAMessageLeftToTheDispatcherIsToldItWaitsOnlyAtTheCap`
  - `internal/events/types.TestAJoinedEventsRecordSaysWhatHappened`
  - `internal/engine.TestBelowTheCapARunHearsThatItsTaskEnded`
  - `internal/engine.TestTheNoticeOfAnEndIsNobodysAnswer`
  - `internal/engine.TestAnEndTakenBackIsNoEnd`
  - `internal/engine.TestTheEndOfATaskTheSeatFiledStartsItsReportersTurn`
  - `internal/engine.TestARunThatBeganAfterAnEndIsNotToldOfIt`
  - `internal/engine.TestARunHearsOfAnEndThatCameAsItLaunched`
  - `internal/worklet.TestTheNoticeOfAnEndStartsATurnForTheSeatsOtherRole`
  - `internal/worklet.TestAnEndBehindTheHistoryReadNamesNobody`
  - `internal/worklet.TestASubtaskRestoredWithItsParentWakesItsHolder`
  - `internal/worklet.TestAHandOffReachesTheQueueOfTheSeatItLeft`
  - `internal/engine.TestEveryRunOnATaskHearsThatItEnded`
  - `internal/engine.TestACarriedOnRunReadsWhatBecameOfItsTask`
  - `internal/engine.TestATurnThatReadPastAnEndHidesItFromNoRun`
  - `internal/agent/runner.TestARunIsToldItsTaskIsOver`
  - `internal/worklet.TestATaskLeavesItsSeatByWhatOthersDidMeanwhile`
  - `internal/worklet.TestASubtaskRemovedWithItsParentTellsItsHolder`
  - `internal/engine.TestARunToldItsTaskIsOverMayStop`
  - `internal/engine.TestAFirstBriefSaysItsTaskIsOver`
  - `internal/worklet.TestASeatsOwnEndIsForItsOtherRuns`
  - `internal/engine.TestARunThatEndsItsTaskTellsTheSeatsOtherRuns`
  - `internal/engine.TestATaskThatEndsWhileItsMailWaitsForRoomStartsATurnOnWordsAlone`
  - `internal/engine.TestWhatWasAboutNoRunReachesTheRunItComesToBelongTo`
  - `internal/sandbox.TestARunKeepsAWakeUntilItHandsItBack`
  - `internal/engine.TestWhatARunGivesAwayIsTheNamedRunsWholeAndOnce`
  - `internal/engine.TestGivenWorkItsRunDoesNotAnswerRunsATurnOfItsOwn`
  - `internal/engine.TestAMessageARunReadStaysItsOwnWhileItWaitsForAPerson`
  - `internal/engine.TestWhateverStartedARunReachesTheRunItIsGivenTo`
  - `internal/engine.TestARunIsToldWhyAnotherCannotTakeItsWork`
  - `internal/engine.TestWorkGivenOnIsTheLastRunsItWasGivenTo`
  - `internal/engine.TestAnEndingTriedAgainGivesItsWorkOnce`
  - `internal/engine.TestWorkNoCopyWasKeptOfIsSaidToBeLost`
  - `internal/engine.TestAnEndingThatGivesItsWorkAwayGivesBackWhatItReadToo`
  - `internal/engine.TestARunThatNamesAnotherForItsWorkEndsItsTurnThere`
  - `internal/engine.TestAnEnginesRunsTellItsSeatsWhatTheyGive`
  - `internal/agent/runner.TestAHandOverIsHeldToARunThatCanTakeTheWork`
  - `internal/agent/turn.TestAHandOverEndsTheTurnWithoutAReview`
  - `internal/sandbox.TestTheCopiesOfOneWriteAreKeptTogether`
  - `internal/agent/prompts.TestAMessageAnotherRunGaveSaysWhoseItWasAndThatItIsOwedNow`
  - `internal/agent/prompts.TestTheRunsAroundSayThatOneOfTheSeatsOwnCanTakeTheWork`
  - `internal/agent/prompts.TestAnEarlierRunThatGaveItsMessagesAwayIsToldAsThat`
  - `internal/engine.TestAGiftThatCannotBeReadIsReadAgain`
  - `internal/engine.TestAWaitingRunsMessageIsNotDroppedWithNoCopyKept`
  - `internal/engine.TestAGivenCheckAsksNoBox`
  - `internal/engine.TestATurnCarriedOnCanGiveItsWorkAway`
  - `internal/engine.TestWorkGivenWhileItsSeatIsPausedWaitsForTheLift`
  - `internal/engine.TestARunMayHandBackWhatItsGiverHadRead`
  - `internal/engine.TestAMessageHandedBackRunsOnceTheSeatHasRoom`
  - `internal/engine.TestAHandedBackMessageJoinsNoUnrelatedRunAfterIt`
  - `internal/engine.TestAGivenBackMessageJoinsOnlyTheRunItIsAbout`
  - `internal/sandbox.TestWhatWaitsOnARunIsHandedBackThoughItWorksOn`
  - `internal/engine.TestARunIsHeldToEveryMessageItWasHanded`
  - `internal/engine.TestAMessageThatJoinedARunIsAnsweredBeforeItsSubmissionIsTaken`
  - `internal/engine.TestASubmissionMadeBeforeAMessageJoinedIsCollected`
  - `internal/agent/runner.TestASubmissionIsHeldToEveryMessageThatJoinedTheRun`
  - `internal/agent/runner.TestAnAcceptedSubmissionIsCollectedThoughTheTurnOwesMoreByThen`
  - `internal/engine.TestAnOutsidersWakeJoinsNoOtherRun`
  - `internal/engine.TestAWaitInAMeetIsNotEndedByMailTheRunMayNotJoin`
  - `internal/engine.TestAnEmailIsNeverTheEnginesOwnRecord`
- **Cost-when-tried:** two narrower rules ran before this one. With the requester's messages alone joining, a colleague's fact about the running work ("the customer is on the EU region"), a lead's "stop, roll back" and an outsider's correction all waited for the run to end: it worked on without them, and each then started a turn over a finished result. With a small model weighing the rest, every such message cost a model call, a wrong label dropped it or left it waiting, and anybody who was neither the requester nor a lead still waited.
- **Tag-status:** unreleased

## The decision

**While one of a seat's executor runs works, every comment on that run's work joins the run, whoever wrote it, as does every event about it that its source states, and the run's agent decides what to do with it.** The agent holds the task, the files and the conversation, so it is the one reader that can tell a fact from a request; the engine's part is to hand the words over and say whose they are. An outsider who wrote an email is the one exception: their work shares a run with nobody else's (below).

**A comment is what its source declares one** (`ExternalNotification.Comment`): words just written by the actor who sent them, and nothing more that happened. The declaration also names the part of the item a comment is on, a line of a diff or a slide, or says its source does not name it, and the run is told it.

**An event joins as what happened, never as somebody's words.** An assignment, a closed issue, a review's verdict or a failed check says more than any words it carries, so its source states it (`ExternalNotification.Happened`): one sentence of the engine's own, holding nothing anybody else chose, and what it names (the item, its link, and what else the source says of it) as quoted facts. At a code host it says whether the item is the seat's own or one it only takes part in. The turn's prompt opens on the same sentence, so each source writes it once. The run is told it from the engine, with who did it, and any words it carries inside their fence. A wake its source neither declares nor states runs as a turn of its own, whose prompt says all of it: a mention in a description, a question put for a decision, and an answer that picks an option. The router never guesses.

**About the run's work is an identity, never a likeness.** A wake is about a run when it was written in the run's own conversation (`conversation`), about the work item the run is charged to (`work_item`), in another conversation it read a message of (`read`), about a record its calls created or wrote (`wrote`), or a check that failed on a commit the run's box made (`commit`), which the engine asks the boxes and no box reports: git logs each commit where it was created, so a run that only checked the branch out is not taken for its maker, as a remote-tracking branch would have it, and a shallow clone, which records none, is still told. A likeness, a model's or a matcher's, would let a wake's own words claim a run's work. A run nobody woke is joined as any other. What no identity ties to a run, the seat may still give to one, where it decides what it takes on (`intake_same_work`, [ADR-0169](0169-a-seat-runs-up-to-its-cap-of-runs-one-per-conversation.md)): its own judgment, which the run is told of and may refuse, claims the work, never the wake's words.

**A lead's message to the seat joins wherever it was written** (`lead`). A lead is whoever the chart says leads the seat, a person or a seat; a seat writing for somebody counts as that person, and a credential leads nobody. A mention, a direct message, a question or anything else owed an answer, about none of the seat's runs' work, joins the run whose chat room it was written in, else the only run the seat has, a waiting one counted and one whose end is decided only where no other is there, else none: with several runs and nothing to say which was meant, it is a turn of its own, never the first run listed. One a run handed back, or left unanswered as it ended, joins none by this rule: it takes a run for the one the lead meant, and that run has had the message, which would otherwise join each later run in turn. A ledger that cannot say so decides nothing, and the message is read again.

**The engine says who wrote it, beside the words and outside their fence** ([ADR-0040](0040-content-a-model-reads-carries-its-provenance.md)): the writer, their relation to the run (`requester`, `lead`, `colleague`, `outside`, `engine`, `self`, `own_run`), whom they wrote for, and whose permissions the run holds. Each is read from identity, so nothing in the words changes it. What the message is on, its item's title and the part of it, is said there too, quoted, bounded and on one line, so the fence holds its words alone. A message carries one writer: a merged burst never joins.

**The run keeps its own requester's permissions** ([ADR-0109](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md)). A message is information that may also be a request; one that needs its writer's own authority is handed back and runs as their turn.

**Three things keep a wake about its work from a run.** It is for an outsider who wrote an email and the run is not, or the run is and it is not, or it came with an outsider's words that the run has not (`other_whom`, the next paragraph). The run's record takes no more: the job has ended (`record_closed`), the job's or the turn's wakes are spent (`wakes_spent`), part of that room being kept for the words of the run's requester and the seat's leads, never for an event (one push can fail ten checks), or the wake is too large (`wake_too_large`); it then runs as a turn of its own. A meet's message runs none, so it has room apart ([ADR-0067](0067-a-note-to-an-executor-waits-sealed-on-its-record.md)'s wake amendment), and past it its writer is told it was not delivered, and one with nobody to tell, the engine's own word or a member's last before the close, waits for the run's next job or its next wait in a meet. Or the seat's mail is held (`paused`): a person paused the seat, the whole company is held, or this node has not read which yet. The running work goes on and is handed nothing new, the mail keeps its order, and the lift has it read at once; if the run ends first, the mail runs as turns after the lift. `crewlet.seat.wakes.routed` names each.

**An outsider's work joins only a run for the same outsider, and nobody else's joins theirs** (`engine.mayJoinFor`). They are whoever wrote an agent an email and is none of the company's people, known by its thread alone ([ADR-0109](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md#amendment-a-turn-may-work-for-an-outsider-who-wrote-an-email)). It is asked at every way for work into a running run: a wake about its work, a lead's message, what the seat's intake may give it, the start another run gives it, and a call to a meet. What decides is whom a message was written for, never who wrote it: a colleague writing for the outsider reaches their run, and one writing for anybody else does not. Nor does work that [came with an outsider's words](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md#amendment-work-says-whose-words-it-came-with), whomever it is for, reach a run without them. Two runs talk in a meet only where each may join the other (`engine.mayMeet`), since each says there what its own work came with. A person's note to the run (`steer_turn`) is not asked: whoever may steer the seat writes it about the work the run is on, and hands the run none of their own. What is nobody's work joins whoever's run it is about: the outcome of the seat's own act, a record of the engine's that names nobody, and the notice that the run's task is over.

**What it keeps apart waits only for a run at work on it**, in a conversation it works, on its item or on a commit its box made, and then runs as a turn of its own: a second turn on that work would collide with the first, and a seat called to a meet about it is busy on it. Its writer is told that it runs after work for somebody else. Where the run only wrote something, the wake starts a turn beside it, as any about other work does. One line of news in somebody's own conversation with the seat would else keep all they write there waiting for as long as the run goes on, which nothing bounds. No wait in a meet ends for mail its run is not handed.

**What stays out**: a type the completion ledger does not key, a delegated review and a meet's wakes (each answered on a channel of its own), a schedule's fire (an instance of its own), a wake already worked, one with no words, and a state notice of a task that asks nothing of the seat any more ([ADR-0162](0162-an-item-in-progress-says-why-it-is-not-moving.md)), except the one that tells its end or that it was taken from the seat, which every run of the seat on the task is told but the one whose turn made the change, and which asks for no answer and starts no turn but for another role of the seat, such as the task's reporter. The seat's own comments wake nobody.

**No model is asked about what identity settles.** Below its cap a message about none of the seat's runs' work starts beside them, or is put to the seat's intake decision ([ADR-0169](0169-a-seat-runs-up-to-its-cap-of-runs-one-per-conversation.md)), the only use of the `llm_intake` chain, which may give it to one of them.

## How a wake is handed over

**One router per busy seat**, on the node holding it, from the moment a run holds the seat until none does. It reads the inbox without consuming it (`EventQueue.Backlog`), at once, on a nudge (a publish, the seat's dispatch going idle, a lifted pause or hold) and at least every two minutes; never while a dispatch of the seat runs, whose own triggers may not be recorded worked yet. Below the cap the dispatcher's screen decides by the same rule, memo and lock. Each wake is decided once per job.

**Whose work a wake is about is asked of every run the seat has**, one being collected, waiting on a person or finishing among them. A run that takes nothing now leaves its comments undecided: its next job takes them, or they run as turns once it ends. **How a message relates to a run comes before how old the run is**, in this order:

1. An answer a parked run waits for, by the rule that matches one ([ADR-0109](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md)), is that run's and offered to no other.
2. A message in a run's own conversation is asked of the run whose conversation it is, and stays undecided while that run is being collected or finishing.
3. The run whose box made the commit a check failed on. A box made it, did not, or could not be asked, and only the first decides: where none says so, or two do, the next in this order has it. The boxes are asked only where the answer could change which run is told, in one question for every commit a read of the inbox names, for ten seconds at most, one question of a seat at a time. The event waits aside for the answer, and the seat's other mail is decided meanwhile: neither the router nor the dispatcher asks where it reads. That a box could not say is remembered for its run's job alone, never as "did not".
4. The runs charged to its work item.
5. The runs that read or wrote where it was written. Here and in 4, a run that works takes what one that waits does not.
6. The run the seat gave its conversation to, until that run hands a message of it back.

**First a run that can take the message now, then the closer of two, and a run left to a person last.** A run that waits for another takes nothing until that one leaves, and that may be the very run a lead's "stop" is for. So the order above holds within each of three steps, and a run of a later step is asked only where no run of an earlier one is related:

1. A run that works, or whose job is being collected or finishing, which lasts minutes; and, below the cap, one parked in a meet, where the message itself ends the wait, or on its own calls, which have returned.
2. A run that waits for another run, from the moment its job asks to; and, at the cap, one parked in a meet or on its own calls, which no message reaches until a slot is free.
3. A run left to a person: one that waits for the answer to its question, or has it and waits for its seat to be free. Its answer is its own by 1 of the order above; anything else might wait days for it.

Below the cap a message waits aside for the run it is for, though another keeps its conversation busy: that one may wait for this very run.

**Where every run a message is about is left to a person, none takes it**: below the cap it starts a turn of its own at once, and at the cap it waits on the inbox for the parked run's next job or a free slot, whichever is first.

Of several equally close, the first listed takes it, and the next only where the first's record refused it: two runs would each act on it and answer it, so one any run's record holds is handed to no other. The notice that a task is over for the seat asks for no answer, so every run that was on the task as it ended gets it, unless the task is open and the seat's again, and none is waited for: one that takes nothing now reads what became of its task as it is carried on, and a turn's first run as it starts, for a message that waited while the task ended or words about one already over. Nor does a completed turn that read past the notice hide it from a run at work ([ADR-0120](0120-a-wake-a-completed-turn-already-read-past-starts-no-turn.md)). Below the cap, what is about a run's work waits aside, joined or not, until the run's next job opens or the run leaves, and a comment the record did not answer for is offered again.

**A wake is filed as an item on the run's record**, sealed, keyed by exactly the keys its delivery is dropped by. The store dedupes by wake id, so a read made again files nothing twice. A read claims every wake of its item, so wakes share one only while all of them can be shown together, and an item with the requester's or a lead's word is handed over before the others.

**The claim is the read.** Once a step of the run is shown to have read the wake, its keys are recorded worked by the run's turn, and its delivery is skipped `joined`, naming that turn. The read speaks for that wake alone: it moves no seen-through mark, which only a completed turn moves ([ADR-0120](0120-a-wake-a-completed-turn-already-read-past-starts-no-turn.md)), since a wake the run's record had no room for can stand below the one it read. A wake filed and never read, or refused, runs as a turn of its own.

**A read wake binds the turn as its own trigger would**: every answer it owes, one per surface or item, is held by the delivery check and the review. The run is told so of each: an assignment it read and did nothing about still runs as a turn of its own. And its submission is held to them while it can still answer, those served whose read is not shown yet among them; one taken stands, so a wake read after it costs the turn another round and never the report.

**A waiting person is told why, once per message**, on the conversation's queued line: that the seat is on other work, that the run takes no more messages, or that the seat is paused. At the cap, whoever writes to a parked run is told the first, the person who answers its question included: the run needs a slot to go on. A person's message a run took says so on its Chatlet receipt (`joined`, `handed_back`, `stopped`).

**The written set is the run's call log's**: each bridged call whose write landed adds the record it wrote, named as a wake about it is. It holds 128 records of at most 256 bytes; past that one is refused and none dropped. A push over git, a change the collection opens and a held call a person approved pass no bridge, so none is in it.

## Handing back, and an ending that did not answer

**A run may hand back any message its current job was handed** (`hand_back_message`), its requester's included; the message runs once as its writer's own turn, unless another run it is about, or that the seat gives it to, takes it first. It goes back to the head of the inbox as it is handed back, so with room its turn starts beside the run, and at the cap the next free place is its; what the run's record still holds stays set aside, since a delivery dropped as `joined` can be handed back no more. Refused are one the job was never served, one an earlier job read, a meet's message, one with no turn of its own left to run, and any once the run's ending is decided. The hand-back is recorded in the ledger before the record marks it, so a write lost between them runs the message twice at worst; it and the drop as `joined` take one create-only key, so only the first stands. A delivery whose marks cannot be read is kept.

**A run that ends without answering gives back what it read**: every message when it is lost, stopped or abandoned, and each whose owed answer was not delivered when it completes. The next reader is told which run read it and how that ended. A stopper's own messages end with the stop, since given back they would restart the work just stopped.

**Whether a message was answered is judged one by one** (`turn.AnswersOf`): by a delivery on the backend its writer waits on, in a later round than the read's, or in that round by a call the model wrote with the message in front of it. When that was is the session record's to say; two processes' clocks are never compared, and where nothing says, no call of that round counts, so the message runs twice at worst and is never lost.

**A drop as `joined` keeps a sealed copy beside the run's record first**, since a parked run lets the inbox go and the drop would otherwise be the last anybody has of the message. The ending marks each unanswered message, then takes the copies in one compare-and-swap that closes them to any later drop: a copy taken is published and its delivery runs nothing, and while either is undecided the delivery goes back to be judged again. An ending waits fifteen minutes for a key its node does not hold, since the seat's whole inbox waits behind it, then gives that one message up.

## A run that ends by giving its work to another run of its seat

**Two runs of one seat can settle that one of them does what both were asked, and the other then has nothing left to do but owes its asker an answer**: silence is refused where somebody waits, and it has nothing to deliver. So a run may end as `handed_over`, naming a run of its seat. It ends at once, unreviewed, and the run named owes the answer.

**What is given is what was asked, never what the giver made of it.** Each event that started it, and each message it read and did not answer, reaches the other run as any message about its work does: in its own words, under its own writer, with the engine saying which run gave it and that it may have acted already. A work item handed to the seat, or a schedule's task, is told as the engine's event with the ask its own turn would open on. What the giver found stays with it; two runs with that to settle meet first ([ADR-0216](0216-agents-meet-live.md)).

**It travels as a message given back, and the ledger's mark is the whole tie** (`steer.EarlierRun.GaveTo`). The ending names the run that takes each message, and the router and the dispatcher read that name before any relation of their own, on whichever node holds the seat. So the run named has it first and no other run is offered it, and what that run hands back, leaves unanswered as it ends, or is gone for runs as its writer's own turn, told of both runs. What is written in the giver's conversations from then on goes there too, as in one the seat gave a run ([ADR-0169](0169-a-seat-runs-up-to-its-cap-of-runs-one-per-conversation.md)).

**What started a run is copied beside its record as its turn parks**, since its delivery is acknowledged there, in at most a quarter of the copies' room: a message the run reads later that finds none runs twice. A run whose start has no copy, whose start only its own turn can answer (a meet's call, a delegated review, an access review), or whose start does not fit one item whole keeps its work, and is told so while it can still do it.

**A message that a run waiting for a person has read stays that run's**, whether it was given or handed back before: the run holds no slot of the seat, so a turn of the message's own would do what that run still owes. Its delivery is dropped onto a copy beside that run, whose ending gives it back.

## Why the obvious alternatives are wrong

**Taking a meet's outcome for the answer, or ending with nothing asked.** The asker is not in the meet, and nobody else would tell them.

**Filing the work on the other run while the giver works on.** Two runs would owe one answer, and what the other run never read would be on no record once it ends.

**Having the giver wait for the other run.** It would hold its box and its conversation for an answer it no longer owes.

**Handing a run an event's words alone.** Told of a closed issue by the description it carries, it would work on, not knowing what it was not told.

**Joining the requester's messages alone.** Whose permissions a run holds and whose facts it may read are two questions. Handing a colleague's words over gives them no reach: the run acts under its requester's ceiling, and says so on each message.

**A model deciding what reaches the run.** A small side model reads the message without the work, so its mistakes drop or delay what the agent would have understood, at a call per message. A seat's intake decision asks only of what no identity ties to a run, in a call made anyway, and the run hands back what it was wrongly given.

**Joining a lead's message to the first run listed.** It would redirect work the lead may not have meant.

**Joining an outsider's words as anybody's, since the header says who wrote them.** It says so to a model alone. What the run then does is done for its requester: its writes carry them, and what it sends may go to whomever they may write to, on words that came from outside the company. Making the run the outsider's from there on would let one message take away what its requester had asked for.

**Giving a paused seat's run its mail anyway.** A person who pauses a seat stops what reaches it; a running turn that kept taking new asks would be a seat that never paused.

**Deciding at the producer, or claiming at the filing.** Producers are on other nodes and see no mail already waiting; and a wake claimed as it is filed is lost if the run never reads it.

**Giving back at a park, or telling the writer the run was lost.** The first starts a second turn on words the parked one still works with; the second leaves an agent writer with nobody to ask again.
