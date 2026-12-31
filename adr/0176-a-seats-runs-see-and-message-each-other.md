# ADR-0176: A seat's runs see and message each other, and a run may wait for another

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestARunIsShownItsOwnSeatsRunsWhole`
  - `internal/engine.TestAWaitParksAndIsAnsweredOnEachWayItsRunLeaves`
  - `internal/engine.TestAWaitThatWouldCloseACycleOfRunsIsRefused`
  - `internal/sandbox.TestTwoRunsShareARequesterOnlyWhereTheirCeilingsNameOne`
  - `internal/sandbox.TestARunWaitingOnAnotherKeepsItsKeysUntilItResumesOrEnds`
  - `internal/sandbox.TestAReplyNeverAnswersARunWaitingOnAnotherRun`
  - `internal/engine.TestASecondTurnNeverStartsInAWaitingRunsConversation`
  - `internal/agent/runner.TestALaunchListsTheRunsAroundItAndOffersTheirToolsOnlyWhenThereAreSome`
  - `internal/engine.TestOtherSeatsRunsOnTheSameWorkAreListedByHowTheyRelate`
  - `internal/engine.TestAWaitCycleThroughAnotherSeatsRunIsRefused`
  - `internal/engine.TestTheRunsAroundARunAreOneBoundedListing`
  - `internal/engine.TestARunAndTheRunOnTheTicketItFiledSeeEachOther`
  - `internal/sandbox.TestWhatEitherRunWroteFindsItInOneListingOfTheRows`
  - `internal/engine.TestAJobParkedOnItsOwnCallIsAnsweredOnceAtItsPark`
  - `internal/engine.TestAParkedCallsResultReachesItsSessionByTheRelaunchWithNoNote`
  - `internal/agent/prompts.TestEveryRunRelationIsSaid`
  - `internal/agent/runner.TestACarriedOnRunIsToldWhatItsSeatDidMeanwhileOnce`
  - `internal/agent/runner.TestACarriedOnRunReachesTheRunsAroundItNow`
  - `internal/agent/prompts.TestACarriedOnRunIsToldItsSeatsOwnTurnsWhole`
  - `internal/agent/prompts.TestWhatTheSectionLeavesOutIsCounted`
  - `internal/engine.TestARunIsToldItsSeatsEndedTurnsWhoeverAsked`
  - `internal/engine.TestAnEndSaysWhomItWorkedForOnlyOnceEveryLogReaderReadsIt`
  - `internal/sandbox.TestAnEndSaysWhatItsTurnWorkedOnWhereEveryReaderReadsIt`
  - `internal/executordomain.TestEveryTurnOfTheSeatThatEndedMeanwhileIsTold`
  - `internal/executordomain.TestOnlyTheNewestEndedTurnsAreHandedOver`
  - `internal/executordomain.TestEachOfSeveralTurnsInARowIsTold`
  - `internal/executordomain.TestWhatIsKeptOfATakenTurnGoesWithTheRetentionAndItsSeat`
  - `internal/engine.TestATurnWhoseEndIsNotLoggedYetIsTold`
  - `internal/engine.TestAWaitedRunsEndIsReadThoughALaterTurnTookItsRow`
  - `internal/engine.TestAStoppedRunIsInFlightUntilItsEndIsSaid`
  - `internal/engine.TestARunIsShownAColleaguesSessionsAMeetCanBeAbout`
  - `internal/engine.TestAColleaguesSessionsAreShownWithinWhatTheTurnMayRead`
  - `internal/engine.TestAColleaguesSessionsAreRefusedWhereTheyCannotBeMet`
  - `internal/engine.TestARunIsShownWhoWorksOnAnotherPartOfItsGoal`
  - `internal/agent/prompts.TestARunIsToldWhoIsOnAnotherPartOfItsGoal`
  - `internal/worklet.TestTheTasksInOnesTreeAreTheLiveOnesUnderItsTopLevelTask`
- **Cost-when-tried:** with a cap above one ([ADR-0169](0169-a-seat-runs-up-to-its-cap-of-runs-one-per-conversation.md)) a seat runs several runs at once, and nothing told one of the others: two could take the same work item, push the same branch or answer one person twice, each finding out only from the wreckage.
- **Tag-status:** unreleased

## The decision

**An executor's run launched while its seat holds other runs is told of them and given three tools.** Its brief lists each run in flight on the seat (its turn, stage, work item, and, for a run working for the same requester, its conversation's kind and whether it is the caller's, the branch it named, when it started and its task's title), with one line on when to use the tools: overlap on the same item, branch or conversation; an unrelated run is unrelated. The run's surface then offers `list_runs`, `message_run` and `wait_for_run`, beside `ask_and_wait`. Both are read once, from one listing of the seat's runs, with no model call; a launch that finds none is told nothing and offered none.

**What a run is shown of another follows whom each works for.** Two runs share a requester when their ceilings name one principal, read in the order the ceiling composes it ([ADR-0109](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md)), a run's own work as its seat's; a stranger is nobody's. Another requester's run shows its stage and item alone, since its task's words carry that requester's data.

**`message_run` files a message as an item on the receiving run's record**, read at its next step under a wake's heading, fenced as the sending run's executor's words ([ADR-0040](0040-content-a-model-reads-carries-its-provenance.md)), naming the sending run and whom it works for. It is information, never a request: the receiving turn's task, requester and apps are unchanged. It is refused:
- between runs of different requesters, since a run's words carry its requester's data and no label decides whom data is for; the refusal says to tell the requester instead;
- to the caller's own run;
- to a run not launching or running, or whose harness reads no note;
- past the sending job's two messages or the receiving job's two, never cut.

The message rides a wake item ([ADR-3065](3065-every-message-about-a-running-runs-work-joins-it.md)), an item of its own, sealed in its own domain (`seat.run.message`) and naming its sending run in the clear: so it is served, confirmed, told again to a continued session and kept as the turn's once read, and holds one of the job's four wake items and its hook take. Two each way, because one message tells what a run is doing and one answers it; a third is a conversation for the requester. And never more than half the job's wake items, so what people write about its work keeps room to join.

**`wait_for_run` parks the run as a question does**, with its own words for why, on a run of its seat holding a slot. The wait is put to nobody. The node holding the seat watches the waits on its seats and, once a wait's run leaves its seat's slots (it ends, fails or parks), carries the waiting run on from its row, never recording an answer, telling it how: ended and its outcome, parked and on what, or gone with nothing on record; what it pushed; and the first lines of what its reviewer said landed, inside that account's fence. A run leaving on the node nudges every watch; a watch reads again at least every minute. The waiting run's requester is told once, on the conversation's line, why its work waits. **A waiting run is a turn still in flight on its conversation**, so a conversation never runs two turns at once through the wait. Answered or not, it keeps its keys, its conversations and its own key, and holds no slot, unlike a run parked on a question, whose next message in the conversation is the answer the park routes. No reply there answers the wait; its mail waits aside behind it ([ADR-0169](0169-a-seat-runs-up-to-its-cap-of-runs-one-per-conversation.md)'s aside), its writer told once that the work waits on the run. Resuming, it hands that mail back to be screened against it running, where a message about its work joins it; ending while parked, it frees and readmits its keys. A wait whose run outlives it ends as an unanswered question does: its box is reaped at its pause TTL and it waits in `reseed` for the answer.

**A wait that would close a cycle is refused**, followed through the seat's runs' waits for at most eight runs. No cycle can hang (each waiting run has parked, which answers the runs waiting on it), so the refusal saves both runs a park whose only answer is that the other parked.

## Why the obvious alternatives are wrong

**A new item kind beside wakes.** A session read asks about a bounded number of hook takes, and the kinds there are use all of them; a message from another run is a wake's shape, read where a wake is read.

**Messages between any two runs of a seat.** A run working for one person passing what it read to a run working for another would hand one person's data to the other, the ceiling ADR-0109 keeps; "the same seat" is no requester.

**Waiting inside the tool call.** It would hold the harness, the box and the slot for as long as the other run takes, which is the reason a question parks ([ADR-0077](0077-a-tool-call-that-needs-approval-parks-its-run-in-the-shape-a-runs-ask-does.md)).

## Amendment: other seats' runs on the same work

A run is also shown other seats' runs on its work: on its work item, in its conversation (its identity, a thread where the surface has them; never a schedule's, which each seat it fans out to works alone), on an item the tracker links to its item (a dependency, a link or a duplicate, either way, at most sixteen), or on an item or conversation one of the two runs created or wrote, named by which way it goes: a run on the ticket the caller's calls filed or in a thread they posted in, or the run whose calls filed the ticket, or posted in the thread, the caller works on. A thread counts where the run's set names it, so a Chatlet thread does; a vendor chat post made through an MCP server names none. They are found in one listing of the fleet's runs, never one read per seat or per run, at most eight, oldest first, after the seat's own, each line naming the run's seat and how it relates. What a line shows follows whom each works for, as above.

What a run created or wrote is the set its log keeps ([ADR-3065](3065-every-message-about-a-running-runs-work-joins-it.md)), and its row keeps a key of each record (the first sixteen bytes of its SHA-256, in hex), folded in by the write that records the call's spend, so the listing matches both ways on the rows it reads and the caller's own set is on its row. Not the records themselves: at their bound, escaped, they weigh about 200 KB, past the room a row keeps for a later build's keys; nor a read of each run's log, up to 3.5 MB each.

A message to another seat's run, and a wait on one, take the same terms and one more: the caller's seat must reach the other seat as `a2a_ask` reaches a colleague, an agent seat the chart's authority offers the ask's verb to the caller's seat for, so a seat the chart keeps from asking a colleague cannot message that colleague's runs either. A wait on another seat's run also needs the same requester, since its answer carries that run's report. The message carries the sending run's requester as an ask does (`types.WorkingFor`, composed from the sending run's row), and the receiving run reads it as a run's message is read, naming the sending seat and whom it works for. The cycle walk reads each run a chain reaches that the caller's listing does not hold, at most eight. A run waiting on another seat's run is answered by its own seat's watch, which reads the other run's row, and its ending from the executor log once its row is gone, at least every minute.

This answers [crewlet/crewlet#394](https://github.com/crewlet/crewlet/issues/394): a run sees the work in flight around it and may ask it, only where the other run's harness takes a note.

## Amendment: a run parked on its own call

A wait may name the run's own bridged call in place of a run. A harness that gives a call up at a clock no setting moves has its runner state that ceiling, and the tool bridge answers a call still running before it as a phase answers one ("end your turn now: you will be resumed with its result"), first parking the job on the call as a wait put to nobody. The run's collection waits for the call before the job parks, so the seat's watch carries the run on at once, in its own session, told that its call returned, its brief telling the call and what it returned. A job that works on is handed no item of the call, so its relaunch tells it once. Every call promised a resume is added to the job's parked calls, a second one and one after a question or a wait included, never refused as asked already: whatever answers the job, its resume tells each. Not a relaunch cause of its own: a wait already is a question put to nobody that the engine answers, and a question's answer already carries a run on in its session.

## Amendment: the engine's answer is never recorded as an answer

The watch once answered a wait or a call park as an answer by turn, recorded and sealed as an operator's answer with keys saying it was the engine's. A build without those keys, in a rolling upgrade, dropped them and told the run "the person you asked answered". So the watch puts a wake of its own type on the seat's control topic (`executor_wait_over`, naming the run and the job that parked), and the seat's holder carries the run on from its waiting row: it reads how the waited run left, or which calls returned, and claims the run straight out of waiting. The claim keeps its own take and revival on the row, so a holder that stops between the claim and the turn leaves the run waiting again, and one whose turn took it is never carried on twice. A build without the wake drops it as any type it does not know, and finds no answer on the row. A call park is marked in the job's parked calls, never as a wait: that build reads a wait as one on the run it names, and one naming none as that run gone; it parks the call park as the question it reads, put to the seat's people, whose answer is a person's own. That build keeps the parked calls and the claim through its relaunch, as keys it does not know, so each names its job and is read as none under another; and its watch's answer by turn, reaching a run this build carries on, is spent unrecorded.

## Amendment: words between runs pass only in a meet

`message_run` is gone ([ADR-0216](0216-agents-meet-live.md)): a run tells another run on the same work what it is doing by calling it into a meet, and the run's message item, its seal (`seat.run.message`) and its bound of two each way go with it. A launch beside the seat's other runs is offered `list_runs` and `wait_for_run`. A wait on another seat's run takes the reach a meet's call takes, the chart's `meet.call` row.

## Amendment: a seat's own runs in flight are shown whole

A run is shown its own seat's other runs whole, whoever asked for each: whom it works for, its conversation's kind, its branch, its start and its task's title in its fence. What of one to pass on to whom is the run's to judge, as with its seat's ended turns ([below](#amendment-a-run-carried-on-is-told-what-its-seat-did-meanwhile)). Withheld, a seat could not tell that two people had asked it for one thing. Another seat's run for another requester still shows its stage and item alone.

## Amendment: a run carried on is told what its seat did meanwhile

A run that waited (on a question, a held call, another run, or a review that sent its round back) may be carried on days later, and its brief told it only of runs still in flight. A turn of its seat that began and ended in between had left them, so the run repeated or undid what its own seat had done.

**Every relaunch reads both again.** Its brief lists the runs around it now, whose tools it is offered where there are any, and tells each turn of the seat that ended in its conversation or on its work item: when and how it ended, whom it worked for, and, each inside its fence, what it was asked, what its reviewer said landed and what stopped it.

- **Whoever asked for it.** A seat's own work is not withheld from it, but for a turn that holds an email this work may not see ([ADR-3915](3915-agents-email-runs-inside-the-engine-and-no-person-stands-in-between.md)) and, for a run that a meet started in another conversation than its own, one whose work came with other words from outside the company ([ADR-0169](0169-a-seat-runs-up-to-its-cap-of-runs-one-per-conversation.md)), which are not counted either: a run that cannot be told what its seat did for somebody else cannot build on it. The engine names whom each turn worked for, and what to pass on to whom is the run's to judge. A wait's answer carries the report of the run waited for on the same terms.
- **The turn's end records both**, its item and whom it worked for, on the executor log. They are written once every node applying the log reads them, so an upgrade defers no end; a turn whose end named nobody is told with its words, saying that is not recorded. An end written before then keeps no item either, so a run that shares only the item with it is never told of it.
- **Each of several in a row.** A turn's end takes the rows of the turns its first read was told of ([ADR-0073](0073-a-seats-executor-session-is-a-sealed-object-its-turns-row-names.md)), so in a conversation of short turns only the last one's row stands. What is told of each is kept apart as its row goes, with no session, until the retention or the seat's removal: a table of its own, since a mark on the row would leave every reader of a conversation, a seat's list and its budget to skip it. It grows by a row a turn, 0.6 KB with 300 bytes of words and about 11 KB at its bounds, so a seat with 100 ordinary turns a day holds some 2 MB over 30 days. `read_session` on such a turn names the turn that carries its conversation on.
- **One whose end is not logged yet**, its captures settling or its harness's own passes running, is told from its run's row, at each relaunch until the log has it and once more after. A stopped or lost run whose box is still being read for its end is shown in flight, `finishing`, until then.
- **Not past the retention.** A run that waited longer (30 days as shipped) is not told the turns the retention took, nor counted them; with `conversation_session.enabled: false`, none.
- **Once.** The parked turn keeps the log position its brief told through. A session that holds that brief is told only what ended after it; one that may lack it (restored from an earlier job's capture, cut off before its brief, compacted, or new) is told everything since the turn began. A failed read tells nothing and moves no position.
- **The newest sixteen, within 16,000 bytes, the rest counted**, naming no tool to read them with: `list_sessions` and `read_session` show none whose row a later turn's end took.

**Reading the runs' rows instead** finds nothing: a run's row goes with its end. **Telling them since the park** misses what ended between a brief and the park, which the run was never told either.

## Amendment: a run lists a colleague's sessions

**`list_runs` with a colleague's handle answers that seat's sessions**, its runs in flight and the newest ten it ended with a session kept, so that a run about to call the colleague judges which of them the meet is about ([ADR-0169](0169-a-seat-runs-up-to-its-cap-of-runs-one-per-conversation.md#amendment-a-called-seat-is-met-in-its-own-session-on-the-work)). It is offered wherever `call_meet` may call colleagues, whatever runs are around, and answers only for a seat the chart's `meet.call` row lets the caller call, and only the sessions that call could name.

**Each is named by its work**, its item by its key. That item's title is shown where whom the caller works for may read the tracker, since it is the tracker's to show and not the session's. What was asked of a session follows whom it worked for, as every line of another seat's run does, so one of another requester that is on no item is left out: nothing of it could be judged.

## Amendment: a run is shown who works on another part of its goal

Agents often work towards one goal together, each on an item of its own under one top-level item. Shown only the runs on their own work, those on different parts did not know of each other, and each settled alone what the others then had to live with.

**A run is also shown other seats' runs on an item under the same top-level item as its own**, at any depth, or on that item itself, after those on its own work and within the same eight. The line says so (`same_top_level_item`) and names the part by its item's title, where whom the caller works for may read the tracker. The brief says why such a run is listed and leaves to the agent whether to talk, which it does in a meet ([ADR-0216](0216-agents-meet-live.md)).

**The top-level item is what says that two runs share a goal**: somebody filed the parts under it. A project says no such thing, since it holds all of a team's work, and neither does a likeness between two items' words. Only Worklet's tree is known to the engine, so with another tracker a run is shown the runs on its own work.

**The tracker is asked which of the items being worked on now are in the tree**, by their ids, never for the tree, which holds the work of months. A read that fails costs the run these lines alone, and is logged.

**A standing conversation for the goal, read by every agent on it,** would put each one's words into the sessions of all the others, whatever part they are on, and nothing would say when it ends. Who is on what is told to all of them; what one says reaches those it is said to.
