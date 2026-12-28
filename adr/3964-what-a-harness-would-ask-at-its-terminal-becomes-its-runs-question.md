# ADR-3964: What a harness would ask at its terminal becomes its run's question

- **Status:** accepted
- **Authority:** `internal/harnessprompt`
- **Enforced-by:**
  - `internal/harnessprompt.TestAStepNobodyAllowedIsPutToAPerson`
  - `internal/harnessprompt.TestNothingGoesThroughOnAFault`
  - `internal/harnessprompt.TestWhatTheEngineDecidesIsNotAskedTwice`
  - `internal/sandbox.TestPendingStoreContract`
  - `internal/sandbox.TestAStepIsNamedByItsToolAndInput`
  - `internal/sandbox/executor.TestWhatClaudeCodeAsksIsReadAsMeasured`
  - `internal/sandbox/executor.TestAClaudeStepIsWhatItDoes`
  - `internal/engine.TestOnlyAHarnessThatHandsItsPromptsOverIsWiredTo`
  - `internal/engine.TestWhatAPersonHasToAllowIsPutToPeopleAlone`
  - `internal/sandbox.TestNoAgentAllowsAStepInTheConversation`
  - `internal/e2e.TestAStepAHarnessAsksAboutIsTakenOnceAPersonAllowsIt`
- **Measured:** Claude Code 2.1.163, 2.1.207, 2.1.250, 2.1.310 and 2.1.358 under `-p` with `--permission-mode bypassPermissions` hand the tool `--permission-prompt-tool` names each step under a `permissions.ask` rule, a deletion of the home directory and a plan. A refusal with a message reaches the agent whole and the run ends as a success; resumed with the answer, the same call is handed over again and runs once allowed (`internal/sandbox/executor/testdata/claude/2.1.358/prompts`).
- **Cost-when-tried:** without the tool, each was refused as a step nobody is there to approve, and Claude Code offered its agent no plan mode: in a repository whose settings ask before a publish, an agent could neither publish nor have anybody asked.
- **Tag-status:** unreleased

## The decision

**What a run's harness would ask the person at its terminal is answered at once
from the run's record: yes where a person has allowed it, and otherwise no, with
the question put to a person as the run's own**
([ADR-0068](0068-a-run-asks-a-person-in-the-shape-a-decision-is-asked.md)). The
harness hands its prompt to a tool of the bridge's (`permission_prompt`) and
`internal/harnessprompt` answers it. The run parks on the question, which is
announced, shown and answered like any other, and the answer records what it
leaves the run on its row (`PendingRun.AllowedSteps`): a step once, or each time
until the turn ends. The agent makes its call again, its harness asks again, and
this time is told yes. **A step and a plan are put to people alone, and no agent's
answer allows one**, the agent that asked for the work included.

**The harness takes the step, never the engine, and only the step a person
read**: its tool and its whole input (`sandbox.StepID`). A call the engine
decides itself, a tool of its own or one at Needs approval
([ADR-0077](0077-a-tool-call-that-needs-approval-parks-its-run-in-the-shape-a-runs-ask-does.md)),
is let through unasked, so no call is put to people twice. A harness that can
hand its prompts over says so through `sandbox.Prompter`; any other asks nobody.
Nor does one in a turn that asks nobody, work an email started: named no tool,
it refuses each step itself and offers no plan mode, which an agent leaves only
on a person's yes.

## Why the obvious alternatives are wrong

- **Hold the harness's call open until the person answers.** It is the least
  code, and MCP lets a call wait. But an answer can take a day, and the box, its
  harness and its bridge session would be held for it, and lost with the question
  at any restart.
- **Have the engine take the approved step**, as it makes a held tool call. A
  step is a command in the box, with the files, credentials and processes there.
  Only the harness in it can take it.
- **Allow what looks like the step**, by a pattern or its first words, so that an
  agent's small change passes. The person read one command, and that is what they
  allowed. What an agent words afresh each time (a shell command's description,
  timeout and running in the background) is left out by name.
- **Take only a pressed option for a yes.** People answer in words, in chat too,
  and a run told "yes, go ahead" would put the same question again. Words leave
  the step once, and the agent, which reads them as it reads any answer, takes it
  only where they allow it.

## What this does not decide

Which steps ask: that is the harness's and the settings it reads, a home's or a
repository's the seat trusts. A run stays fully permissioned
([ADR-0066](0066-every-executor-is-its-coding-clis-own-run.md)) unless its entry
has its steps reviewed first
([ADR-4048](4048-a-harness-that-reviews-its-agents-steps-is-told-whose-words-count.md)).
How an agent's own questions, asked with its harness's tool, reach a person is
[ADR-3986](3986-several-questions-at-once-are-one-ask-beside-a-decision.md)'s.
