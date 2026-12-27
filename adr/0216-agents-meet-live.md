# ADR-0216: Agents meet live, and nothing else carries words between them

- **Status:** accepted
- **Authority:** `internal/meet`
- **Enforced-by:**
  - `internal/meet.TestACallOpensTheMeetWithItsCallerInItAndOneRowSayingSo`
  - `internal/meet.TestTheBudgetCountsOnlyTheParticipantsMessages`
  - `internal/engine.TestACallStartsNothingWhereANeededSeatCannotJoin`
  - `internal/engine.TestACallPastTheDepthCapAsksNoHolder`
  - `internal/engine.TestAnIdleMeetOutlastsTheSilenceOfAMessageStillOnItsWay`
  - `internal/agent/builtin.TestACallSomeNeededSeatCannotJoinStartsNothingAndNamesEverySeat`
  - `internal/agent/builtin.TestAMeetsWordsReachAModelFencedAsTheirWritersWords`
  - `internal/meet.TestAMeetClosesOnceEverybodyInItIsDone`
  - `internal/meet.TestAMeetNeverClosesOnWordsItsWriterHasNotWeighed`
  - `internal/meet.TestAnybodyClosesAMeetWithoutThoseNotDone`
  - `internal/engine.TestARunIsToldWhatEachOfTheOthersInItsMeetIsDoing`
- **Cost-when-tried:** an agent's question to a colleague was a channel of one ask and one answer: the asking turn ended when it asked, the answer woke a new turn with its own launch and review, and a reply to the answer was a second channel. A run's message to another run of its seat was two each way. Neither could hold an exchange.
- **Tag-status:** unreleased

## The decision

**Agents talk to each other only in a meet** ([Meets](../docs/concepts/meets.md)): one record in the coordination store, called by an executor's run with `call_meet`, whose members' runs speak, listen and end it in their own sessions. A message is a durable wake on the recipient seat's inbox, read by the member's run at its next step, as a wait's result or as a parked run's next prompt; a call starts a run where the seat has none on the work. Everything else between agents is written on the work, where people read it.

**There is no other agent-to-agent path**: no ask and answer channel, no message from one run to another, no engine reply kind for a colleague. A meet carries at most sixteen messages from its members, starts only when every needed seat can join, and is charged on the delegation depth cap as a call; the chart's `meet.call` row decides whom a seat may call. A meet quiet for an hour closes, and a closed meet's record is kept seven days (`meet.IdleClose`, `meet.Retention`).

**A meet ends together.** A member that thinks it is settled puts its outcome, and is done by that; each of the others says whether it is done too, or what is missing. The engine closes the meet once everyone still in it is done with that one outcome. A member whose run ended is waited for no longer, whoever waits is told what each of the others is doing, and any member may close the meet without those not done, whom the record names.

## Why the obvious alternatives are wrong

**Keep the ask beside the meet.** Two ways to reach a colleague split every rule in two: whom a seat may reach, what a message carries of its requester, how it is fenced, what wakes a turn and what it is charged to. The ask's one-shot shape is a meet with one message and its answer.

**Let one member close it.** No member sees what another's run is still at, so the one that closes goes by silence: the meet ends over an answer still being worked out, and what the others say of its outcome afterwards reopens nothing.

**Let the engine judge from the transcripts.** That is a model reading every member's session at every step, and a session shows what a run did, not what it still means to say. The run knows, and asking it costs one message.

**End it at a deadline.** One short enough to free those who wait cuts off a member at work, and one long enough not to is the wait it was to save.

**Let a run message another run directly.** A run's words to another run on the same work are a meet of two; a second path would need its own seal, bounds and reach, which the meet already holds.
