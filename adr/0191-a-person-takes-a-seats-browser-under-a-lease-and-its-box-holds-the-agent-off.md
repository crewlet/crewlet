# ADR-0191: A person takes a seat's browser under a lease, and its box holds the agent off

- **Status:** accepted
- **Authority:** `internal/browser/control`
- **Enforced-by:**
  - `internal/browser/control.TestAHoldIsWhatTheStoreSaidOfTheLeaseAtMostATTLAgo`
  - `internal/browser/control.TestALeaseTheJobCannotReadIsNoHoldOneTTLPastItsLastGoodRead`
  - `internal/browser/control.TestAJobStatesNoHoldBeforeItsFirstReadAndAsksAgainAtThePace`
  - `internal/browser/control.TestOneNodeWatchesTheClassOnceForEveryJobItHolds`
  - `internal/browser/control.TestEveryWatchOfTheClassIsFollowedByAReadOfEveryLaunchItFollows`
  - `internal/browser/control.TestFiveMinutesAfterHeldEndControlIdle`
  - `internal/browser/screen.TestAHubAnswersNoPollBeforeItsJobsControlHasRead`
  - `internal/browser/screen.TestAHubWithoutAControlServesItsScreenAndNoControl`
  - `internal/engine.TestANodeFollowsItsSeatsBrowsersControlOnlyWhereItsStoreOffersTheClass`
  - `internal/browser/boxhelper/control.TestABrowserCallDuringAHoldIsRefusedInTheEnginesWords`
  - `internal/browser/boxhelper/control.TestATakeIsArmedOnlyOnceTheModelsRunningCallHasEnded`
  - `internal/browser/boxhelper/control.TestAHoldLapsesWhenItsRenewalsStop`
  - `internal/browser/screen.TestATakenBrowserHoldsTheAgentOffAndTellsItOnceAcrossTheWire`
  - `internal/browser/boxhelper/live.TestARelayRestatesAHoldOnlyForWhatItsAnswerLeftIt`
  - `internal/browser/control.TestEveryEndQueuesTheEnginesWordsOnceAndAnUntoldEnd`
  - `internal/browser/control.TestAnEndReadOnlyAfterItsLeaseTurnedUnreadIsStillQueued`
  - `internal/browser/boxhelper/live.TestTheRelayHandsAHoldOverBeforeItsCommandsAndItsEndAfter`
  - `internal/browser/boxhelper/live.TestTheRelayMovesItsCursorOnlyOnceItHandedTheCommandsOver`
  - `internal/browser/boxhelper/control.TestTheFirstCallAfterAnUntoldEndIsRefusedOnceWithEveryEnd`
  - `internal/browser/control.TestTheViewSaysHeldOnlyForThisJobsLiveEpochWithItsRelayHeard`
  - `internal/browser/screen.TestAHubWhoseBoxPlaysNoHoldOffersNoControl`
  - `internal/api/browserapi.TestOnlyAPersonSignedInThroughTheirOwnBrowserTakesABrowser`
  - `internal/api/browserapi.TestControlIsDecidedOnTheRunsSealedAnchor`
  - `internal/api/browserapi.TestEveryRenewalAndHandBackDecidesTheVerbAgainAndARefusalRevokes`
  - `internal/authz.TestControllingABrowserIsDecidedForExactlyWhoMaySteerTheSeat`
  - `internal/browser/control.TestAHoldIsOnTheRecordFromItsTakeUntilItsEnd`
  - `internal/browser/control.TestAnEndNoJobReadLiveIsOnTheRecordOnceTheNextJobReadsIt`
  - `internal/agent/runner.TestACollectedRoundCarriesItsBrowserHoldsToItsReview`
  - `internal/e2e.TestAPersonTakesASeatsBrowserFromItsAgentInAContainer`
  - `internal/api/browserapi.TestTheViewOffersControlExactlyWhereATakeIsAdmitted`
  - `internal/browser/screen.TestAStreamOffersTheBrowserAsTheStateReadDoesThroughAPark`
  - `internal/browser/control.TestAHandBackEndsTheLeaseBeforeItReleasesTheBox`
  - `internal/browser/control.TestAWaitWhileTheLeaseIsUnreadAnswersUnavailableAtItsBound`
  - `internal/browser/control.TestAWaitTellsTheBoxBeforeItAnswersTheModel`
  - `internal/browser/boxhelper/control.TestAWaitsToldDropsItsEndAndOneBeforeItsEndLeavesNone`
  - `internal/api/browserapi.TestEveryBatchDecidesTheVerbAgainAndARefusalRevokes`
  - `internal/browser/control.TestABatchOfAnotherOwnerCredentialOrTakeIsRefusedAtTheHolder`
  - `internal/browser/control.TestABatchOnALeaseReadLongerAgoThanARenewalIsQueuedOnlyAfterARead`
  - `internal/browser/control.TestABatchIsNeverQueuedForABoxThatPlaysNoInput`
  - `internal/browser/control.TestAnOutOfOrderAnswersEveryRetryOfItsBatchForGood`
  - `internal/engine.TestAPersonsInputCrossesToTheSeatsHolderAndSurvivesASeatMove`
  - `internal/engine.TestNothingAPersonTypesReachesALogOrAnEvent`
  - `internal/api/browserapi.TestNothingAPersonTypesReachesTheRoutesLog`
  - `internal/browser/screen.TestAPersonsClicksTypingAndAnswersLandInARealBrowserAcrossTheWire`
  - `internal/browser/boxhelper/control.TestBatchesApplyInOrderOnceEach`
  - `internal/browser/boxhelper/control.TestABatchGivenUpAtAGapNeverApplies`
  - `internal/browser/boxhelper/control.TestTheGuardRefusesASensitiveFieldWhereverFocusIs`
  - `internal/browser/control.TestEveryQueuedBatchRestartsTheIdleClock`
  - `internal/api/browserapi.TestACallerWhoLeadsNobodyIsRefusedABatchAsATake`
