# ADR-2950: A harness owns its model's context window

- **Status:** accepted
- **Authority:** `internal/sandbox/executor`
- **Enforced-by:**
  - `internal/sandbox/executor.TestAClaudeRunCompactsWhereItsHarnessSays`
  - `internal/sandbox/executor.TestEverySettingsFileHasAPinnedCopyHoldingTheRunsSwitches`
  - `internal/sandbox/executor.TestAClaudeCodePointIsTheBoxsOwnWord`
  - `internal/sandbox/executor.TestTheClaudeCodePointIsAskedAsTheRunStarts`
  - `internal/sandbox/executor.TestACodexRunCompactsWhereItsHarnessSays`
  - `internal/sandbox/executor.TestACodexPointIsTheBoxsOwnWord`
  - `internal/sandbox/executor.TestTheCodexPointIsAskedAsTheRunStarts`
  - `internal/sandbox/executor.TestACodexCountIsAnchoredOnItsNewestTurnsHash`
  - `internal/sandbox/executor.TestAHarnessThatNeverSaysWhereItCompactsEndsInTheBox`
  - `internal/sandbox.TestAnUnheldTellingIsJudgedInItsBox`
  - `internal/sandbox.TestACollectedRecordStatesTheWindowItsHarnessReported`
  - `internal/engine.TestNoSessionIsRefusedForAWindowItsHarnessKeeps`
  - `internal/sandbox.TestAResumeHearsThatAContinuedSessionNoLongerFitsItsModel`
  - `internal/engine.TestARunWhoseContinuedSessionNoLongerFitsIsRelaunchedFreshOnce`
  - `internal/sandbox/executor.TestACodexCountHoldsWhatItsFigureLeavesOut`
  - `internal/sandbox/executor.TestACodexCountIsNoBoundWhereItsTailHoldsAMedium`
  - `internal/sandbox/executor.TestACodexRunWhoseSessionNoLongerFitsItsModelSaysSo`
  - `internal/sandbox/executor.TestAQwenRunCompactsWhereItsHarnessSays`
  - `internal/sandbox/executor.TestAQwenPointIsTheBoxsOwnWord`
  - `internal/sandbox/executor.TestAQwenPointIsMarkedWhereABoxSettingMovesIt`
  - `internal/sandbox/executor.TestTheQwenPointIsAskedAsTheRunStarts`
  - `internal/sandbox/executor.TestEveryQwenRunIsOnItsEntrysModel`
  - `internal/providers/llm/harness.TestQwenCodeIsConfiguredByTheCallAlone`
  - `internal/sandbox/executor.TestAPointIsTheOneTheRunStartsWith`
  - `internal/sandbox/executor.TestASessionsOwnModelIsAskedForWhereTheLaunchNamesNone`
  - `internal/sandbox/executor.TestAClaudeCodeCountNamesTheModelItsReplyIsOf`
