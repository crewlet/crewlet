# ADR-0212: An agent's follow-up is a schedule the engine keeps

- **Status:** accepted
- **Authority:** `internal/executordomain`
- **Enforced-by:**
  - `internal/executordomain.TestTheFollowUpBoundsAreTheOnesTheirReasonsName`
  - `internal/executordomain.TestASeatsPendingFollowUpsStayAtTheCapAcrossNodes`
  - `internal/executordomain.TestEveryRefusalOfAFollowUpIsSaidAtOnce`
  - `internal/executordomain.TestARecurrenceFiresNoCloserThanAFiresCapAndNothingLiesPastTheHorizon`
  - `internal/executordomain.TestAOneShotFiresOnceAndIsThenDone`
  - `internal/executordomain.TestEveryDueFollowUpIsReadAPageAtATime`
  - `internal/executordomain.TestASeatCancelsItsOwnFollowUpsAndAPersonCancelsAny`
  - `internal/executordomain.TestARemovedSeatsFollowUpsGoWithIt`
  - `internal/executordomain.TestAFollowUpsTaskIsKeptRedacted`
  - `internal/executordomain.TestTheRequesterRidesOnTheFollowUpsRow`
  - `internal/executordomain.TestTheWorkItemAndTheOrderRideOnTheFollowUpsRow`
  - `internal/executordomain.TestAFollowUpAlwaysNamesWhomItWorksFor`
  - `internal/executordomain.TestAFollowUpRecordThatNamesNobodyItWorksForWritesNothing`
  - `internal/schedule.TestAOneShotFollowUpFiresOnceIntoItsSeatsInbox`
  - `internal/schedule.TestEverySendOfAFollowUpsFireCarriesOneEventID`
  - `internal/schedule.TestARecurrenceMissedForDaysFiresItsLatestTickOnce`
  - `internal/schedule.TestAFollowUpOnAPausedSeatOrAHeldCompanyStaysDueAndFiresOnceAfter`
  - `internal/schedule.TestARecurrenceDueDuringAPauseFiresOnlyItsLatestTickAfter`
  - `internal/schedule.TestAFollowUpWhosePublishFailedIsSentOnceOnTheNextTick`
  - `internal/schedule.TestAFollowUpClaimedByALostNodeIsSentOnce`
  - `internal/schedule.TestAFollowUpThatNamesNobodyItWorksForIsNeverSent`
  - `internal/schedule.TestAFollowUpWhoseMailboxIsNotConfirmedStaysDue`
  - `internal/engine.TestAFollowUpsRecordsWaitForEveryReader`
  - `internal/engine.TestAFollowUpsWorkItemAndOrderWaitForEveryReader`
  - `internal/engine.TestAFollowUpsTurnWorksForItsCarrierWhateverItsWordsSay`
  - `internal/engine.TestOnlyAFollowUpsFireReadsNobodyAsTheSeatsOwnWork`
  - `internal/engine.TestAFollowUpsFireWorksWithinItsSchedulingTurnsCeiling`
  - `internal/engine.TestAFollowUpsFireSentAgainIsDroppedOnceItsFirstWasWorked`
  - `internal/engine.TestFiresOfOneFollowUpMergeAndOfTwoDoNot`
  - `internal/engine.TestACompanyWithAnAgentSeatArmsTheLoopForItsFollowUps`
  - `internal/events/types.TestAFollowUpsTaskIsFencedAsTheSeatsOwnEarlierWords`
  - `internal/notify.TestAFollowUpContinuesItsTurnsConversationOrKeysOneOfItsOwn`
  - `internal/agent/builtin.TestAPersonCancelsAFollowUpAsTheSeatsLeadAnAdminOrWhomItWorksFor`
  - `internal/agent/builtin.TestAPersonsCancelReadsWhomItWorksForOnlyWhereRefused`
  - `internal/agent/builtin.TestAPinnedRequesterNeverHoldsMoreThanTheTurnThatPinnedIt`
  - `internal/api/queries.TestASeatsFollowUpsAreItsTrail`
  - `internal/authz.TestASeatCancelsItsOwnFollowUpAndNoOtherSeats`
  - `internal/authz.TestAnOwnSeatRowIsARelationOnAnOwner`
  - `internal/agent/builtin.TestASeatSchedulesAFollowUpOfItsOwnSeatAlone`
  - `internal/agent/builtin.TestAFollowUpWorksForTheSchedulingTurnsCeiling`
  - `internal/agent/builtin.TestAFollowUpIsOnTheSchedulingTurnsWorkItem`
  - `internal/agent/builtin.TestAFollowUpTakesTheOrderOfItsSchedulingTurnAlong`
  - `internal/agent/builtin.TestEveryFaultOfAFollowUpComesBackAtOnce`
  - `internal/agent/builtin.TestASeatCancelsItsOwnFollowUpAndNoOtherSeats`
  - `internal/agent/builtin.TestEveryUntrustedReadIsFenced`
  - `internal/executordomain.TestAPersonsFollowUpsAreThoseWorkingForTheirSeat`
  - `internal/api/queries.TestAPersonReadsTheFollowUpsWorkingForThemInOneRead`
- **Tag-status:** unreleased

## The decision