- **Measured:** on 2026-12-14, with Docker on a 12-core Linux host, in a container box of the engine's own launch at Playwright's expected Chromium 159.0.8154.6, over two runs, each with a script standing in for a person's screen, which took the browser and sent a batch about every second: held, a page that kept moving went at 6.78 to 6.92 frames a second with no batch, a tenth of a second's pace with each capture's own 46 to 48 ms on top, and at 7.06 to 7.19 with the batches, against 1.82 to 1.83 watched; every timed batch's first frame came tagged, the time from the batch's request to that frame reaching the script's stream p50 108 ms and p95 142 ms over 265 batches, inside the 100 to 250 ms a container's input-to-frame time is estimated at, its p50 at the bottom of the 100 to 150 ms comfort limit and its p95 past that limit on one run (151 ms over 130, against 135 ms over 135 on the other), on the page that kept moving (158 ms over 135, a batch that applied while a capture was under way waiting it out, against 136 ms over 130 on a still page) and over the nine tagged batches of each run's scripted session, of clicks, typing, a dialog's answer, a select, a copy and scrolls (184 and 171 ms); the box's own figure, from its relay's handover to that frame, was p50 98 ms and p95 132 ms over the 265, the slowest tag 293 ms and the slowest sample 305 ms, both a 64-event batch's; the hold's trace held exactly the samples the script handed on (p50 108 and 109 ms, p95 145 and, past the comfort limit, 155 ms over 146 and 141) and the tags its stream carried (p50 99 and 98 ms, p95 125 and 142 ms over 147 and 142); at most 9 frames reached the stream in any second, a job's frame limit replayed over them never below 2.66 of its burst of 4; and the box spent 34 to 35% of one core more than unwatched while held on the page that kept moving, 44 to 45% with the batches, mostly Chromium taking captures, against 6.3 to 9.5% watched, and 1.2 to 1.3% in all while held on a still page with no batch
- **Tag-status:** unreleased

## The decision

**A person controls a seat's browser under a lease per launch that the
coordination store judges, and the node holding the seat follows it and
states it to the job's box.** The lease is coord's control class, one holder
at a time. The node holding the seat watches the class once for every job it
holds, and every watch that begins is followed by a read of every launch it
follows, since a watch hears nothing written before it. A live lease is
stated to the job's box as a hold on every answer to its relay's poll, with
the engine's words to the model.

**A read is the store's word for one TTL from when it was asked, and no
longer.** Once a TTL has passed with no read landed, the lease is unread: no
hold is stated and nothing is ended until a read lands. No poll is answered
before the job's first read. A node whose store offers no control class
serves its screens and no control. Idle is counted on the seat's holder from
the box first saying it holds, and again from each batch of the person's input
it queues, so a seat move or a recovery counts afresh.

