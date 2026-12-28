# ADR-3986: Several questions at once are one ask, beside a decision and never inside one

- **Status:** accepted
- **Authority:** `internal/decision`
- **Enforced-by:**
  - `internal/decision.TestSeveralQuestionsAreValidatedField`
  - `internal/decision.TestAnAnswerNamesWhatItsQuestionsOffer`
  - `internal/sandbox.TestSeveralQuestionsAreAHarnesssAlone`
  - `internal/sandbox.TestARunIsToldWhichOfItsQuestionsWereAnswered`
  - `internal/harnessprompt.TestAnAgentsQuestionIsPutAsItAskedIt`
  - `internal/sandbox/executor.TestWhatClaudeCodesAgentAsksIsReadAsMeasured`
  - `internal/agent/builtin.TestAnswerExecutorAnswersEachOfSeveralQuestions`
  - `internal/e2e.TestQuestionsARunsHarnessAsksAreAnsweredTogether`
- **Measured:** Claude Code's own question tool, `AskUserQuestion`, on 2.1.163, 2.1.207, 2.1.250, 2.1.310 and 2.1.358: one to four questions in a call, each of two to four options, one or several of which answer it (`internal/sandbox/executor/testdata/claude/2.1.358/prompts`).
- **Cost-when-tried:** with that tool refused, a run asks with `ask_and_wait`, one question to a park, so an agent with four to ask is parked, answered and resumed four times.
- **Tag-status:** unreleased

## The decision

**The questions a harness's own tool puts at once are one ask of its run, answered
with one send, and ride where a decision would, never in one.** Each has an id, and
options in a decision's shape and under its caps. An answer names its question and the
options chosen, or says it in words, or both. A person may leave a question out, and
the run is told which. One question that takes one option is no list: it is put as the
decision it is, answered with one press.

A decision so stays one choice
([ADR-0023](0023-a-decision-is-a-structured-ask.md),
[ADR-0068](0068-a-run-asks-a-person-in-the-shape-a-decision-is-asked.md)), and nothing
that asks, records or closes one meets a list.

**What such a question recommends is as its harness has it.** Claude Code's agent marks
an option it prefers in the option's own label, or marks none, and has nowhere to say
why. The person is shown the mark. A recommendation with its reason is required of a
question put with the engine's own tools
([ADR-0100](0100-a-question-an-agent-puts-to-a-person-offers-options-and-recommends-one.md)),
which have the fields for both.

## Why the obvious alternatives are wrong

- **Let a decision hold several questions.** One type would do for both. But an ask on
  a work item is closed by one answer that names one option, and its outcome is
  promised to a channel as that one. The tracker's records, their writes and every
  reader of them would take a shape nothing there can ask for.
- **Put them one after another.** Each is then an ordinary question, and a park, an
  answer and a resume of its own. A person who answered the first is asked the second
  once the run has come back, though its agent had them all from the start.
- **Put them as one question, in words.** Nothing new is kept. The options are lost:
  a person types what they could have chosen, and the agent reads prose where it asked
  for a choice.
- **Refuse the tool**, since a run has `ask_and_wait`. The agent then lacks what the
  same agent has at a terminal, and what its harness has taught it to ask with.

## What this does not decide

Whether the engine's own tool asks several: `ask_and_wait` asks one question.
