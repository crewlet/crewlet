# ADR-0211: A seat's harness memory travels with it, unfenced and attributed

- **Status:** accepted
- **Authority:** `internal/executorkeep`
- **Enforced-by:**
  - `internal/executorkeep.TestADeleteSticksAgainstABaseNamedByDigests`
  - `internal/executorkeep.TestClaudesMemoryIndexSplitsByTheFileEachLineNames`
  - `internal/executorkeep.TestAClaudeMemorysDeleteTakesItsIndexLine`
  - `internal/sandbox/executor.TestEveryRegisteredRunnerDeclaresItsMemoryStore`
  - `internal/sandbox/executor.TestNoMemoryScopeIsASessionPathPlanSettingsOrLogin`
  - `internal/sandbox/executor.TestTheSeatsMemoryIsRestoredAndATakeHandsBackWhatTheRunChanged`
  - `internal/sandbox/executor.TestWhatALaunchDeliversIntoTheMemoryIsNeverTheSeats`
  - `internal/sandbox/executor.TestARunsOwnWebToolMarksItsTake`
  - `internal/sandbox/executor.TestTheSeatsClaudeMemoryIsOnAndItsBackgroundPassesOff`
  - `internal/sandbox/executor.TestEveryMemoryPinIsWhereItsLayerSays`
  - `internal/sandbox/executor.TestACheckoutsSettingsDoNotMoveWhatAClaudeLaunchPins`
  - `internal/sandbox/executor.TestABoxsHermesMemorySettingsStand`
  - `internal/sandbox/executor.TestACheckoutsCodexConfigDoesNotMoveWhatALaunchPins`
  - `internal/sandbox/executor.TestNothingAgyLoadsAgentsOrPluginsFromIsCarried`
  - `internal/sandbox/executor.TestCopilotsMemoryIsGitHubsAndItsNoteLetsTheSeatJudgeExposure`
  - `internal/sandbox/executor.TestACopilotEntryOnItsOwnProviderIsToldOfNoMemory`
  - `internal/sandbox/executor.TestCopilotsBridgeAndExtensionCannotBeSwitchedOffUnseen`
  - `internal/agent/prompts.TestYourMemoryIsTrueOfEveryRunTheChainCanLaunch`
  - `internal/engine.TestASeatIsToldWhereItsChainsHarnessesKeepMemory`
  - `internal/sandbox.TestATakeIsAppliedWithWhatItsTurnReadAndNeverAgainstAnotherLaunch`
  - `internal/sandbox.TestAnApplyNoDataNodeTookIsNamedOnTheRun`
  - `internal/sandbox.TestARunsMemoryFieldsFitTheirFigure`
  - `internal/engine.TestATurnPastThePayloadBoundIsAppliedInOneRequest`
  - `internal/engine.TestInlineFilesPastTheRequestBudgetAreSealed`
  - `internal/engine.TestAnApplyAnOlderNodeRefusesIsNamedUnapplied`
  - `internal/agent/prompts.TestEveryPromptsOutlineTilesItsText`
  - `internal/sandbox.TestAnAuthorTheLedgerHoldsIsNeverWrittenAgain`
  - `internal/agent/builtin.TestAnAnswerNamesWhoWroteWhatItFenced`
  - `internal/api/queries.TestARunRowSaysWhatItsMemoryTakeLeftOut`
  - `internal/executorkeep.TestALedgerCountsEachAuthorOnceAndStops`
  - `internal/sandbox.TestAStopTakesItsMemoryOnceTheHarnessIsGone`
  - `internal/sandbox.TestALossCarriesTheWebItsTakeSaw`
  - `internal/sandbox/executor.TestAnotherNodesTakeSeesTheWebTheRunSaw`
  - `internal/engine.TestAnUnreadReadersGateNamesItsFilesUnknown`
  - `internal/engine.TestTheHarnessGateTellsBelowFromUnknown`
  - `internal/api/queries.TestADeliveredRefusalIsShownAfterItsRunIsGone`
  - `internal/executordomain.TestAnApplyOfNoFileRecordsWhatItLeftOut`
  - `internal/api/queries.TestASeatsHolderIsToldWhereAVendorKeepsItsHarnessMemory`