**The box holds the agent off once its running call has ended, and for no
longer than a lease's TTL past the last answer stating the hold.** The job's
relay hands the box each answer's hold, and while it lives the box refuses
every call of the job's model in the engine's words. A take arms while the
model's call runs and holds once none does, and a call still running at the
arming bound is cut off. Each answer restates the hold, and one not restated
lapses within the lease's own TTL, a relay that reconnects restating only
what is left of it: so a box cut off from its hub holds up to a TTL past the
lease's end. Its detail is `internal/browser/boxhelper/control`'s.

**The agent is told how a person's hold ended, in the engine's words, at
its next browser call.** The node holding the seat queues the words of every
end it reads of a control it stated. An end read while the last read still
holds is queued in the move that drops the hold, so the answer releasing it
carries them. A lease whose read runs out first, as at every lapse, which no
write announces, is let go with none, its end not yet known, and its words
follow once a read finds how it ended. The relay hands the box an answer's
words before its release. The agent's next browser call is refused once with
every end it was not told of, the hold's own words standing for an end whose
words have not come, and words that close them, and the call after it runs;
words that come later for an end it was told of so are told at its next
call. The words are `internal/browser/control`'s, and the refusal's detail
is `internal/browser/boxhelper/control`'s.

**A box's check-in says what it plays, which each hub keeps for its life,
and a person's control is shown only where the box plays the hold.** A hub
that serves control and has heard no check-in shows none, so a take tells a
box not yet heard from one that cannot hold; one whose box names the hold
shows who controls the browser, held only for the job's live epoch the box
says it holds with its relay heard, and nobody while the lease is unread.
The relay restates its check-in to every new hub. The view's detail is
`internal/browser/control`'s.

**Every hold the node holding the seat read live and then read ended is
traced in its turn, once, by that node,** with the box's report of the hold
where it comes within one poll's hold; a run's end traces the hold it ends at
once, and a seat leaving leaves the trace to the next holder. A hold that
ends before the next holder first reads it, like one that begins and ends
between two reads, is untraced, as it is untold. The report is the box's
claim, and the trace's detail is `internal/browser/control`'s.

**A person who may steer the seat takes its browser, decided again at
every take and renewal on the run's sealed anchor.** The verb is
`executors.browser.control`: the seat's leads and administrators, each in
their own dashboard session, never a token, an agent seat or Ask Crewlet.
Each take and each renewal decides it again, on the seat the run's record
names under its seal, never the record's plain handle, and a renewal it
refuses ends the hold. The routes' detail is `internal/api/browserapi`'s.

**The browser's state and stream offer it exactly where a take would be
admitted and find the browser ready to hold.** Each says whether the person
reading may take the browser: the take's own admission, decided on the
record the read was decided on, beside a state the take's own test of it
lets through, ready with who controls it told, so never beside an outcome
the record decides, a park's among them, a silent holder or a box that
cannot hold the agent off. Whether somebody holds it now stays the store's
to answer at the take, and the same answer shows who does. The read and a
stream tell the offer through the one teller they share, so they cannot
tell it apart, and a stream decides the admission again wherever its hold
keeps the stream: the offer moves as a published company moves the take,
and a move of its reader's sign-in that would move it ends the stream
instead; withdrawn, it ends nothing, since its reader may still watch. Its
detail is `internal/api/browserapi`'s.

**Every hold is on the run's record, for its round's reviewer.** The node
holding the seat writes each hold it reads live to the run's record as it
first reads it, and completes it as it reads its end, so a collection,
which reads the record before the job's opening closes, finds a hold live
at the job's end. An end no job read live, as one that came while the seat
moved, is completed by the seat's next job as it first reads the lease, so
no reviewer reads an ended hold as lasting until its job ended. The
round's reviewer is shown who held the browser, from when to when and how
it ended, as no doing of the agent's browser tools apart from a call the
agent had started before the take reached its box.

## Why the obvious alternatives are wrong

**A deadline judged on its reader's clock.** The seat's holder would keep or
end a person's control by its own clock, which may stand far from the store's
inside the skew a fleet tolerates. Whether a lease lives is the store's word;
the holder's clock only times how long it trusts a read and when it reads
again.

