# ADR-0169: A seat runs up to its cap of runs, one per conversation

- **Status:** accepted
- **Authority:** `internal/sandbox`
- **Enforced-by:**
  - `internal/sandbox.TestASeatAdmitsExactlyItsCapOfRunsAtOnce`
  - `internal/sandbox.TestAConversationARunWorksStartsNoSecondRun`
  - `internal/sandbox.TestTheInboxIsHeldAtTheCapAndReleasedBelowIt`
  - `internal/node.TestASeatRunsUpToItsCapOneTurnPerConversation`
  - `internal/engine.TestALaunchFloorCountsTheSeatsOtherRuns`
  - `internal/engine.TestACheckoutOfABranchAnotherRunPushesIsRefused`
  - `internal/config.TestASeatsRunCapDefaultsToTwoAndRefusesLessThanOne`
  - `internal/engine.TestAnUnsetSeatAdmitsTwoRunsOfDifferentConversations`
  - `internal/queue/memory.TestConformance`
  - `internal/queue/jetstream.TestConformance`
  - `internal/queue/jetstream.TestAnAsideDeliveryIsKeptPastTheAckWindow`
  - `internal/sandbox.TestARunLeavingReadmitsWhatWaitedOnItAndNeverWhatAnotherHolds`
  - `internal/engine.TestADeliveryBelowTheCapWaitsAsideOnTheRunItRelatesToOrStartsBeside`
  - `internal/engine.TestABusySeatsWakeIsRoutedSetAsideAndReadmittedAsTheRunLeaves`
  - `internal/sandbox.TestAMeetClaimIsAReservationOnlyItsOwnLaunchPasses`
  - `internal/sandbox.TestAnUntakenClaimFreesItsSlotAtItsLapse`
  - `internal/sandbox.TestAMeetClaimIsRefusedOnASeatThisNodeDoesNotHold`
  - `internal/config.TestASeatDecidesItsIntakeOnlyWhereItsDocumentSaysSo`
  - `internal/sandbox.TestARunThatStopsWorkingHandsBackWhatTheSeatPutOffWhateverItsOthersDo`
  - `internal/engine.TestAWorkingSeatTakesNewWorkOnOrLetsItWaitAsItDecides`
  - `internal/engine.TestWaitingWorkIsWeighedAgainAsEachRunStopsAndNeverPastThoseItCameTo`
  - `internal/engine.TestAConversationsNewerMessageIsWeighedWithItsWaitingOne`
  - `internal/engine.TestWhatRunsApartIsWeighedApart`
  - `internal/engine.TestANodePutsNewWorkToItsSeatAndAPublishedCompanyEndsTheWait`
  - `internal/engine.TestWorkASeatTakesOnMeetsWhatCameWhileItDecided`
  - `internal/engine.TestWorkASeatLetStartIsNotWeighedAgain`
  - `internal/engine.TestARevisionPublishedAsASeatIsAskedEndsItsChoice`
  - `internal/queue/jetstream.TestTheMostAnAttachmentHoldsAside`
  - `internal/sandbox.TestARunParkingInAMeetHandsBackWhatWaitsOnIt`
  - `internal/engine.TestARunParkedInAMeetHearsItThoughTheInboxTakesNone`
  - `internal/agent/prompts.TestAnIntakeReasonsFromWhatEachWayCostsNeverFromARule`
  - `internal/engine.TestACalledSeatThatDecidesWhatItTakesOnJoinsOrSaysWhyNot`
  - `internal/engine.TestCalledSeatsDecideAtOnce`
  - `internal/engine.TestACalledSeatIsAnsweredAsItStandsOnceItDecided`
  - `internal/engine.TestNoSlotIsHeldWhileACalledSeatDecides`
  - `internal/engine.TestACallWhoseRunEndedWhileASeatDecidedStartsNothing`
  - `internal/engine.TestAStartOfASeatHeldSinceItsCallRunsNoTurn`
  - `internal/engine.TestASeatThatSaidItJoinsIsNotAskedAgain`
  - `internal/engine.TestACallThatCannotStartStillAnswersForEverySeat`
  - `internal/engine.TestWhatASeatSaidIsJudgedAsTheCallIsClaimed`
  - `internal/engine.TestAWorkingSeatThatWasNotAskedNeverJoinsUnasked`
  - `internal/engine.TestANamedRunThatEndsWhileASeatDecidesIsDeclined`
  - `internal/engine.TestAMessageARunHandsBackWaitsNoLongerThanTheRunsItCameTo`
  - `internal/engine.TestASeatSlowToStopCostsNoOtherItsWord`
  - `internal/engine.TestAMessageARunHandedBackKeepsItsPlaceAheadOfTheNextOne`
  - `internal/engine.TestEveryWakeAboutARunsWorkJoinsItWhoeverWroteIt`
  - `internal/engine.TestAWakeScreenedAsItsSeatIsPausedReachesItsRunAtTheResume`
  - `internal/config.TestASeatThatDecidesForItselfIsHeldToNoNumberButItsOwn`
  - `internal/engine.TestASeatThatDecidesForItselfIsAdmittedPastEveryDefault`
  - `internal/engine.TestWorkNobodyDecidedOnGoesByTheCountOfTheSeatsRuns`
  - `internal/engine.TestNewWorkASeatGivesToARunIsThatRuns`
  - `internal/engine.TestWhatASeatGaveARunOutlivesARestart`
  - `internal/engine.TestAGivenMessageItsRunHandsBackIsPutToTheSeatAgain`
  - `internal/engine.TestWorkGivenToARunThatHasLeftIsPutToTheSeatAgain`
  - `internal/engine.TestWorkThatWaitsNoLongerStartsOrIsARuns`
  - `internal/engine.TestOnlyWhatARunCanBeHandedIsOfferedToOne`
  - `internal/engine.TestAGiftIsOneRunsAndForgottenAsItLeaves`
  - `internal/engine.TestACallASeatGivesToARunOfItsJoinsThatRun`
  - `internal/sandbox.TestWhatWaitsOnARunIsHandedBackThoughItWorksOn`
  - `internal/agent/prompts.TestAnIntakeNamesOnlyTheDecisionsItCanTake`
  - `internal/agent/prompts.TestAGivenMessageSaysItsSeatJudgedItAndHowItIsHandedBack`
  - `internal/engine.TestAColleagueIsMetInTheirOwnSessionOnTheWork`
  - `internal/engine.TestAMeetAboutAColleaguesSessionGoesOnInIt`
  - `internal/engine.TestACallNamesOnlyASessionTheColleagueMayBeMetIn`
  - `internal/sandbox.TestAClaimLentToAParkedRunIsItsResumesAlone`
  - `internal/engine.TestACallHasAColleaguesRunThatWaitsForAPersonGoOnInTheMeet`
  - `internal/engine.TestARunWaitingForAPersonWithNoSlotLeavesItsMeet`
  - `internal/engine.TestAMeetAndTheTurnItStartsGoOnInTheSameSession`