**A follow-up an agent seat schedules for itself is kept on the executor log
and fired by the scheduler's own tick, as one more schedule.** Each pending
follow-up is a row on the seat's subject (`executordomain.Writer.SetFollowUp`,
`CancelFollowUp`, `FollowUpFired`), its cap decided in the one snapshot the
seat's records share. The tick reads the due ones a page at a time and sends
each through the dispatcher a declared schedule's fire takes (ADR-0008): the
same claim before the publish, the same mailbox check, a turn under
`org.DefaultScheduleTimeout`. Only after the publish is the fire recorded: a
one-shot goes, a recurrence moves to the next fire its writer computed, and a
recurrence missed for days fires its latest tick once. Every record is written
only once every node the log counts reads it (`statelog.Readers`).

**A fire is sent until it is confirmed, and its turn runs once.** Only a
confirmed publish ends a fire; until then it stays due. A paused seat or a held
company leaves it due without spending a claim (a recurrence then fires its
latest tick once), and a failed publish, or a claim whose node was lost before
sending, is sent again by a later tick. Every send of one fire carries one
event id, derived from its fire's key (`schedule.FollowUpEventID`), and the
completion ledger keys a delivery on that id, so the seat drops a send whose
twin it already worked; a send that arrives while that turn's run holds the
conversation waits for it and is then dropped (ADR-0169). The broker's
duplicate window does not dedupe a mailbox, so the ledger, the fleet's and
durable, is the guard.

**Its bounds, each with its reason:** at most `MaxPendingFollowUps` (10)
pending per seat, so a looping model cannot fill the tick; nothing past
`MaxFollowUpHorizon` (`worklet.MaxDeferral`, 90 days), where later work belongs
on a work item; no two fires of a recurrence closer than `MinFollowUpInterval`
(`org.DefaultScheduleTimeout`), checked over its whole life, so a fire never
overlaps the last one's cap. Every fault is said at once (ADR-0059).

**Its turn works for whom the scheduling turn worked for, and nothing more.**
The set port composes `WorkingFor` from that turn's bound ceiling (ADR-0109),
never from the seat's arguments; the fire carries it, and the woken turn's
ceiling is recomposed from it alone. The task is the seat's own earlier words,
redacted where kept and fenced where handed back, with when, in which turn and
for whom (ADR-0040), so a task naming apps or an override widens nothing.
A follow-up always names whom it works for: a seat requester, a credential, a
stranger, or `nobody` where that turn worked for nobody but its seat, a kind
read so only off a follow-up's fire. A seat requester carries every grant that
turn held for them, expanded, and the woken turn keeps only those of the
requester's grants now: the person stays current, their apps never exceed the
scheduling turn's, and an empty set keeps none. The writer, the applier and
the fire each refuse a follow-up that names nobody, or a seat without its
grants. The fire continues the scheduling turn's conversation, or keys one of
its own, which ADR-0113, ADR-0120 and ADR-0169 treat as a schedule's.

**Its turn is on the work item the scheduling turn was on** (ADR-0022), or on
none where that turn was on none: the set port takes the item from that turn's
own charge, never from the seat's arguments, and the fire names it. While a node
the log counts does not read the item, a follow-up is set naming none rather than
refused, so a rolling upgrade costs its fires their charge and never costs the
seat the follow-up.

**It takes along who asked for the scheduling turn's work, in their own words,**
and what the seat had said to them before, both as the engine has them. The task
is the seat's own words, so whatever goes by an order, as the check of an email
does (ADR-3915), can't go by it. While a node the log counts does not read the
order, a follow-up is set without one, and its turn says that nobody knows what
had been asked.

The seat schedules, lists and cancels its own through its tools
(`schedule_followup`, `list_followups`, `cancel_followup`), the seat always the
turn's (ADR-0113). A person reads a seat's as its trail and cancels one with
the same `cancel_followup` (the seat's lead or an admin, ADR-0024); the person
a follow-up works for reads and cancels that one, named on the decision beside
the leads, and reads every seat's working for them in one read, found by the
seat its row names. The seat cancels its own and no other seat's, even one it leads or
one that works for it (`authz`'s own-seat arm). A seat's removal takes its
follow-ups.

**Its limits.** A fire runs more than once only where the ledger cannot say:
a coordination-store read that fails (the ledger fails open), or a fire whose
record keeps failing past `coord.LedgerRetention` (7 days). An older node that
joins after follow-up rows exist ignores `TaskAssigned.FollowUp`, a rollback
the wait on the log's readers does not cover.

## Why the obvious alternative is wrong

- **A domain of its own** would add a fifteenth state log, with its own stream,
  checkpoint, gates and every per-domain list (ADR-0073's executor log already
  keys on the seat), for ten rows a seat.
- **The coordination store**: a pending follow-up must outlive the store's TTLs
  and be read by every data node's tick; a KV value that expires or is lost on
  a store restart drops a promise the seat already made.
- **The node's own database**: the scheduler duty moves between nodes, and a
  follow-up held where it was set would fire nowhere once the duty left.
- **A second scheduler loop** would have to repeat the claim, the checks and the
  cap a schedule's fire already passes, and the two would drift (ADR-0008).

## What this does not decide

- The tools' arguments and the dashboard's view, which
  `docs/guides/tools-and-mcp.md` and `docs/concepts/scheduling.md` describe.
- Spend: a fired turn is charged as any turn is (ADR-0019); the cap bounds how
  many there can be, not what each costs.
- A follow-up across a seat's handle change: a handle is the seat's identity,
  and a seat removed takes its follow-ups.
