# ADR-0184: Ask Crewlet guides a goal as a plan of typed steps, and every step is the engine's to bind

- **Status:** accepted
- **Authority:** `internal/assistant/plan`
- **Enforced-by:**
  - `internal/assistant/plan.TestAComposedStepIsBoundOrRefused`
  - `internal/assistant/plan.TestARevisionKeepsEveryStepThatHappened`
  - `internal/assistant/plan.TestACopyValueShapedLikeAnAddressIsThePersonsOrBound`
  - `internal/assistant/plan.TestAStepWrittenAfterAReadCarriesItsSource`
  - `internal/assistant/plan.TestAGoalStepsStateIsReadNow`
  - `internal/assistant.TestAChangeStepActsOnlyAsItsApprovedProposal`
  - `internal/assistant/catalog.TestEveryWriteToolNamesItsScreen`
  - `internal/assistant/plan.TestACheckDecidesItsStep`
  - `internal/assistant.TestAPlansCheckReadsAsThePersonAndDecidesItsStep`
  - `internal/assistant.TestAGoalLeftWithoutItsPlanGetsOneRound`
- **Tag-status:** unreleased

## The decision

Ask Crewlet takes a person to a goal that needs two or more changes, or a
change and a step outside Crewlet, as a **plan card**. The model composes the
steps; each is typed, and the engine binds every one against what it holds,
as the person, before any card is drawn:

- a **change** is a write tool the person may propose, its arguments checked
  by the tool's schema and its request built, never sent;
- an **outside** step is a vendor page the engine builds from the company's
  values (ADR-0061), values to copy, and how it will be verified;
- a **crewlet** step is a screen the person may open;
- a **setup** step is an integration's own engine-built plan (ADR-0183);
- a **check** is one of the closed set of read-only checks, bound to the
  company's targets and made as the person;
- a **wait** sets a check aside until a time, through the engine's watches.

A refused plan names every fault at once (ADR-0059). The engine computes each
step's state whenever the card is read: a change from its proposal's state, an
outside or crewlet step from the person saying it is done, a setup from its
setup. A revision is a new card of the same plan that keeps every step that
happened (done, its change prepared) unchanged and in its order, and says what
it added, edited and dropped, and why.

**A step acts only as its proposal.** A change step is prepared only when it
is next, through its own tool, previewed from the object as it is then, and
approved by the person alone (ADR-0051); one already so is marked so and
nothing is proposed. **A model's words are shown as its own.** A value to copy
says whether it is the person's, the company's, or the assistant's; an
address-shaped value must be the person's or a page of the company's; a
credential is never a plan's. A plan composed or revised after the turn read
somebody's words carries that source on the steps it wrote.

**A goal answered as one step is handed back once.** An answer that drew a
vendor page or prepared a change, and still leaves the person to verify it,
wait or take another step with no plan, is asked once, by a fixed matcher in
the same review round as a missing link, to draw the plan or say why it is a
single step; a miss that stays is recorded.

## Why the obvious alternatives are wrong

- **Engine-built plans only, as ADR-0183 decided for setups.** The engine has
  no list of steps for "add an agent that triages issues every morning", and a
  recipe per goal is the special-case list that stops working on the next
  request.
- **Prose plans.** They are gone after the first approval, show no state and
  carry no way to verify.
- **A plan that approves several changes at once.** It breaks ADR-0051's one
  previewed change per approval: a batch approved on its first row is a batch
  nobody read.

## What this does not decide

The kinds of check and how each reads (`internal/check`), and how a wait
sets a check aside on a work item: each is decided where it is built.