- **Cost-when-tried:** before this record a seat whose executor run held it took no other work for the run's hours, an unrelated person's ask included, and the rule lived in several places (node admission, the coordinator's hold, the owed resume's wait), each assuming one; nothing let an operator give a seat room for two.
- **Tag-status:** unreleased

## The decision

**A seat holds up to its cap of executor runs at once, at most one per conversation.** The cap is the role's `sandbox.max_concurrent_runs`, one where unset, so a company that names none runs as before. A conversation is the run's conversation identity, its own and each one a wake its steps read came from (ADR-3065's joined wakes).

**One reservation is the gate.** Each road into the holding set that starts a run (a launch's row, an answer's claim) reserves a slot in the same step, under the coordinator's lock, as it records the write; it is refused at the cap or on a conversation another of the seat's runs works, and an answer waits for the slot. A takeover counts what the store holds and is never refused. Node admission holds the engine-host turns to the same cap, one per conversation.

**The inbox is held at the cap**, not at the first run: below it a delivery runs, unless one of the seat's runs works its conversation, when it waits at the head of the held inbox until that run leaves. **A launch's budget floor counts the seat's other runs**, the static floor each, since a run's spend is charged only at its collection. **A branch is pushed by one of the seat's runs at a time**: a checkout of a branch another of its runs pushes is refused.

## Why the obvious alternatives are wrong

**A count per node only.** Node admission counts engine-host turns, which end at the launch; a run holds its seat for hours after. The cap is on runs, so the coordinator, which counts them, reserves.

**Exclusivity by partition key.** The key splits a thread by writer (ADR-0109); two writers in one thread would get two turns writing one session.

**A cap of two by default.** A delivery whose conversation is busy holds the whole inbox here, so a larger default buys little until such a delivery stops blocking the rest; one keeps every company's behaviour.

This amends ADR-0065's statement, carried in `.claude/rules/architecture.md`, that a seat takes no other work while its run works.

## Amendment: mail waiting on a run waits aside, and the cap is two by default

**A delivery that waits on one of the seat's runs is set aside in flight, not held at the inbox's head.** Below the cap, one of a conversation a run works, or one the router gives a run (about the run's work, whoever wrote it, or a lead's to the seat), is routed to that run as at the cap (ADR-3065) and then answered `queue.OutcomeAside` under a key: the conversation, or the run's own key. The delivery stays unacknowledged, its ack window restarted while it waits and its delivery count untouched, and the consumer goes on past it, so one busy conversation no longer holds every unrelated wake. A delivery related to no run starts a turn beside them with no model call; a request related to a run waits, since related work must not run beside the run doing it, and two unrelated turns judge any collision themselves.

**The run leaving readmits exactly what waited on it.** Each transition that takes a run out of `Holding` (settling, parking on a person, failing, being collected, a recovery finding it gone) frees its keys, and the coordinator readmits each no other run of the seat still holds, at the head of the inbox's next drain, partitioned there as any drain's mail so one writer's waiting wakes are one turn (ADR-0109). A joined wake the run read is skipped as worked; an unread one runs on its own. A readmit landing while the handler that sets a delivery aside still runs readmits that delivery, so the race between a run leaving and its mail being set aside loses nothing. A release or a stop hands aside mail back at one delivery, a crash after the ack window. An inbox takes no new mail while it holds more than 64 aside (`queue.MaxAside`: a slice of its consumer's 1000 unacknowledged slots, and what the router reads at once), what was handed back counting until its handler has run. The one past the bound waits as the others do: handed back instead, it would spend a delivery each time another is tried again, until it is a dead letter. The consumer keeps the bound itself, so a run is still handed what is about its work by the router, which reads what lies on the inbox. A run that parks in a meet keeps its keys, and has what waits under them readmitted once it is parked: mail for it carries it on, and the rest waits again. What carries such a run on comes through this very inbox, so the router reads it for that while the run is parked, whatever waits aside.