- **Measured:** against a stand-in for the vendor's API, Claude Code 2.1.330 and 2.1.354 compact `claude-opus-5-6` at 967,000 tokens with nothing pinned and at 167,000 pinned to 200,000, and hold a model they do not recognise to 1,000,000 tokens, where 2.1.310 and 2.1.322 assume 200,000; a pin of 1,000,000 leaves Haiku 4.5 at its own 200,000. Asked in its box where it compacts, each of the four answers in 0.28 to 0.6 s with no message sent to a model and no session written. A session of about 567,000 tokens continued on Haiku 4.5, the model that wrote it unavailable, ends in about half a second with `prompt_too_long` and no usage; one of 208,000 compacts and goes on by itself. Since 2.1.334 Claude Code goes by 400,000 tokens of most current 1,000,000-token models: always where its telemetry is off, and on Anthropic's service by account (on for the one tried). 2.1.354 and 2.1.358 then compact a session of 380,000 tokens as it is taken up, where 2.1.358 sends one of 410,000 whole, and state 367,000 only from a session's first message on. Asked before that with telemetry off, both state 967,000 with the smaller window ahead (`autoWindowAhead`), as each release from 2.1.339 on does and 2.1.334 to 2.1.337 do not; on that account, with telemetry on, 2.1.358's first answer lacks it and one a tenth of a second later has it. Codex 0.171.0 and 0.179.0 compact at nine tenths of the window their own catalogue gives the run's model, and of 272,000 tokens for one it lacks; each states its configuration and its catalogue in 0.1 to 0.35 s, no model asked. Continued on a model of another compaction hash, each first summarises the session on the model of its last turn, whatever its size; on an OpenAI sign-in 0.171.0 falls back to the run's own model where that one fails. Before a turn 0.171.0 counts a session at the total it last recorded, the items after its model's newest and the reasoning that total leaves out: 42 sessions counted by the engine and continued by the real Codex, none told whole that then compacted. A session its provider refuses for its size it does not compact: each launch ends with the kind `context_window_exceeded`. Qwen Code 0.28.4, 0.30.9 and 0.31.0, asked over ACP with no message sent, state the threshold their run states, in 2.2 to 4.8 s; 0.28.4 sent whole a session counted 1,000 tokens under it and compressed first one counted 500 over it, on a key and on its subscription sign-in.
- **Cost-when-tried:** the engine kept a table of Claude models' windows and pinned every run to it, and to 200,000 tokens for a model it did not hold. A 1,000,000-token model released after the build then ran on a fifth of its window, and no session of its past 180,000 tokens was continued (crewlet/crewlet#2946). The flat pin of 100,000 before the table starved runs until their harness stopped them as thrashing (crewlet/crewlet#713). Qwen Code ran with its catalogue switched off, which drops the list of models its release ships as well, and was judged by a copy of what is left, the sizes it reads off a model's name: a 1,000,000-token model ran in 200,000 tokens, and a model or a window the box set, and every run on the subscription sign-in, was told of a summary it never got.
- **Tag-status:** unreleased

## The decision

**The engine keeps no fact about a model's context window, and moves nothing that depends on one.** How large a model's window is, where a run compacts in it, and what becomes of a session too large for it belong to the harness, which the vendor releases with its models. So a run starts with nothing pinned, and a setting a person gives the harness for it holds as in a session of theirs.

**What the engine needs to know, it asks the harness in the box the run gets**: where it compacts, on the launch's model and under the run's own environment and settings, before the run starts. Where the harness may go by either of two windows, the answer is the lower point, and a release that goes by a window it does not state gives none. It decides one thing by the answer, whether a continued session reaches its model whole or may arrive as a summary. No answer is read as the second, which tells the run more than it may lack and never less.

**No session is refused for a window the engine supposes.** A launch is held to its seat's budget alone. A session its model cannot hold is the harness's to compact; one it ends as out of context, before any work, is retired, and its round is started over once in a session of its own.

**A session's count is held against a point of its own kind.** OpenCode counts by the provider of its newest reply, and Codex summarises a session, however short, before its first turn on a model of another compaction hash. So a count carries what its newest reply was made under (`count_anchor`), the box says the same of the launch's model, and where the two differ the session may arrive as a summary. A launch's model with no compaction hash needs no match: Codex summarises for a change of hash only where both models have one. Claude Code's count carries the model its newest reply names, which it goes on with where the launch names none, whatever a setting names by then (measured on 2.1.358): the box is asked for that one too, and the lower point is the answer.

**A run is on the model its entry names, whatever the harness kept.** The question is asked for that model, so its answer holds only where the run is on it. Qwen Code loads a session on the model it was last run on, and its run then sets the entry's.

## Why the obvious alternatives are wrong

**Add each new model to the table.** It is wrong from a model's release until the engine's next one, and silently: a pin only lowers a window, so the run works, worse. A model a gateway or an account serves under a name of its own is never in it.

**Read the window from the vendor's API.** A harness holds a run to less than its model's window by its release, its account, its plan and a person's settings, so that figure is not where a run compacts.

**Refuse a session larger than the last run's reported window.** The report is of the model that run used, and a launch may take another. And the refusal loses the conversation's session to save a request the harness answers in half a second.
