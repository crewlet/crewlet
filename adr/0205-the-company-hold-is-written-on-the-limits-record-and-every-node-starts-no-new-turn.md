# ADR-0205: The company's hold is written on the limits record, and every node starts no new turn

- **Status:** accepted
- **Authority:** `docs/guides/operate.md`
- **Enforced-by:**
  - `internal/api.TestOperateHoldIsKeptByAWriteThatLeavesItOut`
  - `internal/agent/inbox.TestAHeldCompanyParksEverySeatsMailUnderTheHold`
  - `internal/engine.TestAHeldCompanyAdmitsNoNewTurnOnAnyNodeAndTheLiftResumes`
  - `internal/engine.TestARunningTurnFinishesWhenTheCompanyIsHeld`
  - `internal/engine.TestAHeldCompanyRefusesAPersonsAssistantTurn`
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
- a schedule's fire is recorded `skipped_paused`, never sent;
- a person's Dashboard Assistant question is refused `409 company_held`.

A turn already running, its executor's completion and its box end normally.
Lifting the hold releases every inbox and readmits every waiting resume. A
node that has not read the record yet defers deliveries and refuses
assistant turns as unavailable, as it does before it has read the pauses.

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