**A hub answering before its first read.** An answer stating no hold releases
whatever hold the box carries from the seat's last holder, a live person's at
a seat move or a recovery. The price of answering none first is that a job
whose node opens it while the store cannot be read serves no screen until it
can.

**A last good read restated while the store is silent.** It outlives the
lease by the outage, holding the agent off a browser the store has already let
go. Stating an end instead would tell the agent what nobody knows.

**A take that holds at once, or one that waits without bound.** Held at once,
a take completes while the agent's last call still acts on the page, so the
person and the agent act on the browser together. Waiting without bound, one
call that never returns, a script awaiting its page's own promise, keeps the
take waiting for good.

**What a box plays read from a poll's parameter, or from its newest check-in
alone.** A parameter says what the relay sends, not what its box can do: a
relay's first poll names no cursor, so every box would read as one that
cannot hold, and none would read as one that also takes a person's input.
The newest check-in alone would withdraw control mid-hold at every
supervisor restart, the relay's own check-in naming nothing meanwhile, so a
take would read a box that holds as one that cannot.

**Letting the agent's next call run, the end's words beside its answer.** The
call acts on a page the person may have changed under the agent, on a
snapshot that no longer holds, before the agent has read what happened.
Refused once, it is made again, if the agent still needs it, on a fresh
snapshot. Telling the end only to an agent that asks leaves one that never
asks acting on that page blind.

**An offer decided apart from the take, or by its admission alone.** A
second copy of who may take drifts from the first, offering a take its
admission refuses or hiding one it admits; decided as the watch is, it
offers the browser to everyone who may watch it, a machine token and the
plain handle's lead among them. The admission alone offers a browser its
take then refuses, all through a park, so a panel drawing it offers a
person a take that cannot succeed. Withheld while somebody holds the
browser, it would guess the store's answer from the hub's account of the
hold, which lags the store, rather than share a test the take makes, where
`control` already says who holds it, the reader included. And a stream
ended where the offer is withdrawn takes the screen from a reader who may
still watch it.

**A take decided once, or on the record's plain handle.** Decided once, a
person who no longer leads the seat keeps its browser for as long as their
client renews it. The plain handle is written in the clear, so a write could
move whose browser a decision is about.

## What this does not decide

The routes a person takes, renews, lets go and hands it back on, which are
`internal/api/browserapi`'s; the box's arming, lapse and refusals in detail,
which its helper decides; the words of each end and how many wait, which the
control package decides; the lease class itself, which is coord's; and how a
box's screen reaches the seat's holder, which is
[ADR-0182](0182-a-seats-browser-screen-leaves-its-box-only-for-its-seats-holder.md)'s.

## Amendment: a hand-back ends the lease before the box lets go, and its note is told to the agent alone

