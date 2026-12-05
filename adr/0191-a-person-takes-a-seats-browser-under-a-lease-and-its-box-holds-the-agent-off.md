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

## What this does not decide

Who may take a seat's browser and the routes a person takes, renews, lets go
and hands it back on; the box's arming, lapse and refusals in detail, which
its helper decides; the lease class itself, which is coord's; and how a box's
screen reaches the seat's holder, which is
[ADR-0182](0182-a-seats-browser-screen-leaves-its-box-only-for-its-seats-holder.md)'s.
