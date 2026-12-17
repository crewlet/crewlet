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
  - `internal/schedule.TestAOneShotFollowUpFiresOnceIntoItsSeatsInbox`
  - `internal/schedule.TestAFollowUpsFireIsSentAtMostOnceAcrossTwoDuties`
  - `internal/schedule.TestARecurrenceMissedForDaysFiresItsLatestTickOnce`
  - `internal/schedule.TestAFollowUpOnAPausedSeatOrAHeldCompanyIsRecordedAndNotSent`
  - `internal/schedule.TestAFollowUpWhoseMailboxIsNotConfirmedStaysDue`
  - `internal/engine.TestAFollowUpsRecordsWaitForEveryReader`
  - `internal/engine.TestAFollowUpsTurnWorksForItsCarrierWhateverItsWordsSay`
  - `internal/engine.TestFiresOfOneFollowUpMergeAndOfTwoDoNot`
  - `internal/engine.TestACompanyWithAnAgentSeatArmsTheLoopForItsFollowUps`
  - `internal/events/types.TestAFollowUpsTaskIsFencedAsTheSeatsOwnEarlierWords`
  - `internal/notify.TestAFollowUpContinuesItsTurnsConversationOrKeysOneOfItsOwn`
  - `internal/agent/builtin.TestAPersonCancelsAFollowUpAsTheSeatsLeadOrAnAdmin`
  - `internal/api/queries.TestASeatsFollowUpsAreItsTrail`
  - `internal/authz.TestASeatCancelsItsOwnFollowUpAndNoOtherSeats`
  - `internal/authz.TestAnOwnSeatRowIsARelationOnAnOwner`
  - `internal/agent/builtin.TestASeatSchedulesAFollowUpOfItsOwnSeatAlone`
  - `internal/agent/builtin.TestAFollowUpWorksForTheSchedulingTurnsCeiling`
  - `internal/agent/builtin.TestEveryFaultOfAFollowUpComesBackAtOnce`
  - `internal/agent/builtin.TestASeatCancelsItsOwnFollowUpAndNoOtherSeats`
  - `internal/agent/builtin.TestEveryUntrustedReadIsFenced`
- **Tag-status:** unreleased

## The decision

**A follow-up an agent seat schedules for itself is kept on the executor log
and fired by the scheduler's own tick, as one more schedule.** Each pending
follow-up is a row on the seat's subject (`executordomain.Writer.SetFollowUp`,
`CancelFollowUp`, `FollowUpFired`), its cap decided in the one snapshot the
seat's records share. The tick reads the due ones a page at a time and sends
each through the dispatcher a declared schedule's fire takes (ADR-0008): the
same claim before the publish (at most once across duties), the same paused,
held and mailbox checks, a turn under `org.DefaultScheduleTimeout`. Only after
the publish is the fire recorded: a one-shot goes, a recurrence moves to the
next fire its writer computed, and a recurrence missed for days fires its
latest tick once. Every record is written only once every node the log counts
reads it (`statelog.Readers`).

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
for whom (ADR-0040), so a task naming apps or an override widens nothing. The
fire continues the scheduling turn's conversation, or keys one of its own,
which ADR-0113, ADR-0120 and ADR-0169 treat as a schedule's.

The seat schedules, lists and cancels its own through its tools
(`schedule_followup`, `list_followups`, `cancel_followup`), the seat always the
turn's (ADR-0113). A person cancels one with the same `cancel_followup` (the
seat's lead or an admin, ADR-0024); the seat cancels its own and no other
seat's, even one it leads (`authz`'s own-seat arm). A seat's removal takes its
follow-ups.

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
