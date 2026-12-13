# ADR-0205: The company's hold is written on the limits record, and every node starts no new turn

- **Status:** accepted
- **Authority:** `docs/guides/operate.md`
- **Enforced-by:**
  - `internal/api.TestOperateHoldIsKeptByAWriteThatLeavesItOut`
  - `internal/agent/inbox.TestAHeldCompanyParksEverySeatsMailUnderTheHold`
  - `internal/engine.TestAHeldCompanyAdmitsNoNewTurnOnAnyNodeAndTheLiftResumes`
  - `internal/engine.TestARunningTurnFinishesWhenTheCompanyIsHeld`
  - `internal/engine.TestLiftingTheHoldLeavesAPersonsPauseInForce`
  - `internal/schedule.TestAFireOnAHeldCompanyIsSkippedHeld`
  - `internal/assistant.TestADecisionOnAHeldCompanyResumesItsTurnWhenTheHoldLifts`
  - `internal/api/assistantapi.TestAQuestionOnAHeldCompanyIsAConflictNamingTheHold`
  - `internal/agent/builtin.TestAHeldCompanyRefusesTheAnswerBeforeItIsWritten`
  - `internal/api/operator.TestAHeldCompanysRefusalIsCompanyHeld`
  - `internal/assistant.TestALiftedHoldKeepsAParkedTurnForItsGrace`
- **Tag-status:** unreleased

## The decision

**Whatever runs the engine holds the whole company by writing `hold` on the
operator limits record, and every node admits no new turn while it is set.**
The hold (`coord.OperatorHold`) is a reason, from the closed set a notice's
kind is drawn from, and when it began, which the engine keeps across writes.
It is written only through `PUT /operate/v1/limits`, at the record's version;
a write that leaves `hold` out keeps it, and `null` lifts it.

Every node watches the record. While the company is held:

- each seat's inbox is held under `inbox.HoldCompany` and its mail waits on the
  broker, in order, as a paused seat's does;
- a recorded answer's resume waits on the hold;
- a schedule's fire is recorded `skipped_held`, never sent, and a run asked
  for now is answered `held`: its own outcome, since no seat was paused and
  nobody in the company can act on it;
- a person's Dashboard Assistant question, and the command palette's answer,
  are refused `409 company_held` before any model call;
- a decision on an assistant turn parked on an approval is recorded, and its
  resume waits on the deciding node for the lift, within the turn's own expiry
  (its proposals'), which no node's expiry backstop shortens while held nor
  for `assistant.HoldLiftGrace` after it sees the lift, since the deciding
  node may hear the lift later.

A tool refused on the hold answers its own class, `company_held`, which the
act route answers `409 company_held`, so a program tells the hold from a
conflict.

A turn already running, its executor's completion and its box end normally.
Lifting the hold releases every inbox and readmits every waiting resume. A
node that has not read the record yet defers deliveries and answers an
assistant question `503 unavailable`, as for a coordination store that did
not answer.

## Why the obvious alternative is wrong

**A drain** is one node's, one way, and ends at a restart: a host stopping new
work for a billing problem needs the whole company held and resumed by one
write. **Pausing every seat** (`coord.SeatPause`) would be a record per seat
the host keeps in step with the chart, and a person's resume would lift it.
**Stopping the boxes** ends work the hold lets finish, and pauses nothing. **A
record of its own** would be a second write kept in step with the limits and
notices it is so often written beside (ADR-0198).

## What this does not decide

What the members are told: the host writes a notice beside the hold
(ADR-0198). Whether a turn waiting on a person's answer is running work: it
waits through the hold, as behind a person's pause, since resuming it spends.
A run parked on `wait_for_run` or on its own calls is running work: the
engine's answer carries it on through the hold, as behind a person's pause.
An assistant decision whose deciding node stops while held is not resumed by
another node: its turn ends at its own expiry.
