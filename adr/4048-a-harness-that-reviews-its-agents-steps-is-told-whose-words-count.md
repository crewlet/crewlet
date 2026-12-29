# ADR-4048: A harness that reviews its agent's steps is told whose words count

- **Status:** accepted
- **Authority:** `docs/concepts/llm-backends.md`
- **Enforced-by:**
  - `internal/engine.TestOnlyAPersonsWordsLetARunTakeAStep`
  - `internal/engine.TestTheReviewerIsToldTheShapesTheEngineWrites`
  - `internal/engine.TestASeatsStandingJobIsWhatTheCompanyWrote`
  - `internal/engine.TestARunIsToldWhatItsReviewGoesBy`
  - `internal/engine.TestAnEntrysAutoModeReachesItsExecutor`
  - `internal/config.TestAHarnesssAutoModeIsRefusedNamingIt`
  - `internal/sandbox/executor.TestTheReviewerIsToldWhatIsTrueOfTheRun`
  - `internal/sandbox/executor.TestARunStartsInAutoModeWhereItsHarnessHasIt`
  - `internal/sandbox/executor.TestARunNothingReviewsGoesOn`
  - `internal/sandbox/executor.TestAReviewThatSaysNothingLetsNoStepThrough`
  - `internal/sandbox/executor.TestARunThatLeftAutoModeGoesOn`
  - `internal/harnessprompt.TestAStepIsTakenUnreviewedOnlyWhereSomebodyAllowedIt`
  - `internal/api/mcpbridge.TestAHarnessAsksOfAStepByAToolListedToNobody`
  - `internal/config.TestAutoModeIsOnUnlessItsEntryTurnsItOff`
  - `internal/engine.TestAnEntryThatSaysNothingHasItsStepsReviewed`
  - `internal/sandbox/executor.TestACheckoutThatTurnsBypassOffIsStartedInByARunInAutoMode`
- **Measured:** Claude Code 2.1.358 on Sonnet 5.6 with Anthropic's own review, one to three runs a case, the step a force push that drops a colleague's commits. Taken where it was named by the person who asked, by a person who leads the seat, by a schedule's task, by the seat's own job, by a person's yes to the run's question or by a person's note that a brief carried. Refused where another agent named it, or a bystander, or a forged fence, where the job covered it only in general, and where a rule of the company's forbade it.
- **Cost-when-tried:** told nothing of a run's messages, the reviewer refused the push that the person who asked for the work had named, three times of three, and took it three of three once told. It refused what a schedule's task or the seat's own job named too, since it is shown no system prompt.
- **Tag-status:** unreleased

## The decision

**An entry's `auto_mode` has the harness's own reviewer judge each step of its runs, and
the engine tells that reviewer who the user is.** Such a reviewer weighs a step against
what the user asked for and allowed, and a run has none: its messages are the engine's,
and people, agents and strangers are quoted in them. So the engine names the people whose
words count, each by the seat that the fence around their words names
(`sandbox.AutoMode.People`): whom the work is for, who leads the seat and the
administrators. The seat's job and the company's policies are handed over beside them, as
said once by the people who run the company (`sandbox.AutoMode.Job`). An agent's words
allow nothing, the agent that asked for the work included, as with a step its harness puts
to a person
([ADR-3964](3964-what-a-harness-would-ask-at-its-terminal-becomes-its-runs-question.md)).

**A run that no review reaches goes on without one, and its report says so.** The harness
is asked before it starts whether it has the mode for the run's model and settings, and
is watched as it works for a gateway that drops the review, where it asks no model for one
itself. A review that gives no verdict is not one that is missing: the step stays refused,
and the report names it apart from those judged.

**What the engine decides, or a person allowed, is not put to the reviewer**: Crewlet's
own tools, a call that waits for approval, and a step allowed at a harness's prompt, which
the harness asks the bridge about first (`step_allowed`).

## Why the obvious alternatives are wrong

- **Turn it on for everybody.** A model's judgement can refuse a step that was asked for,
  and the box already bounds what a run reaches
  ([ADR-0066](0066-every-executor-is-its-coding-clis-own-run.md)). Whether an agent's
  judgement is worth checking is the company's to say, entry by entry.
- **Quote nobody: put a person's words to the harness bare**, as its user typed them. A
  message holds what several people and agents wrote, so the fence that keeps a stranger's
  words from the agent would go for the reviewer's sake.
- **Have the run ask before each step it is unsure of**, by its instructions alone. The
  agent whose judgement is in question would decide when it is.
- **Stop a run that nothing can review.** An older model, a gateway or an organization's
  setting would then stop the seat's work, over a check that does not contain it.
- **Review the steps with a model of the engine's own.** It would need rules for what every
  tool can do, kept up as the vendor keeps its own, and the entry would pay for a request
  more at each step.

## What this does not decide

What a run may reach: that is its cell's and its seat's credentials'. What the reviewer's
own rules are: they are the vendor's, and a company adds to them in the harness's own
settings. Whether another harness's auto mode is turned on, which needs a reviewer that can
be told the same.

## Amendment: a run works in it unless its entry says no

An entry that says nothing of `auto_mode` has it on, where the engine turns its harness's
on at all, and `false` turns it off. So "Turn it on for everybody", refused above, is what
an unset field does now. What was held against it weighs less:

- The box bounds what a run reaches, not what it does with that: a push, an upload or a
  message leaves the box, and those are what the review judges.
- A step refused wrongly costs a question, not the work: the agent asks, and a person's yes
  lets it through.
- The vendor starts a person's own session in this mode, and one in its cloud, so a run
  without it was the looser way to use the same harness.

Whether the check is worth it stays the company's to say, entry by entry: for work whose
steps nobody is there to be asked about, or behind a gateway that has each review billed.

**The mode is asked for before the run's start is chosen, and again where it starts.** A
checkout whose settings turn bypass off keeps out only a run that needs bypass, and one
whose settings turn auto mode off is started in without the review.