- **Tag-status:** unreleased

## The decision

**A harness's own memory is the seat's, and travels with it.** Each runner
declares its store (`internal/sandbox/executor`'s `harnessMemory`): where its
release keeps it, how the box switches it, the format its files merge by, and
what was measured or read. A store that is on is restored into every box the
seat's turns run in, from the executor log's set for the seat and harness, and
taken at the end of each job: what the run changed against what its launch
restored is applied onto the set entry by entry (`executorkeep.MergeOn`), so
two turns' memories merge and a person's delete during a turn sticks. A store
that rests on state the box does not carry stays off, and a background memory
pass whose spend no run's stream counts stays off. Each switch is pinned at the
layer that wins, one no checkout's own settings outrank, and each runner says
whether its memory makes model calls of its own: none, off, or counted.

**It comes back unfenced, as the harness loads it: an exception to ADR-0040.**
The harness reads its memory itself, before any tool answers, so no fence can
be put around it. What stands in the fence's place:

- **provenance**: every entry records the turn that wrote it and who that turn
  read (the authors of every fenced answer its bridge served and the senders
  that woke it, at most eight named and the rest counted once each, up to a
  bound past which the count says "more than"), whether any is
  outside the company, and whether the run called its harness's own web tool;
  a shell's own network calls cannot be seen and are not claimed;
- **the prompt's rule** (`## Your memory`): the harness's own memory is the
  seat's only memory; save only what an authorized person said or decided or
  the seat's own work, never fenced or outside words, and no private details;
- **a person's delete**, of a file or one entry, which every later merge
  keeps;
- **the never-carried list**: no scope holds a session's record, a plan, the
  engine's settings, hooks or a login, and a file the launch itself delivered
  into a scope is the launch's, never the seat's.

**It binds the storage executorkeep's "A seat's harness files" describes**:
the set's bounds, inline content up to a record's room and sealed objects past
it, a capture routed by digests and object references, never the base's
bytes. Every file a bound, a changed delivered file, a rewritten launch
record, a harness still running at its stop, or an apply no data node took or
whose readers could not be told leaves out is named on the run's record; what
an apply a node took left out also rides that apply onto the log beside the
set, so a person sees it after the run is gone.

## Amendment: a store its vendor keeps off the box is on, never carried, and told

A harness whose vendor keeps its memory off the box (GitHub Copilot CLI's, on
GitHub) runs with it on, as a person's session has it: nothing of it rests on
the box, so the rule that such a store stays off does not reach it, and
switching it off would lose what the seat is given its harness for. It is
never carried (a `vendor` row: no root, scope or format), and no Crewlet
surface lists or deletes it. The seat is told instead: the row's note says
where the store lives, who reads, deletes and administers what is saved
there, and who wrote what it recalls, so the seat judges what to save. It is
named last in `## Your memory`, keepers or none, for a member whose run is
offered it, judged on its model and on the env the run gets (`OffWhen`,
`OffModel`), and a person reading the seat's memory is told where it lives
(`Kept`) for the same members. The prompt's save rule holds there as in a
carried store, so a chain whose only memory is a vendor's is told it too. A
person's setting that turns the store off wins where the run's switch would
outrank it.

## Why the obvious alternative is wrong

**Fencing the memory by handing it to the run in its brief.** The harness
would still write and read its own store, so the brief would be a second copy
that disagrees with the first; and switching the store off loses what the
harness is built to keep, which is why a seat is given its harness at all.

**Carrying the whole store as an opaque archive**, as a session is. Two turns
of one seat run side by side, and the second archive would overwrite the
first's memories, and a person's delete, whole.
