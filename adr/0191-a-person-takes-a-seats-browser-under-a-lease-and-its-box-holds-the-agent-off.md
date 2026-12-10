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
  - `internal/browser/control.TestEveryEndQueuesTheEnginesWordsOnce`
  - `internal/browser/control.TestAnEndReadOnlyAfterItsLeaseTurnedUnreadIsStillQueued`
  - `internal/browser/boxhelper/live.TestTheRelayHandsAHoldOverBeforeItsCommandsAndItsEndAfter`
  - `internal/browser/boxhelper/live.TestTheRelayMovesItsCursorOnlyOnceItHandedTheCommandsOver`
  - `internal/browser/boxhelper/control.TestTheFirstCallAfterAnUntoldEndIsRefusedOnceWithEveryEnd`
  - `internal/browser/control.TestTheViewSaysHeldOnlyForThisJobsLiveEpochWithItsRelayHeard`
  - `internal/browser/screen.TestAHubWhoseBoxPlaysNoHoldOffersNoControl`
  - `internal/api/browserapi.TestOnlyAPersonSignedInThroughTheirOwnBrowserTakesABrowser`
  - `internal/api/browserapi.TestControlIsDecidedOnTheRunsSealedAnchor`
  - `internal/api/browserapi.TestEveryRenewalDecidesTheVerbAgainAndARefusalRevokes`
  - `internal/authz.TestControllingABrowserIsDecidedForExactlyWhoMaySteerTheSeat`
  - `internal/browser/control.TestAHoldIsOnTheRecordFromItsTakeUntilItsEnd`
  - `internal/browser/control.TestAnEndNoJobReadLiveIsOnTheRecordOnceTheNextJobReadsIt`
  - `internal/agent/runner.TestACollectedRoundCarriesItsBrowserHoldsToItsReview`
  - `internal/e2e.TestAPersonTakesASeatsBrowserFromItsAgentInAContainer`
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
the box first saying it holds, so a seat move or a recovery counts afresh.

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