**A request another writer left is a turn of its own** (ADR-0109's amendment "another writer's request is a turn of its own"): set aside under the run it relates to and readmitted when the run leaves, never filed into the running work. Its writer is told why once, on the one memory the routing tells by, and a reason the routing told stands over the aside's.

**The default cap is two**: with a busy conversation no longer blocking the rest, a second run keeps a seat answering an unrelated request, and a seat at rest holds no box, so the second slot costs nothing until it is used. This supersedes "A cap of two by default" below the decision and the head-of-inbox wait above it.

**Why not the obvious ways to keep the mail.** A deferral costs a delivery and returns at the head, so the busy message is the head again on the next fetch: the whole inbox blocked and the budget spent in minutes. A Nak or a pass returns it behind waiting mail spaced up to thirty seconds, about ten minutes to a dead letter, against a run of hours. A republish lands at the tail, resets the count and loops while the inbox flows. A side store (the coordination store, a list on the run's row) needs a second road into a turn with no delivery behind it, and a hand-back racing the run's leaving. The broker already keeps an unacknowledged message durably; setting it aside in flight keeps it there.

## Amendment: a seat's runs see and message each other

A run launched beside the seat's other runs is told of them and may message one of the same requester or wait for one to leave its slot ([ADR-0176](0176-a-seats-runs-see-and-message-each-other.md)). A run parked so keeps its keys and no slot: its mail waits aside behind it until it resumes or ends.

## Amendment: a meet's claim

A meet's call is answered at once for each seat it calls, and starts nothing when a seat it needs cannot join (crewlet/crewlet#2823). So the node holding a called seat decides its room and **claims the slot in the same step, under the coordinator's lock**: a fourth road into the reservation, taken before any run's write. The claim counts as a reserved slot and keeps its conversation busy, so no other launch takes the room the caller was told of, and it holds no inbox, as no reservation does. Once every needed seat is claimed the caller starts each on the seat's control topic, never its inbox, which the cap, a pause or a park holds, and the start binds the claim to the turn it runs, whose launch takes it over as its slot. A claim no start binds lapses at `sandbox.MeetClaimLife`, its slot and conversation readmitted; one bound and never launched is given back by the start that bound it. A seat let go takes its claims with it, and its next holder records a seat claimed under an older lease and never started as lost before its control topic opens, so a start still on its way starts nothing.

**Why not the obvious ways.** A check read from the store on the caller's node lags the writes still out and sees neither park, so a seat free in the answer could be full a moment later. A start on the inbox waits behind the cap, a hold or a deferral at its head, which is the wait the meet exists to remove.

## Amendment: a finishing run holds no slot and keeps its keys

A run whose turn ended while its harness runs its own passes after it waits in `finishing` ([ADR-2865](2865-a-runs-harness-finishes-its-own-passes-after-the-turn.md)): it holds no slot, and keeps its keys as a run parked on another does, so its conversation's mail waits aside until its passes end and its record goes.

## Amendment: a seat can decide what it takes on

**`sandbox.concurrency: auto` has the seat decide what it takes on while it works.** Unset, and `fixed`, are as before: room below the cap is a start. With `auto`, a delivery about to start a turn while at least one of the seat's runs works is one closed question on the seat's `intake` chain: `now`, `finish_first` or `save_usage`. It is asked last, once nothing else keeps the turn from starting, and never of a meet's wake, whose caller was told the seat joins. The question holds the new work and who wants it, what each running run works on, for whom and since when, and what the engine last read of each capped window and each plan limit. It holds no threshold and no default: what is worth starting beside the rest is the judgment being asked for, and a number in the engine would make it instead. The cap stays the ceiling, and a claim for a meet still goes by the count alone.

**The engine keeps the promises the answer cannot.** Work that waits is set aside under one key of the seat (`sandbox.AnyRunKey`), handed back each time a run of the seat leaves `Holding`, whatever its others do, and weighed again. It starts unasked once every run that was working when it was first weighed has left, so a seat can put work off and never for good. A writer's newer message in a conversation is regrouped with their waiting one, or it would run ahead of it; another writer's is a turn of its own (ADR-0109), so it is weighed by itself. A decision stands while the same runs work, a seat is asked at most sixteen times between two changes of them, and a decision nobody made starts the work, as `fixed` does. The writer is told in the engine's words which way it went. Work let start is not weighed again, whatever hands it back (its launch refused, a pause), so it cannot be put off beside one run after another. Nor can a message the seat put off that a run then takes and hands back, itself or as the copy its ending publishes: from the hand-back on it holds its writer's newer ones back again, and weighed again it still waits no longer than the runs it was first weighed beside. What was decided is kept by the node that asked, until the message is gone: a node that takes the seat over, or restarts, weighs what waited as new work.

**A decision takes up to ninety seconds, and what changes meanwhile counts.** Every gate that can keep a turn from starting is passed again once a model was asked whether the seat takes a delivery on, or once the seat's mail was held as the delivery was read. So a pause or a hold on the company that came meanwhile keeps the work from starting as it keeps any other, and a message a run read meanwhile is not run again. A wait is recorded before the setting is read again, so a revision that ends the choice either finds the wait or is seen by it. And an inbox that keeps no more aside is held only while that is so: a hand-back that makes room lifts the hold, and so does the end of a seat's choice, since what found no room may have waited by it.

**The question holds every running task's words, whoever they are from.** One requester's words never reach another's run (ADR-0109). These reach one call that starts nothing and holds no tool but its answer, one of three words; its reason goes to the node's log alone, so none of them reaches another requester.

**Why not the obvious ways.** A threshold (stop at 80% of a window) takes one share for every kind of work, though it is plenty for an answer and too little for a migration. Asking the running run puts another requester's words in its session and waits for its next step, which a long command holds for an hour. Letting the turn start and decide for itself spends the launch the decision was to save. A timer on the waiting work starts it at a moment when nothing changed; a run stopping is the moment something did.

## Amendment: a called seat can decide whether it joins a meet

**With `sandbox.concurrency: auto`, a meet's call is put to a working seat as new work is**, by the node holding it: the same three answers, from who calls and whether they lead the seat, whom their run works for and on what, whether they need the seat, and the meet's one line. `now` joins it. The others keep the seat out for a reason of its own (`finishing_work`, `saving_usage`), which the caller is told in the engine's words. This supersedes "a claim for a meet still goes by the count alone" above.

**A call is not kept.** Work a seat puts off is weighed again later; a call is answered while its caller waits, and what the caller still needs then reaches the seat in writing, as new work. A call kept for later would be the waiting meet the claim exists to avoid.

**Every seat that decides is asked before any seat's slot is claimed, for thirty seconds.** A claim keeps a slot and a conversation from other work, and one taken first, or beside the question, would do so through a model's answer, for a call that may not go on. So the caller asks those seats first, all at once, since its run sits through the wait, and one that has not decided in time joins, as `fixed` does. Each is asked by a request of its own, the caller's own node's too: a decision cut off returns once its harness has stopped and let its home go, which no deadline cuts, so a node answering for its seats together would lose every word to the slowest of them. Then it reads its call again, its own run included, and claims every seat with what each said, in the same few seconds and for the same life as before. A run the call names that ended meanwhile is declined as ended, and refuses nothing. A call that already cannot start, since a seat it needs may not be called or is held by no node, is put to nobody to decide: the rest are asked for their room alone, which is what the caller goes by next.

**What a seat said is judged at the claim, which answers it as it stands.** A seat that stays out does so while one of the runs it decided beside still works. With none left it has nothing to finish, and its room answers, as work it had put off would start. A seat that had no run as the others were asked, or that something else answered for (its cap, a pause, its run on the caller's work), is not asked. Where it works by the claim and that no longer answers for it, it stays out, rather than take the meet on with no say in it, and its caller is told that Crewlet could not tell whether it can join, not a reason that is over. So does a seat whose holder was found, or that was set to decide, only since. A pause or a hold on the company that came while any seat decided keeps out one that joins, and a run of it that took up the caller's work meanwhile joins in place of a second one. A pause or a hold that comes after the claim, before the start's turn runs, keeps the turn from running, and the seat leaves the meet for it.

**A seat that joined is not asked again.** Its start, and a later message no run of it was there to take, go by its room alone: its caller was told it joins.

**Why not the obvious ways.** Showing the caller the seat's load to decide by hands it another requester's words, and has it weigh work it does not know. Starting the seat's turn and letting it leave spends the launch the decision was to save, on a meet the others already count it in.

## Amendment: every message about a run's work joins it

A message about the work of one of the seat's runs joins that run whoever wrote it ([ADR-3065](3065-every-message-about-a-running-runs-work-joins-it.md)). This supersedes "A request another writer left is a turn of its own" above: set aside under the run, such a message is skipped as worked once the run has read it, and runs as a turn of its own where the run never read it, handed it back or ended without answering it. While the seat's mail is held it is deferred rather than set aside, so the lift finds it on the inbox.

## Amendment: a seat that decides needs no number

**With `sandbox.concurrency: auto`, a seat that names no `max_concurrent_runs` is held to none.** The number stood in for two judgments: whether another run fits, which is now its node's to say by the room the run needs ([ADR-3163](3163-a-node-takes-runs-by-the-room-they-need-not-by-a-number.md)), and whether it is worth starting, which such a seat is asked. A number between them only refuses work both would take. One the seat names still holds it, for what neither can see, such as runs that share a test database. This supersedes "the cap stays the ceiling" above for a seat that names none.

**At `fixed` the default stays two, and it stands for a decision nobody made.** Nothing asked whether another run is worth starting, and starting every one that fits would spend a launch on each message a node has room for. So a seat that names no number and whose model is down starts work beside one run. Beside two, the work waits for one of them to stop and is put to the seat again, and a meet's caller is told that Crewlet could not tell whether the seat can join. This supersedes "a decision nobody made starts the work, as `fixed` does" above, and the same of a call, past the seat's count.

**Why not the obvious ways.** A larger default is still a number nobody chose: too few on a large node, and on a small one never the limit, which is room. Dropping the setting leaves nowhere to say "one at a time". Starting whatever nobody decided on was safe only while a number stood behind it.

## Amendment: a seat that decides can give new work to a run already on it

**Whether new work is one job with a run's is the seat's to say, where nothing it names does.** What ties a message to a run is an identity ([ADR-3065](3065-every-message-about-a-running-runs-work-joins-it.md)), and two surfaces of one job can share none: a review names its pull request, never the task a run opened it for. Such a message was new work, and the seat was asked only whether it starts now or later. Either way a second run learned the job again, and two at once could undo each other's work, or meet to settle what one run would have known. So the decision takes one more answer, the name of a working run (`run_1`, `run_2`, in the order shown). The question says what two runs on one job cost, what the new work is on (its item, that item's title and the part a comment is on) and what each run works on. The engine compares nothing and suggests nothing, and the answer stays closed: one of the three words, or the name of a run.

**What the seat gives a run is that run's as what it read is.** The conversation joins what the run works on, as the farthest of the relations a message is ranked by (`intake_same_work`), so the message goes the way of every other about the run's work: filed on its record as it works, set aside behind it, skipped once read, weighed again where it was not. What follows in the conversation goes there unasked, whoever writes it. The relation holds from the gift on, and by the run's record once the seat restarts or moves.

**A wrong answer drops nothing.** The run is told that its seat judged the message part of its work and that nothing it names says so, and hands back one that is not. The seat is then asked again at once, that run not among the answers, since its word alone had made the message wait for it. A conversation is given to one run at a time and to none twice, so this ends. The run keeps its own requester's permissions and the engine says who wrote the message, as of any other.

**Work that waits no longer is put to the seat once more, where a run may have it.** Every run it was first weighed beside has stopped, so it is not put off again: it starts, or is given to a run that began since. With none to give it to, or past the sixteen decisions, it starts unasked. This supersedes "It starts unasked once every run that was working when it was first weighed has left" above.

**A meet's call takes the same answer.** The named run is called as one the engine finds on the caller's work is. One that takes no message by the claim answers busy on the work, and one that has left by then leaves the seat out: it never said that a new run joins.

**Not offered**: a run whose ending is decided; what no run can be handed (a task, a schedule's fire, a delegated review, an event its source does not state); and a message still on a parked run's record, since one message is one run's.

**Why not the obvious ways.** Tying a pull request to the task it was opened for covers one pair of surfaces, and calls every review of it the task's job, which only the seat can say. Asking of every message on a busy seat spends a model on what identity settles for nothing. Leaving two runs to find each other and meet spends a launch and a meet on what one answer says.

## Amendment: a called seat is met in its own session on the work

**A meet is about one session's work**: the caller's, or that of the called seat's session its call names. The seat's run at work in it joins and takes no slot; its last session on it is resumed, or a new one starts where it had none, and either takes one ([Meets](../docs/concepts/meets.md#calling-a-meet)). A seat busy with other work is met by its room alone. This supersedes, for a call, the relations a message joins a run by ([ADR-3065](3065-every-message-about-a-running-runs-work-joins-it.md)): a run on an item the tracker links to the caller's, or on another task that one of the two wrote on, is listed to the caller and never joins for its work.

**What one of two runs wrote ties them only where they are not each on a task of one tracker.** A pull request's run and the run of the task it was opened for share no name but that write, and are on one job. Two runs on two tasks are on two, whichever commented on the other's.

**The caller judges which session a meet is about, and names it by its turn.** The engine lists the sessions it could name, says what each is on, and suggests none ([ADR-0176](0176-a-seats-runs-see-and-message-each-other.md#amendment-a-run-lists-a-colleagues-sessions)). A turn that names no session of that seat refuses the call, as does one whose work an [outsider's](../docs/concepts/identity-and-access.md#an-agent-uses-only-the-apps-of-the-person-it-works-for) keeps apart from the caller's, and the seat's node reads it again as it decides.

**A session that is over is resumed for work that may have all of it, and else a new one starts.** A run at work keeps its own permissions and weighs what it says. One that goes on in a session has read everything there, whoever that was for. So the outsider's words the two came with are the same or none, the session is in no email's conversation, and it holds no email of the seat's that the caller's work may not see, but one written for the same requester ([ADR-3915](3915-agents-email-runs-inside-the-engine-and-no-person-stands-in-between.md)). A turn's end records whose words came with its work, since its run's row is gone by the time a meet asks. The turn that starts reads its conversation by the same rule, since another turn may have ended there after the call was answered, is told by it too of what ends there later, and doesn't start where it has nothing to go on from. **The meet's own conversation is exempt**: a turn starts there as any does, and only the emails count.

**Why not the obvious ways.** Joining a run that is near the work costs no launch, and brings a colleague in from a session that knows nothing of the question while the one that does lies ended beside it. Naming the item in the call fits neither a session on none, a chat thread's, nor an item that several sessions worked. Matching the call's words to a session is the engine guessing at what its caller has just judged.

## Amendment: a run that waits for a person goes on in a meet

**A called seat whose run on the work waits for a person's answer is met in that run.** It takes a slot, goes on in its own session with its question still put, and waits again once its job ends ([ADR-0213](0213-an-agent-decides-whether-its-run-stays-open-for-work-still-running.md#amendment-a-meet-carries-a-run-on-beside-its-question)). The answer may take days, and the call was refused for as long (`busy_on_work`), though the session that knows the work was there and its slot was free.

**The slot is claimed as the holder answers, and lent to that run alone**, so what the caller is told holds whatever starts on the seat before the first message arrives. Each later message that finds the run waiting claims one the same way, and where there is none to claim, or no budget or room for the job, the seat leaves the meet with why.

**A run that waits for a permission or for another run stays busy on the work.** Its next step is the one it waits for, so a job opened for a meet could only ask again. And a comment on the work still starts a turn of its own ([ADR-3065](3065-every-message-about-a-running-runs-work-joins-it.md)): nobody waits live for what comes of it.

**Why not the obvious ways.** A second run beside the one that waits learns the job again and answers for work it did not do. A slot kept for each run that waits for a person is one the seat's other work goes without for days.