**A person hands a seat's browser back through the node holding the seat,
whose job ends the lease before anything reaches the box.** The node serving
the person asks the seat's holder on a signed channel
([ADR-0031](0031-every-state-log-record-is-signed.md)'s amendment "a person's
hand-back of a seat's browser is an instruction"). The job ends the lease
`handed_back` with a compare-and-set at the hold's epoch for its owner, and
only where that write is what ended it does it queue the end's words, with
what the person said they did and their note, in the move that lets the box
go. A write that found the lease ended already, or that the store did not
answer, tells no note, and the end is told as a read finds it; one the store
did not answer may have landed, so the holder answers it unsettled and the
node serving the person settles the lease as where no holder answers. Where no
holder carries the hand-back out, the node serving the person ends the lease
itself and the note reaches nobody.

**The note is told to the agent, fenced as the person's words, and kept on no
record but the hold's trace.** The runtime audit records what the person said
they did and whether they left a note, never the note, and the run's record,
and so its reviewer, keeps what they said they did. The detail is
`internal/browser/control`'s, and the route's `internal/api/browserapi`'s.

**Why not a note on the lease's record.** The lease is the coordination
store's, which decides between writers and authenticates none of them, so a
note there is the unsealed instruction channel
[ADR-0067](0067-a-note-to-an-executor-waits-sealed-on-its-record.md) closes for
a note to an executor: words a model reads as a person's, written by anything
that can write the store. And the record carries its four newest ends within
the 10 KiB a lease's meta may carry, which four notes at their bound would pass.

**Why not the note in the audit.** The runtime audit records what a person
did through the engine, never a call's arguments, and holds nothing done in
the browser; a note is a hand-back's argument, one person's words to one
agent, often about the page they acted on. What they said they did, and
whether they left a note, is what its reader needs.

**Why not let the box go before the write.** The agent would be told an end
the store had not written: a write that then failed, or found the hold
revoked or lapsed, would leave it a note and an end that never happened.

## Amendment: a run waits for its browser back on the node's word, and its box is told what the wait told

**A browser seat's run may wait for a person to hand its browser back, and
the node holding the seat answers from the control it follows.** The run's
`wait_for_browser`, offered on a browser seat's executor surface alone, waits
within one call on the control of the job whose bridge made the call, and is
answered with the ends that control saw and no wait has told, or with how the
browser stands at the wait's bound. The answers are `internal/browser/control`'s
(`Job.Wait`), the tool and its bound `internal/agent/builtin`'s.

**An end a wait tells is queued as `told` to the box before the answer, and
the box drops it** rather than refuse the agent's next browser call to tell it
again. A call that reaches the box before the `told`, or a box of an older
build, which skips the kind, tells it once more at that call; so the brief
says such an end is usually not told again, never that it is not.

**Why not the box's word.** The box knows a hold only as its relay hands it
over, and the end's words, a hand-back's note and the trace's report are the
node's; a wait answered from the box would tell less, later, and a box cut
off from its hub would answer a hold it no longer has.

**Why not answer an unread lease as held or not taken.** Either is a claim
the store has not made: not taken tells the agent there is nothing to wait
for while a person may hold its browser, and held names a holder the lease
may no longer have. The agent is told Crewlet cannot tell, and calls again.

**Why not wait longer.** A call the bridge answers still running before its
harness gives it up, as it does Kimi Code's, parks the job, which ends the hold
the call waits on; a call past the bridge's floor raises the seat's call
timeout for every call. A person holding the browser longer is waited for by
the agent calling again, told each time how the browser stands.

## Amendment: a person acts in a seat's browser they hold

**A person's input reaches the box only under their own hold, through the node
holding the seat.** The node serving the person decides the verb at every
batch, first on the run as named, as at a take, refusing a caller who leads
nobody before the run's record is read, then on the seat the record names under
its seal, a refusal there ending the hold `revoked`, and asks the seat's holder
on the signed channel a hand-back crosses ([ADR-0031](0031-every-state-log-record-is-signed.md)'s amendment "a
person's input to a seat's browser is applied once, under its hold"). Every
reader reads a batch whole against this build's lists, refusing one it cannot
by its fault and never by its words. The holder's job takes a batch only for
the owner and epoch its own read of the lease names, counts it against the
job's bucket and the node's, and queues it only on a read made within one
renewal period, once the box holds that epoch, and never for a box whose
helper's check-in names no batch among what it plays, nor before that check-in;
it answers what the box did, or that the box has not answered yet. The box
applies a hold's batches in order, each once, and only while that hold holds, a
select taking one of the values it offered; a batch that waits out its gap for
one missing before it is given up for good, with every number before it still
to come, and the person numbers on past them, so a number names one batch for
good. Its guard types into no field it finds sensitive: a claim of the box's,
as the hold and its check-in's batch are, which a page's own script can outrun
and the agent's shell reaches around. Nothing a person types, pastes or copies
is logged, traced or audited. The detail is `internal/browser/control`'s, the
route's `internal/api/browserapi`'s and the box's
`internal/browser/boxhelper/control`'s.

**Why not an Idempotency-Key.** A batch is named by its job, its hold's epoch
and its number, which the box keeps its record by; a key beside them would be a
second identity that could disagree with the first.

**Why not the buckets on the node serving the person.** A person's batches may
cross several nodes, each seeing only its own; the node holding the seat sees
them all.

**Why not a tally on the hub.** The box's answer to each batch is the account
of what applied; a count the hub kept beside it would be a second source that
could disagree.

**Why not a read of the store per batch.** The person renews the hold once a
renewal period (`coord.BrowserControlRenewEvery`), a write the holder's job
hears and reads the lease at, so its read is never older than that while
renewals arrive; a read per batch, at the batch rate, would ask the store again
what the job was just told. A batch on an older read, a renewal late or
unheard, waits for the job's next read, one for every batch waiting.
