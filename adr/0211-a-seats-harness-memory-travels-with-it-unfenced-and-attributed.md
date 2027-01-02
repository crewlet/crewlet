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
  - `internal/sandbox/executor.TestAClaudeRunsMemoryIsSwitchedAsAPersonsSessionIs`
  - `internal/sandbox/executor.TestEveryMemoryPinIsWhereItsLayerSays`
  - `internal/sandbox/executor.TestAQwenSeatTurnsItsOwnMemoryOnAndOff`
  - `internal/sandbox/executor.TestAQwenSeatsOptionalMemoryIsItsOwnOnlyOutsideARepository`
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
  - `internal/engine.TestAnApplyNobodyTookIsNamedUnapplied`
  - `internal/agent/prompts.TestEveryPromptsOutlineTilesItsText`
  - `internal/sandbox.TestAnAuthorTheLedgerHoldsIsNeverWrittenAgain`
  - `internal/agent/builtin.TestAnAnswerNamesWhoWroteWhatItFenced`
  - `internal/api/queries.TestARunRowSaysWhatItsMemoryTakeLeftOut`
  - `internal/executorkeep.TestALedgerCountsEachAuthorOnceAndStops`
  - `internal/sandbox.TestAStopTakesItsMemoryOnceTheHarnessIsGone`
  - `internal/sandbox.TestALossCarriesTheWebItsTakeSaw`
  - `internal/sandbox/executor.TestAnotherNodesTakeSeesTheWebTheRunSaw`
  - `internal/engine.TestATakeWhoseReadersAreUnreadIsAppliedNowhere`
  - `internal/engine.TestWhatNoNodeAppliedIsAppliedInOrderLater`
  - `internal/engine.TestOneNeverAppliedIsDroppedByName`
  - `internal/engine.TestPastABoundTheNewestIsRefusedByName`
  - `internal/engine.TestEveryNodeAppliesWhatItOpens`
  - `internal/engine.TestWhatNoLiveNodeOpensEndsAtTheSeatsBound`
  - `internal/engine.TestWhatEndsMakesRoomForTheNewOne`
  - `internal/engine.TestATakePassesWhatIsLost`
  - `internal/executordomain.TestATurnLosesNothingToAnEarlierOneAppliedAfterIt`
  - `internal/engine.TestASeatBehindALostKeyLearnsAgain`
  - `internal/engine.TestAnOldDatabaseIsCopiedToAFreshKeyFirst`
  - `internal/engine.TestARemovedSeatsWaitingMemoryGoesFirst`
  - `internal/engine.TestTheHarnessGateTellsBelowFromUnknown`
  - `internal/api/queries.TestADeliveredRefusalIsShownAfterItsRunIsGone`
  - `internal/executordomain.TestAnApplyOfNoFileRecordsWhatItLeftOut`
  - `internal/sandbox/executor.TestEveryMemoryBackgroundNamesItsReader`
  - `internal/sandbox/executor.TestAClaudeRunWhoseMemorySelectorRanIsMarked`
  - `internal/sandbox/executor.TestEveryMemoryTheLaunchKeepsOffSaysWhy`
  - `internal/sandbox/executor.TestEveryGrokLaunchKeepsMemoryOnAndCaptured`
  - `internal/sandbox.TestAGapItsRunsOwnEndMakesIsExpected`
  - `internal/sandbox/executor.TestClaudesMemoryIsWhereEveryMeasuredCaseSaidItWas`
  - `internal/sandbox/executor.TestAClaudeMemoryDirectoryAroundTheHarnessesOwnFilesIsNeverCarried`
  - `internal/sandbox/executor.TestASeatsClaudeMemoryFollowsItWhereTheBoxsSettingKeepsIt`
  - `internal/sandbox/executor.TestAClaudeMemoryMovedBetweenLaunchesIsEmptiedWhereItWas`
  - `internal/sandbox/executor.TestAClaudeTakeHoldsItsPlaceToWhereTheHarnessSaidItKeptIt`
  - `internal/sandbox/executor.TestEveryDirectoryHoldingAClaudeHarnessFileIsRefused`
  - `internal/sandbox/executor.TestAClaudeMemoryKeptInsideAnotherScopeIsCarriedByNeither`
  - `internal/sandbox/executor.TestAStatedPlaceIsRestoredAndTakenThere`
  - `internal/sandbox/executor.TestAStatedPlaceALaunchMayNotUseIsRefused`
  - `internal/sandbox/executor.TestAStatedPlaceIsEmptiedWholeAndNeverForgotten`
  - `internal/sandbox/executor.TestEveryRunnerDeclaresWhatItLoadsOfAHome`
  - `internal/sandbox/executor.TestABoxsFirstRunAtAStatedPlaceAddsAndLosesNothing`
  - `internal/sandbox/executor.TestAFirstTakeTellsTheRunsFilesByStatusChangeUnderEveryStat`
  - `internal/sandbox/executor.TestAFirstTakeComparesTimesOfAnyDigitsUnderEveryShell`
  - `internal/sandbox/executor.TestStartReadsTheStatedPlaceBeforeItClearsTheStream`
  - `internal/sandbox/executor.TestAForgedRecordOfAStatedPlaceIsNeitherEmptiedNorRead`
  - `internal/sandbox/executor.TestALaunchsOwnPlaceItCannotEmptyLeavesItsScopeOut`
  - `internal/sandbox/executor.TestAFirstTakeChecksThePlaceInTheBox`
  - `internal/sandbox/executor.TestAFirstTakeReadsAnyNumberOfTheRunsFiles`
  - `internal/sandbox/executor.TestAFirstTakeInABoxWithNoStatNamesItsScope`
  - `internal/sandbox/executor.TestARunCannotBreakALaunchByWhatItLeavesAtTheKeptPlace`
  - `internal/sandbox/executor.TestAKeptPlaceTheBoxCannotReachIsNotNoneKept`
  - `internal/sandbox/executor.TestAScopeTheTakeCannotListIsUnlisted`
  - `internal/sandbox/executor.TestATakeKeepsOnlyItsOwnHarnesssPlace`
  - `internal/sandbox/executor.TestAPriorPlaceThatWillNotEmptyLeavesNoScopeOut`
  - `internal/sandbox/executor.TestAPlaceIsForgottenOnceTheHarnessKeepsNoMemory`
  - `internal/api/queries.TestASeatsHolderIsToldWhereAVendorKeepsItsHarnessMemory`
  - `internal/sandbox/executor.TestADeclaredStoreTravelsWithItsSeatsMemory`
  - `internal/sandbox/executor.TestAStoreATakeCannotKeepIsNamedWithItsSize`
  - `internal/sandbox/executor.TestAStoreNotRestoredWholeLeavesTheSeatsCopyStanding`
  - `internal/engine.TestATakesStoreIsSealedOrNamedWithItsSize`
  - `internal/executordomain.TestAJobsLaterSaveIsJudgedAgainstItsLast`
  - `internal/executordomain.TestATextTheAgentWasHandedGivesWayToItsOwn`
  - `internal/sandbox/executor.TestASaveIsReadAsATakeIs`
  - `internal/sandbox/executor.TestTheTakeReadsBackWhatTheAgentMerged`
  - `internal/sandbox.TestAJobThatSavedIsTakenAgainstItsLastSave`
  - `internal/api/mcpbridge.TestASaveIsRelayedToTheSeatsHolder`
  - `internal/executordomain.TestASaveKeepsTheLineOfANoteThatStands`
  - `internal/executordomain.TestATextRefusedOnceIsLeftBesideTheSetOnce`
  - `internal/executordomain.TestWhoDeletedANoteDecidesWhatBecomesOfARunsText`
  - `internal/executordomain.TestADeletedNoteComesBackByNoJobThatDidNotKnow`
  - `internal/executordomain.TestNoHistoryOfSavesLosesAWord`
  - `internal/executordomain.TestAFileKeptWholeIsHeldToTheCopyItsLaunchRestored`
  - `internal/executordomain.TestASetsStoresAreBoundedTogetherApartFromItsText`
  - `internal/executordomain.TestATakesOperationIsWhatNamesIt`
  - `internal/engine.TestEveryReadOfABoxAppliesUnderOneOperation`
  - `internal/sandbox.TestAReadLeavesTheRunSayingWhatCameOfItsMemory`
  - `internal/sandbox.TestAStoreSilentToATakeHandsTheReadBackFirst`
  - `internal/sandbox.TestAReadMadeAgainTakesNoMemoryTheFirstApplied`
  - `internal/sandbox.TestEveryReadOfABoxHandsOnTheSameTake`
  - `internal/sandbox.TestAnUntakenReadLosesToATakenOne`
  - `internal/sandbox.TestAnUntakenReadLearnsOfAFinalTakeTheRowNeverHeardOf`
  - `internal/sandbox.TestEveryEndOfAnUnreadJobNamesItsMemoryUntaken`
  - `internal/sandbox.TestALaunchLostBeforeItsJobStartedSaysNothingOfItsMemory`
  - `internal/engine.TestATakeThatIsNotFinalYieldsToTheFinalOne`
  - `internal/executordomain.TestAnApplyYieldsToTheOperationItNamesOnceThatLanded`
  - `internal/executordomain.TestATakeThatLandedSinceThePlanIsYieldedToInTheDecision`
  - `internal/executordomain.TestWhatATurnReadIsNeverUnsaid`
  - `internal/sandbox.TestAJobsWebUseIsKeptForTheTurnsLaterJobs`
  - `internal/sandbox.TestALossOfACompanyKeepingNoSessionIsReadForItsMemory`
  - `internal/sandbox.TestALaunchSealsForItsMemorysScrubWhereNoSessionIsKept`
  - `internal/sandbox.TestALostBoxNobodyReadNamesItsMemoryUntaken`
  - `internal/sandbox.TestAFinalTakeOfNothingReplacesItsJobsEarlierWord`
  - `internal/sandbox.TestAWaitingTakeSettlesItsOwnWordAlone`
  - `internal/sandbox.TestAWaitingWordNeverTakesATakenRowBack`
  - `internal/executorkeep.TestALateChangeNeverUndoesWhatWasDoneSince`
  - `internal/executorkeep.TestALateRewriteOfAnEntryKeyedByItsTextIsKnownByItsPlace`
  - `internal/executorkeep.TestAFormatDecidingItsOwnEntriesDecidesALateOne`
  - `internal/executordomain.TestALateTurnFromTheSameBaseLosesOnlyTheFileBothRewrote`
  - `internal/executordomain.TestALateApplyNeverUndoesWhatWasDoneSince`
  - `internal/executordomain.TestATextALateTurnLostHoldsItsRemovals`
  - `internal/executordomain.TestTwoRunsFromOneBaseLandAlikeHoweverTheyWaited`
  - `internal/executordomain.TestALineACaptureAheadWroteIsJudgedByItsOwnTurn`
  - `internal/executordomain.TestAPersonsDeleteStandsOnlyAfterTheFiling`
  - `internal/executordomain.TestAFileGoneWithNoInstantStaysGone`
  - `internal/executordomain.TestAFileALateRunRemovedStandsWithANewerLine`
  - `internal/executordomain.TestARowsInstantIsNeverLoweredOnAnyNode`
  - `internal/executorkeep.TestALineAppendedBelowAnOpenLastLineChangesOnlyItself`
  - `internal/executordomain.TestARowNamesNoStoreItsObjectStoreLacks`
  - `internal/executordomain.TestACaptureOfANewerBuildIsNotRefusedForGood`
  - `internal/executordomain.TestALateApplyIsRefusedOnceItsSeatWasRemoved`
  - `internal/executordomain.TestAnApplyNamingAnOldUploadIsRefused`
  - `internal/executordomain.TestASeatsRemovalIsForgottenOnlyPastItsCutoff`
  - `internal/executordomain.TestAJobsLastTakeIsItsOneWordOnTheSet`
  - `internal/executordomain.TestAFullQueueDroppedIsStillReadAfterAsManyTakes`
  - `internal/executordomain.TestATakeThatLeftNothingOutIsKnownWhileItIsTheNewest`
  - `internal/estate.TestASeatsHarnessFilesAtTheirCapsCrossTheEstateRouter`
  - `internal/api/queries.TestLeftOutsAnOlderNodeDoesNotSayAreNull`
  - `internal/api/queries.TestWhatEveryTakeLeavesOutIsOneLine`
  - `internal/api/queries.TestMemoryThatWaitsIsSaidOnItsSeatsPage`
  - `internal/executordomain.TestTheOverlayIsWhatTheDrainStores`
  - `internal/executordomain.TestAnOverlayRefusesASetWrittenBetweenItsReads`
  - `internal/engine.TestALaunchIsGivenWhatStillWaits`
  - `internal/engine.TestALaunchThatCannotLayStartsFromTheStoredSet`
  - `internal/estate.TestASetsInstantsAtTheirCapsCrossTheEstateRouter`
  - `internal/sandbox/executor.TestWhatARunWritesInClaudeCodesFolderIsInItsNextBox`
  - `internal/sandbox/executor.TestTheFoldersOwnNamesAreTheCloudRunners`
  - `internal/sandbox/executor.TestAMemoryInsideTheFolderIsTheMemorysAlone`
  - `internal/sandbox/executor.TestWhatTheFolderCannotKeepHoldsNoNoteBack`
  - `internal/sandbox/executor.TestAConfigurationFileWithASecretIsLeftOutWhole`
  - `internal/sandbox/executor.TestAFolderThatIsALinkIsLeftAloneAndItsNotesAreNot`
  - `internal/sandbox/executor.TestAFolderPastAListingCostsItselfAlone`
  - `internal/executorkeep.TestASeatsNotesKeepRoomInItsSet`
  - `internal/executordomain.TestASkillIsKeptWholeOrNotAtAll`
  - `internal/sandbox/executor.TestASkillARunLinkedInIsTakenAsItsFiles`
  - `internal/sandbox/executor.TestALinkedSkillIsReadOnlyWhereItCanBeTheSeats`
  - `internal/executorkeep.TestTwoRunsSettingsEachLand`
  - `internal/sandbox/executor.TestWhatARunSetsInItsHomeIsSetInTheSeatsLaterRuns`
  - `internal/sandbox/executor.TestWhatALaunchGivesItsRunNoSettingDecides`
  - `internal/sandbox/executor.TestASettingItsLaunchMakesIsWithheldAndStands`
  - `internal/sandbox/executor.TestWhatClaudeCodeCannotReadIsNotKept`
  - `internal/executorkeep.TestAKeptTextNamesTheHomeOfItsBoxByNoPath`
  - `internal/sandbox/executor.TestASeatsFilesNameTheHomeOfTheBoxTheyAreIn`
  - `internal/sandbox/executor.TestAHookARunSetByItsPathRunsInTheSeatsNextBox`
  - `internal/sandbox/executor.TestASetupsFilesThatNameTheHomeStayTheSetups`
  - `internal/sandbox.TestASavesAnswerNamesTheHomeOfItsBox`
  - `internal/sandbox/executor.TestWhatARunWritesWhereItStartsIsInItsNextBox`
  - `internal/sandbox/executor.TestTheWorkspacesOwnNamesAreTheProgramsList`
  - `internal/sandbox/executor.TestAFileWhereARunStartsIsTheSeatsInEveryTurn`
  - `internal/sandbox/executor.TestARepositorysOwnConfigurationIsTheRepositorys`
  - `internal/executorkeep.TestTwoRunsServersEachLand`
  - `internal/sandbox/executor.TestAServerARunAddsIsInTheSeatsLaterRuns`
  - `internal/sandbox/executor.TestAServerThatIsNotKeptCostsTheSeatNothingElse`
  - `internal/sandbox/executor.TestNothingOfClaudeCodesStateButItsServersIsCopied`
  - `internal/executorkeep.TestAMarketplaceIsOneSettingByEitherName`
  - `internal/sandbox/executor.TestAClaudeRunHasItsPluginsAndIsNoneOfTheirAgents`
  - `internal/sandbox/executor.TestAClaudeRunsTranscriptSaysWhatDidNotLoad`
  - `internal/sandbox/executor.TestASkillUnderALaunchedSkillsNameIsNotTheSeats`
  - `internal/sandbox/executor.TestWhatACodexRunWritesForItselfIsInItsNextBox`
  - `internal/sandbox/executor.TestTheNamesCodexKeepsForItselfAreItsPrograms`
  - `internal/sandbox/executor.TestWhatCodexReadsInARepositoryIsTheRepositorys`
  - `internal/sandbox/executor.TestASkillLinkedBetweenCodexsFoldersIsTakenOnce`
  - `internal/sandbox/executor.TestACodexSkillUnderALaunchedSkillsNameIsNotTheSeats`
  - `internal/sandbox/executor.TestARulesFileCodexCannotReadIsNotKept`
  - `internal/sandbox/executor.TestASubAgentsSearchMarksItsCodexRun`
  - `internal/sandbox/executor.TestTheTakeOfACodexRunIsWhatItWroteForItself`
  - `internal/executorkeep.TestTwoRunsCodexSettingsEachLand`
  - `internal/sandbox/executor.TestWhatACodexRunSetsInItsHomeIsSetInTheSeatsLaterRuns`
  - `internal/sandbox/executor.TestWhatALaunchGivesItsCodexRunNoSettingDecides`
  - `internal/sandbox/executor.TestASettingCodexCannotReadIsWithheldFromARunAndStands`
  - `internal/sandbox/executor.TestASeatsCodexSettingsAreTakenOnceTheFileIsTheHomesAgain`
  - `internal/sandbox/executor.TestWhatAHookKeepsFromACodexRunsModelIsNamed`
  - `internal/sandbox/executor.TestCodexTrustsWhereARunStartsUnlessItCostsTheRun`
  - `internal/sandbox/executor.TestWhatACodexRunSetsWhereItStartsIsSetInTheSeatsLaterRuns`
  - `internal/sandbox/executor.TestAPluginIsOnWhereTheHighestSettingOfItSaysSo`
  - `internal/sandbox/executor.TestACodexRunHasItsPluginsBeforeItsCodexStarts`
  - `internal/notehelper.TestAToolServerAPluginRequiresIsTriedBeforeTheRun`
  - `internal/notehelper.TestACodexPluginOfAFolderIsThereAsItStandsNow`
  - `internal/engine.TestALaunchHandsItsBoxEachFilesExecutableBitAndAge`
  - `internal/sandbox/executor.TestARestoredFileIsAsOldAsTheSeatsLastWriteOfIt`
  - `internal/sandbox/executor.TestWhatAQwenRunWritesForItselfIsInItsNextBox`
  - `internal/sandbox/executor.TestTheNamesQwenCodeKeepsForItselfAreItsPrograms`
  - `internal/sandbox/executor.TestWhatQwenCodeReadsInARepositoryIsTheRepositorys`
  - `internal/sandbox/executor.TestQwensCuratorGoesOnInTheSeatsNextBox`
  - `internal/executorkeep.TestTwoRunsOfOneSeatKeepEachOthersSkillUses`
  - `internal/executorkeep.TestTwoRunsQwenSettingsEachLand`
  - `internal/sandbox/executor.TestWhatAQwenCodeRunSetsInItsHomeIsSetInTheSeatsLaterRuns`
  - `internal/sandbox/executor.TestWhatAQwenCodeRunSetsWhereItStartsIsSetInTheSeatsLaterRuns`
  - `internal/sandbox/executor.TestWhatALaunchGivesItsQwenCodeRunNoSettingDecides`
  - `internal/sandbox/executor.TestNoKeptSettingIsOneALaunchRefusesItsRunFor`
  - `internal/sandbox/executor.TestASettingQwenCodeCannotReadIsWithheldFromARunAndStands`
  - `internal/sandbox/executor.TestAQwenRunTrustsWhereItStartsButNotACheckout`
  - `internal/sandbox/executor.TestWhatAQwenRunInstallsIsInItsNextBox`
  - `internal/sandbox/executor.TestWhatWasFetchedStandsInAKeptBoxWhileTheSeatHasIt`
  - `internal/sandbox/executor.TestEachExtensionQwenCodeFetchedIsThereAsARunStarts`
  - `internal/sandbox/executor.TestEachExtensionItsDirectoryDeclaresIsThereAsARunStarts`
  - `internal/sandbox/executor.TestNoRunStartsWithTwoExtensionsOfOneName`
  - `internal/sandbox/executor.TestWhatAnOpenCodeRunWritesForItselfIsInItsNextBox`
  - `internal/sandbox/executor.TestTheNamesOpenCodeKeepsForItselfAreItsPrograms`
  - `internal/sandbox/executor.TestWhatOpenCodeReadsInARepositoryIsTheRepositorys`
  - `internal/sandbox/executor.TestAPluginOrAgentFileThatWouldStopLaterRunsIsNotKept`
  - `internal/sandbox/executor.TestAnOpenCodeLaunchIsJudgedWithTheSeatsFilesInItsBox`
  - `internal/executorkeep.TestTwoRunsOpenCodeSettingsEachLand`
  - `internal/sandbox/executor.TestWhatAnOpenCodeRunSetsIsSetInTheSeatsLaterRuns`
  - `internal/sandbox/executor.TestWhatALaunchGivesItsOpenCodeRunNoSettingDecides`
  - `internal/sandbox/executor.TestOpenCodeIsAskedOfWhatTheSeatsSettingsStart`
  - `internal/sandbox/executor.TestAnOpenCodeSettingThatWouldStopARunIsWithheldFromItAndStands`
  - `internal/sandbox/executor.TestAnOpenCodeSettingsFileIsReadAsOpenCodeReadsIt`
  - `internal/sandbox/executor.TestWhatACopilotRunWritesForItselfIsInItsNextBox`
  - `internal/sandbox/executor.TestTheNamesCopilotKeepsForItselfAreItsPrograms`
  - `internal/sandbox/executor.TestWhatCopilotReadsInARepositoryIsTheRepositorys`
  - `internal/sandbox/executor.TestASkillFileThatHidesACopilotRunsOthersIsNotKept`
- **Tag-status:** unreleased

## The decision

**A harness's own memory is the seat's, and travels with it.** Each runner
declares its store (`internal/sandbox/executor`'s `harnessMemory`): where its
release keeps it, how the box switches it, the format its files merge by, and
what was measured or read. A store that is on is restored into every box the
seat's turns run in, from the executor log's set for the seat and harness, and
taken at the end of each job: what the run changed against what its launch
restored is applied onto the set entry by entry (`executorkeep.MergeOn`), so
two turns' memories merge and a person's delete during a turn sticks. A
restored note is as old as the seat's last write of it, since Claude Code and
Qwen Code tell their model a note's age by its file's time, and warn it of an
old one. A store that rests on state the box does not carry stays off, and a
background memory pass stays on ([below](#amendment-a-background-memory-pass-stays-on-its-uncounted-spend-marked-cut)).
A switch Crewlet turns on sits below the person's own settings: it is set only
where no file below it the box holds (its home's, its image's, a managed file
an organization puts there) turns it either way, and at a layer every setting
above it outranks (Grok Build's GROK_MEMORY, its `--no-memory` and its
`requirements.toml`), so a person who turned their harness's memory off keeps
it off. An organization's binding off is the layer that outranks every other
(Grok Build's `requirements.toml` pin), which Crewlet honours. An unsigned one
in the home binds nothing: Grok deletes it (measured). The system-wide one
binds by the guide Grok 2.0.15 bundles (read, not measured: a system-wide pin
is untested on 2.0.15). A remote managed value that ranks below
the person's own file is a default, outranked by Crewlet's as by theirs on
their laptop: Grok Build's (`Managed: user`) ranks below `[memory_v2] enabled`
in any config file (read from the priority order in the guide Grok 2.0.15
bundles, not measured: that takes a team login). Crewlet neither carries nor
fetches a remote snapshot. Grok Build's `GROK_CONFIG` overlay (`env_overlay`)
merges above `config.toml` and below `requirements.toml` (read from the same
guide's configuration page; the binary's list of layers is no precedence
order, naming `env_overlay` after `user_config`). No overlay reaches a run:
it strips `GROK_CONFIG` and `GROK_CONFIG_PATH`. Nor could one set memory
either way: its allowlist holds no memory key.
A switch Crewlet keeps off is pinned at the layer that wins, one no checkout's
own settings outrank. A memory feature its harness ships off by default (Qwen
Code's structured recall, team memory and local memory) is neither turned on
nor held off: a person's setting for it stands, and what it keeps in the
workspace is carried, unless the workspace is itself a repository's checkout,
whose files are the repository's (`in_checkout`). Each runner says whether its
memory makes model calls of its own: none, off, counted or uncounted.

**It comes back unfenced, as the harness loads it: an exception to ADR-0040.**
The harness reads its memory itself, before any tool answers, so no fence can
be put around it. What stands in the fence's place:

- **provenance**: every entry records the turn that wrote it and who that turn
  read (the authors of every fenced answer its bridge served, the senders that
  woke it, and the seat itself where the run was handed its earlier sessions,
  at most eight named and the rest counted once each, up to a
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
never carried (the row's `Vendor`, beside what the box keeps), and no Crewlet
surface lists or deletes it. The seat is told instead: its note says
where the store lives, who reads, deletes and administers what is saved
there, and who wrote what it recalls, so the seat judges what to save. It is
named last in `## Your memory`, after what the box keeps, for a member whose run is
offered it, judged on its model and on the env the run gets (`OffWhen`,
`OffModel`), and a person reading the seat's memory is told where it lives
(`Kept`) for the same members. The prompt's save rule holds there as in a
carried store. A person's setting that turns the store off wins where the run's
switch would outrank it.

## Why the obvious alternative is wrong

**Fencing the memory by handing it to the run in its brief.** The harness
would still write and read its own store, so the brief would be a second copy
that disagrees with the first; and switching the store off loses what the
harness is built to keep, which is why a seat is given its harness at all.

**Carrying the whole store as an opaque archive**, as a session is. Two turns
of one seat run side by side, and the second archive would overwrite the
first's memories, and a person's delete, whole.

## Amendment: a background memory pass stays on, its uncounted spend marked cut

A background pass (a capture after each turn, a consolidation, a review) is
the harness's own memory working, and switching it off loses what the seat is
given its harness for. So it stays on. Where the run's own record counts its
requests, the row names that reader (`counted`, `CountedBy`); where nothing
the run reads counts some of them, the row names the reader that marks the
run's figure `cut` (`types.SpendWhyMemoryUncounted`) wherever they may have run
(`uncounted`, `MarkedBy`), and the harness's docs say which calls the figure
leaves out. The run is charged a lower bound that says it is one, and since
that is the harness as documented, not a fault, it raises no `spend_unread`
(`SpendGapWhy.Expected`), and never hides a gap that does. The count
already works this way for what reaches the model outside the harness's
stream: it does not bound it, and the run is told so rather than the feature
taken away ([What the count holds against](../docs/concepts/code-sandbox.md#each-runners-cap)).
A pass is off only where the harness cannot run it in a box; every store or
pass a runner keeps off, one off from before this amendment included, says
why on its row (`Off`).

## Amendment: a stated place

Where a box's setting Crewlet cannot read (a device's or an account's managed
settings) or a release past the one read moves Claude Code's auto memory, the
seat's runs in that box would never start with their memory again. The box
therefore keeps, per harness, where its harness last said it kept it, read
from that run's own init line, and each later launch in that box restores the
memory there as well, empties it whole first, and takes it from there. The
place never leaves the box: no record, set or other box carries it, so a
launch uses nothing a run of another box wrote, and writes or clears nothing
the box's own run could not.

A run may have read anybody's words, so a launch still holds the place to
what a run could not otherwise do with the launch's help: make a harness load
the seat's memory as its own configuration or instructions. It uses a place
only under the box's home, outside the workspace and every directory any
runner declares it loads from (`homeLoads`, every runner held to declaring
one), in the box on its physical path, never through a link, below a file or
inside a checkout. Only markdown notes no runner loads by name go there, never
an executable file, and a take there carries back only such notes; and, where
the place is another directory of a keyed scope, the state its harness's row
declares carried and never loaded. A place it cannot empty or make is refused,
never the launch; so is the launch's own directory it cannot empty, that scope
left out.

The first run in a box whose harness moved the memory starts without the
seat's memory. What it adds is kept: its take carries each note at the place
its init line names whose status changed no earlier than the launch's record
(a run cannot set that time), as an addition only. Its changes to notes the
seat already held are not kept, and the seat's version stands
(`held_by_seat`). A directory its harness names after the box's path (Qwen
Code's project notes) is one per start directory, so the launch restores it
at the place instead of where it predicted, two copies leaving the take unable
to tell which the run wrote. Its harness says nothing, so what the run wrote
does: where it wrote in the launch's own directory, its notes are there, and
any other is a harness started elsewhere in the box, never taken
(`other_key`). Where it left that one alone, a directory under the scope the
launch did not make, the scope having been emptied, is the place only where
the harness may have keyed otherwise than the launch: no measured rule placed
the launch's, or the harness was updated under the run, its release at the take
another. Under one measured release it is a harness started elsewhere, as it is
where the take reads no release. Of several, the one a measured rule names for
the box, else none; after an update to a measured release, that one alone. A
launch on a measured release places by its rule, whatever an earlier run
showed. A write is a status changed after the second of the launch's record,
or anything not as the launch restored it: the restore itself mostly lies in
that second. A clock stepped back between the two reads as a write, so that
run's own directory is named and not taken. Each directory not taken is named,
the scope left out or not.
A note the launch left out of its restore that the run writes again can
overwrite the seat's, as two boxes adding one path can; a place on a mount
whose times come from another clock may be judged wrongly; a file the box's
setup writes there in the launch's own second is taken as the run's; and a box
with no `stat`, or one that will not time the launch's record, takes none
(`place_untimed`).

Defence in depth, not a gap: a harness or a box image that loads a markdown
file from a home directory no runner declares (a shell's `~/.bashrc.d/`, an
ssh `Include`, Copilot's `COPILOT_CUSTOM_INSTRUCTIONS_DIRS`, OpenCode's
`instructions` globs, a `CLAUDE.md` `@` import), which a run could fill as it
can fill any file in the home; a racer inside the box between the check and
the write, which is that box's own compromise. Grok Build, the other runner
that may share a home, loads no instructions below its start directory
(2.0.15, measured), so a place below it adds nothing it loads.

## Amendment: a harness's database is carried whole, rebuilt

A harness that keeps what it learns in a SQLite database has no text to merge
by entry, and leaving the database behind loses that memory at every box. So
a store its runner's row declares is carried whole. The take never copies the
file: it rebuilds it row by row with the job's values scrubbed out, as a
session's store is, so neither a freed page nor a write-ahead log carries one
out of the box.

What this decision refused of an archive holds of any file kept whole, a
store, a text file with no entries or one its format can't split: of two turns
that ran at once and both changed it, one's change is lost. A change is held to
the copy its launch restored. Where that was changed or deleted since, what was
applied first stands and the later run names its own as left out
(`changed_meanwhile`): the first run is over by then, so letting the last one
stand would lose a change no run names. A delete stands too, a person's or
another run's: writing the file back would undo it unsaid. A copy evicted from a
full set reads as deleted, since the set keeps no row saying why a file went; no
store is ever evicted. A file merged by entry keeps the entry's rule.

The loss reaches past the one file where a turn's files hang together, so
those are judged together:

- **What the turn removed waits for what it changed.** A turn that moves a
  note's text into another file and deletes the note would lose the text where
  the other file is left out, so then every file and entry it removed stands as
  stored and is named (`removal_held`). It does for each reason that leaves out
  a file the turn changed (too large, no room, not text, changed meanwhile and
  their like), never for one naming a place or what every take of a box leaves
  out, or a seat with one could delete nothing. The cost is a note standing
  twice, or an entry beside its reworded self, until a later turn removes it,
  against text no copy holds. Files the turn edited still land.

  A file its runner's row declares its harness's own state (Qwen Code's dream
  state, Hermes's curator records) holds nothing when it is not kept
  (`state_file`): its facts are no note's text. The row declares each, since
  neither a file's format nor its harness never loading it says so: an archived
  skill is text its harness never loads. Nor does a file the harness writes
  again from a store kept with it, left out for its own size, text or room
  (`rebuilt`): its text is in the store, and held removals would keep a set such
  files fill from ever letting one go. For the same reason such a file gives a
  full set's room to one nothing writes again.

  A skill of Hermes's own the turn edited holds too, named by its directory
  (`delivered`): its agent edits a bundled or fetched skill in place, and no
  take carries one. It is told by the hash Hermes keeps of what it wrote, and
  only where that hash answers for another skill of the box, or a release that
  hashed otherwise would hold every removal for good. A file its launch left
  there is told by the copy the launch knew instead, and named itself where it
  differs. So one Hermes updates after the launch is named too, and holds that
  one turn's removals: the next launch knows the new copy.

  The seat's stored set decides whose a skill is, never its name: a file the
  set holds, and any beside a `SKILL.md` it holds, is the seat's, though a later
  Hermes ships that name. A launch clears it from a kept box with what lies
  beside it and restores it, and a take carries what the run did to it, as in a
  new box. So does a clear for what the box's last launch restored and the seat
  has since deleted. The exception is a skill the run had Hermes fetch over the
  seat's, told by an entry of Hermes's lock file the launch did not find: it is
  somebody else's text, so it is named (`delivered`) and the stored one stands.
  An entry Hermes's start wrote for a skill it found there says no such thing.
  The run may write that file itself, which moves only text it wrote anyway.

  A seat's skill under the name of one the launch left is not kept either
  (`delivered`), and one restored so holds nothing until a run changes it.

  These ways to lose text stay, each named by the take but the last four:

  - Text cut from a note the turn kept, pasted into a file left out: the cut is
    an edit like any other, and holding edits would throw good ones away.
  - Text moved into a database the take refuses to rebuild (`store_refused`):
    one refused at every take would let no note be deleted.
  - Text moved into a file no take carries (`never_carried`): under a skill's
    `.git`, or at a memory place the harness states, one the home would load.
  - Text moved into a place left out whole (another working directory's memory,
    a checkout, a shared directory whose setup is unknown), or into a file of a
    directory not read whole (`unlisted`): one past where the listing stopped,
    any behind a link past its share, or any where a file, a dangling link or
    a directory the box cannot enter hides it.
  - Text moved into a file its row declares state.
  - Text moved into a file outside every skill that no take carries, as a
    note's lock file (`memories/MEMORY.md.lock`).
  - Text added to a file the launch left that was already past 1 MiB, or that
    the launch could not read: it has no digest to tell the change by.
  - Text added to a category's `DESCRIPTION.md` Hermes wrote after the launch:
    it keeps no hash of one.
  - Text added to a skill of Hermes's own it keeps no hash of, in a box that
    cannot hash one, or where no skill of the box answers its kept hash, as
    where the one skill fetched is the one edited. Where none answers, the log
    says so with Hermes's release (`hermes_skill_hash_unmatched`).
- **An index's line stands with its file.** A file whose change was left out
  keeps the line it was stored with, never the turn's.
- **A skill is one entry.** Where another change met any file of it, one the
  turn left alone included, all of it stands as stored: one run's `SKILL.md`
  beside another's script is a skill neither wrote. So it does where the set has
  room for some of its files alone.

No other merge is the engine's to make. Merging rows needs the meaning of a
schema its vendor changes at any release, and a wrong merge is a database the
harness refuses to open, which loses all of it. A store neither run changed is
never written. A store is declared by path, never told by its
bytes, so a harness's new database is not carried before it is measured.

## Amendment: a job's memory is taken once, under one operation

A box can be read more than once: a read whose reply is lost, or whose node
stops between the apply and the run's record, is made again. Under a fresh
operation each time, the second apply would write again over what a person or
another turn did since the first. So every read of one box derives one
operation id, from the seat, the harness, the turn, the job's launch and what
the read found the job in, minted at the launch's start, or past the operation
ledger's horizon at an instant recorded before anything is taken.

**No content is in the id.** A digest of what was taken would let whoever holds
the log confirm a guessed secret offline, and two reads of one box can scrub it
differently and are one take all the same.

**What the read found is in it** (`executorkeep.TakeState`): the job over, still
running, its box's record another launch's, or nothing taken. Only the first
changes files, so a read that could keep nothing never spends the operation a
later good one needs.

**The run's record marks the job taken** (`memory_taken`) in the write that
says what was left out, once an apply is on the log or there was nothing to
apply. A later read then takes nothing, and one that took nothing cannot write
over what the first said.

**A read that could keep nothing yields to the final one on the log.** The mark
is written after the apply, so a node that stops between the two, or a host
slower than its asker, leaves a row that never heard of a take that landed. An
apply that is not the final one names the final one's operation, and its
decision publishes nothing where the ledger holds it. The other way round
rights itself: the final take, landing last, replaces what the untaken one
named ([below](#amendment-a-late-apply-and-what-each-take-left-out)).

**Every end of a job its run's record says started is read for its memory, or
names it untaken**: a collection, a stop, a loss carried on and a loss that ends
its run. A launch abandoned because its start could not be recorded is only
logged, and a removed seat's runs say nothing, since its files go with it.

**What a turn read is never unsaid.** The run's record keeps that a job of the
turn read the web or an outside author, whether or not that job changed a file,
and an apply that knows less than the set's own row leaves its marks set.

What it costs: a later read that would have found more adds nothing, and what a
process the run left behind writes after the job's last read is not kept.

## Amendment: a late apply, and what each take left out

A capture no data node could take when its job ended may be applied later, for
up to the operation ledger's horizon. Its turn is over by then, which changes
what may be written for it, so the request says when it was filed to wait
(`HarnessTurn.FiledAt`).

- **It lands as if it had landed when it was filed.** What another turn or a
  person did to an entry after that stands, whether the turn rewrote or removed
  it, and its file is named `changed_meanwhile`. What was done before, or by a
  capture filed before it, is judged in order, so of two that waited the later has
  the last word, as it would have had. What only the turn changed lands, what it
  added included. It holds of every format merged by entry, not a list of them. A
  format that decides each entry itself (Qwen Code's memory metadata) decides
  these too, and of a file kept whole the first change applied stands, late or
  not.
- **The set's rows say what each was last changed as of**: a late record's
  filing (`as_of`), any other's own broker instant, never lowered, and one for
  each file it lost, until that is made again. An entry is as of the turn that wrote it, and as of its
  file where it is gone or names none. So where somebody else touched the file
  after the filing, an entry that a capture ahead removed stands removed and is
  named. The filing is timed by the broker, as every record it is judged against
  is, never by the clock of the node that took the capture. The queue and the log
  are two streams, whose leaders may be two members of a cluster, and a leader
  may give way to another: what was done within the difference of their clocks may
  be judged on its other side.
- **A removal nobody can date counts as after the filing**: of a file the set
  lost and keeps no instant of, what the turn was given stays gone, and the file
  is named; what the turn added lands. Qwen Code's metadata decides for itself
  here too. An undated removal is one an older build applied, one past the operation ledger's horizon, which nothing that still
  waits predates, and one past the 512 a set keeps, the oldest first. A file a
  late capture makes where nothing says when the last one went is as of its
  landing, for the same reason.
- **What waits stays until an upgrade ends.** A late record names a field no other
  does, beside any other a take may write (`HarnessLateRecordNeeds`), and is written
  once every node applying the log reads them all. A take cannot know before its plan
  whether its set is past the older bounds, so it asks for that field always: beside
  a node that does not read it every take waits.
- **A file a newer index line names stands.** A late turn that removed a file
  whose line another turn wrote after the filing never saw that line, so the file
  stays with it and is named `changed_meanwhile`.
- **An entry with no name but its text is known by its place.** Hermes Agent's
  memories have no key a rewrite keeps, so a rewrite is one entry gone and
  another come. Hermes rewrites in place and appends what it adds (0.23.4, read):
  between two entries the turn left alone, a new one beside one deleted since may
  be that one reworded, so where nothing tells which is whose, all between them
  stands as stored, and all the file where the turn moved entries. It does not
  catch a turn that removes an entry and appends its rewording at the end. Such a
  file is judged whole: in order unless it was changed after the filing. An entry
  the turn only removed, reworded since, stands and its file is named.
- **A key two waiting captures share can bring a deleted line back.** One added a
  line under a key without having seen the line another run kept under it, a
  second reworded that line, and a person deleted the file before either landed:
  the first's line lands, and the second's rewording replaces it.
- **Text lost so holds the turn's removals**, as every change not kept does: the
  turn may have moved a note's text into the entry that did not land.
- **A removed seat's capture is refused for good** (`ErrSeatRemoved`): a new
  seat of the handle is another seat. The job's start, the earlier of the
  operation's instant and the final take's it names, is held to the instant of
  the seat's last removal. So the record of a removal outlives every operation
  that rests on it: it is kept through the horizon whatever
  `retention_days` says.
- **An object too old to name is refused** (`ErrUploadStale`), late or not,
  where the record is decided: past `objstore.RecordWithin` the collector may be
  deleting it (ADR-0027). The caller uploads it again.
- **A database this node's object store does not hold is not named**
  (`ErrObjectNotHeld`): the fleet may have moved to another store while the
  capture waited, and the row would replace one naming a copy that opens. It is
  asked before the decision, which holds the write authority.
- **A format or kind this node does not know is no refusal for good**
  (`ErrUnknownFormat`): it is a newer build's, whose node applies it.

**What a take left out is a row a take, not one a set.** The next apply used to
replace or clear it, which was enough while the run's record said the same. A
late take's run is gone, so its row is the only word of what became of it. The
row is keyed by the take's operation, so a record applied twice writes one, and
an apply asked again answers its own. A set keeps the newest 64, twice the
captures that may wait for it: a queue dropped at once stays read until as many
takes again have left something out.

A take that left nothing out writes an empty row, only where the set lists
others and only while it is the newest: a reader then knows that what is listed
is past. It counts for no bound and the next take drops it. A take that changed
nothing either goes on no log, so it says nothing of the ones before.

**A job has one row, its last take's.** Two takes of one job share its launch's
instant and its turn, so the later drops the earlier's row, though it leaves
nothing out itself. A final take that found nothing changed goes on the log only
where an earlier read of its job had named files. What it costs: where the first
take ran past the horizon and the second was minted afresh, or a node stops
between the run's record and the log, the earlier row stands beside the later.
So it does where no node could apply the second and it may not wait either.

**The seat's page says a file and reason once**, with how many takes left it out
and the last one's turn, however many rows name it: a database its harness can
never carry would else bury a change that was lost. Its instant is the apply's,
which may be days after the run.

## Amendment: a capture no node applied waits in the coordination store

A company may run a single data node, and a run can end on a node that holds
none. With no data node serving, or one not yet upgraded, a take had nowhere to
go and its memory was lost. It is now sealed and filed in the coordination
store, the one store every node reaches without a data node.

**Applied under the take's own operation, late, in the order taken**, by any
node that launches or takes from the seat, by the maintenance duty, and by every
node's own turn at what has waited an hour: the duty's holder may lack a key
another node has. Nothing excludes two of them: the operation makes the second write the first's. The
order is the instant of filing, never earlier than what already waits, so one
node's slow clock does not reorder a seat's captures. An entry that cannot be
ended yet holds up those behind it: applied after them, it would lose to them what
both changed. **One no live node opens is passed**, a day old and found so for an
hour, and goes on waiting. Applied after all, it takes no change from a later one
and only loses to it. In a full set its files its harness never loads take no room
of one written since, and its loaded ones do, as in order. Held behind it, a seat would learn nothing for the 29 days,
and with a database in it each later take's own would be left out as changed.
A record that does not read is not among them: nothing will ever apply it. While
a fleet mixes builds, a node of one without this queue takes from the seat
without looking at it, so its newer text may land first, which the older,
applied late, leaves standing.

**Every end is on the log, then on the run's record, then the entry goes**, and
each step may be made again. A capture never to be applied is an apply of no
file naming each, under an operation of its own that yields to the take's: had
the take landed unseen, saying its files were dropped would be false. A key the
node lacks is no such end, since another may hold it: a node ends one early only
for room, where its own seat's next must wait and would be refused at the seat's
bound or the company's, its end lets that one in, and every live node's status
record says it cannot open it. A node that says nothing counts as one that can. An hour of
finding it so is asked beside a day's age, since an upgrade or an outage may have
held everything for that day. An entry
whose take has not yet marked the run stays, ended, until it has, or that mark
would say for good that something waits.

**A launch lays what still waits over the set it restores**, on the box's copy
alone, by the planner its drain will apply it by, so the seat's next run knows
what its last ones learned and its own changes rest on that. A capture that does
not open there is passed and the rest are laid: what it and a later run both
changed is named for the later one, as it is where nothing is laid, so passing
one costs nothing that laying nothing keeps. The price is a laid capture that
never lands (it expired, or its object is gone): a whole file or database the run
changed on top of it is then named as changed meanwhile, where over the stored
one it would have been kept. The set and the instants it is judged by are two
reads, since the set's answer has no room for both, and an overlay is made only
where they show one state.

**Past a bound the newest is refused**, named on its own run as it ends, except
where its seat's own that no live node opens make the room.
Dropping the oldest would lose what its run was told waits. The bounds are what
the coordination store can give up without failing the leases and run records it
holds beside them.

**A database waits as its object, named by the entry's head**, which the
collector reads (ADR-0206). Past `objstore.RecordWithin` no row may name that
key (ADR-0027), so a drain first copies the object to a fresh key and writes the
entry that names it.

**Refused:**

- **The node's own disk.** The box's node is often the one that goes, and
  another node's launch could not read it.
- **Leaving the box up until a data node serves.** A box is a run's cost and a
  seat's slot, and its host is lost as easily.
- **An object per capture with no record.** The order, the run and the bound
  would each need a listing of the object store, which the collector would
  empty a day later.

## Amendment: a run's notes are saved as it writes them, and its agent merges

A seat's runs overlap. Taken only at a run's end, what one learned reached none
that started meanwhile, and where two changed one note the later text was named
as left out and lost. So a harness that can call out as it works saves its notes
then, and a text no run has merged is kept.

**A save is judged against what its job saved last**, kept in the set's log by
the job's launch, not against what the launch restored: another run's entries
are merged in the set alone, so against the launch's copy a job would meet its
own earlier text as another run's. The final take is judged the same way and
ends the copies, so a job whose saves never landed loses nothing.

**What was applied first stands, and the agent merges.** It wrote one of the two
texts and can read the other, where the engine would only join lines. Its own
text is kept beside the set until its note, written having seen the other, takes
the place of exactly the text it was handed. What it leaves unmerged, the seat's
next runs are handed, a few at most, and then a person's page alone.

**Who deleted a note decides what becomes of a run's text of it.** A person's
delete stands: the text is kept nowhere, or the next run would be handed what
they deleted. Another run often deletes a note whose text it moved, so there the
text is kept and handed over with the deletion said. The set keeps each person's
delete by its position in the log, past another run's writing the file again and
up to the removals' horizon. A run that had the note before that position, from its
launch or a save of its own, is held back at the path until its agent, told of that
very delete, writes there again; judged by what is stored there alone, a stale copy
would come back as soon as anybody wrote a new note. One that never had it keeps its
own note of that name: the person deleted another, and a run's own knowledge lost
without a word is the worse mistake. Past the horizon a delete counts as
a run's: a text too many costs less than one lost.

**A text is refused once.** The job's copy keeps which, so a person's delete of
it from beside the set is not undone by the job's next save.

**Nothing goes before what may hold it.** A removal, the index, a run's own older
text of a note, and the word that a text is merged wait for every changed note,
since an agent moves text between notes and the log would else have it in none.

**A line an index lost while its run works, or as it was cut off, stays while
its note does**: a rewrite half done reads as a removal. The job's copy goes on
naming the line, so the take of a run that ended by itself removes it.

**Refused:**

- **A lock on a note while a run has it.** A run lasts hours, and its harness
  writes the file with no word to anybody.
- **The engine merging texts.** Two paragraphs saying opposite things have no
  merge but their reader's.
- **Saving on a clock.** A hook after a batch of tool calls sees each write once
  and costs a run that writes nothing no request.

## Amendment: a harness's own folder is the seat's

What a harness writes for itself is its configuration as well as its memory: a
subagent, a command, a hook's script, its CLAUDE.md. On a person's machine that
lasts, and with a box that goes it did not. So a harness's folder is the seat's,
Claude Code's `~/.claude` first: a scope around the others, of kind `config`.
Each file is kept, listed and deleted as a note is, by the turn that wrote it,
since **what one run writes there, every later one runs with**, and a person has
to be able to find it and take it out.

**The folder is told by what is not the seat's in it.** A harness finds most
files by where they lie, and a run names a hook's script as it likes, so a list
of what to keep would lose the script the kept hook calls. What is left out is
what the vendor's own runner leaves out of the folder it seeds a session with,
measured and committed as a fixture: sign-ins, sessions, caches, logs, the state
of the machine.

**So is the folder it reads where a run starts**, with the instructions and the
servers beside it: Claude Code puts what it makes for a project there by default, and
a box's workspace goes with the box. The rest of the workspace is a run's work. What
the harness keeps there for itself is told by its own list, what it has git ignore in a
project. Where the workspace is itself a repository's checkout all of it is the
repository's, kept by its commits, as in the vendor's own cloud: carried, a seat's
configuration would go into a commit by `git add -A`, and a colleague's change to the
repository's would be undone by the seat's older copy. A harness that looks above the
directory it starts in reads the same files in the home, which are the seat's in any box.

**It costs nothing but itself.** The harness works in the folder whether or not
the seat's files are there. So one that is a link, or holds more than a launch
lists, is left alone and named, where any other shared directory fails the launch
or costs the box; no file of it that was not kept holds back what the turn
removed; and its files take half of the set at most, or three quarters with the
seat's skills, so what one command installs leaves the notes their room.

**A skill a run linked in is taken as the files behind the link.** An installer
keeps a skill once and links it into each harness's folder, so to pass a link over
is to lose what the run installed. Only a take reads through one, and only where it
leads to files that may be the seat's: not into a repository's checkout, out of the
home, or to a harness's own files. A stored file has no link, so every later box has
the skill as a directory.

**A file with a secret in it is kept nowhere**, where a note is kept redacted. A
script or a definition with a word missing fails in every later run.

**The settings are kept one at a time.** One file holds what several runs set and,
in a box, what its image brought. So a launch lays the seat's settings over the
setup's and a take parts them again: two runs each land their own, a person deletes
one hook alone, and what an image changes in its own reaches a seat that has some.

**No setting decides what a launch gives its run**, as in a session of Claude
Code's own cloud, where the launch's environment takes precedence over a settings
file's. Kept, one would start every later run by another model or sign-in than its
entry's, or without its tools. Each launch judges the stored ones again, since what
a launch gives is its own to change: one it decides itself is withheld and stays.
Which those are is measured, each setting alone in a run of the oldest release and the
newest, and one is judged under every name its harness still takes it by. One that changes
only the harness's own tools is the seat's to make, as a person's is theirs. And where a
launch refuses a box whose own settings take from a run what it works by, as OpenCode's does,
the seat's are held to the same judgement: a person mends such a box, and nobody would mend
the seat's, which are in every one.

**Of a plugin the settings are kept, and its files are fetched again.** On a person's
machine both last, and a new box has neither. The settings say which plugins there are
and where each comes from, so each launch has the harness fetch what is missing before
its first request, as its vendor's cloud has a person's plugins in every session. Of one
that then did not load the run's transcript says so, since the harness goes on without it.
Codex brings a plugin it has up to date beside the session, taking the old one's folder
from under it, so there each launch has that done first as well. And no plugin ends a
seat's every later run: Codex starts no session where a tool server that a plugin requires
does not start, so the launch tries such a server and has the run go without one that fails.
One a run wrote itself no marketplace elsewhere has. Its files are the seat's where they lie in
a folder that is, and the run has the plugin as that folder holds it: Codex would go on by the
copy it once made, in a kept box past a person's deleting the files.

**Of a Qwen Code extension its install record is kept**, no setting saying where one is from:
the record beside its files does. So a directory whose record names a source to fetch it from is
a package: the set holds of it what names that source, a take reads none of the rest, and a box
that holds the record alone has its Qwen Code install the extension before the run starts, in a
home of its own, since Qwen Code refuses one whose record stands in the seat's. In a kept box a
package stands for as long as the seat has its record. And as Qwen Code 0.35.1 starts with no
two extensions of one name, two that two runs at once left are both the seat's, and each run has
one.

**A setting the harness can't read is not kept.** Claude Code drops the whole file
for one, the image's settings with it, and tells the run nothing. Which those are
only the release in the box knows, so the take asks it, about the seat's settings
alone and in a home of their own. So it is with a file the harness drops others for:
one rules file Codex can't read costs a run every command rule, its company's too.
Codex and Qwen Code start nothing at all for one setting they can't read. So there a
launch asks as well: once a release stops reading what an earlier one read, no later run
of the seat would start, and none could take the setting out. OpenCode drops such a setting
alone, but answers nothing before it has started each plugin and looked in each place for
skills that its settings name. So of those a take and a launch ask it.

**Codex's `~/.codex` is the second such folder**, with the skills it reads in
`~/.agents`. Its vendor publishes no list of what a session's folder is seeded with, so
what is the program's own there was read in its source, held to a real run and committed
as a fixture. A name that means nothing to anybody is kept, as Claude Code's is.

**Qwen Code's `~/.qwen` is the third**, its program's own names found as Codex's were. The
skills its review makes where a run starts are the seat's in a repository's checkout too, as
the review writes them nowhere else, and they keep their curator: without its record of when
each was last used, or with files that look new in every box, a skill no run uses would be
offered for good, where a person's machine has it archived after 90 days.

**OpenCode's `~/.config/opencode` is the fourth**, with `~/.opencode`, the `.opencode` a run
starts beside and what OpenCode reads next to the three, its program's own names read in its
source. A plugin there is code that OpenCode runs as it starts, and OpenCode answers nothing
before every plugin is ready. So one that never is, or that takes the place of something the
launch gives, would cost the seat every later run, where any other bad file costs itself. Only
the OpenCode in the box can say that of a plugin. So a take has it load what the run left and
judges the answer as a launch would, and a launch lays the seat's files before it asks the same:
a stored one that stands in a run's way is refused by name, never met as a run that says
nothing. The memory OpenCode keeps of its own, where a seat has switched it on, is a folder
beside these. The day it was last tidied up is not kept: OpenCode holds that with the
conversations it reads for it, in its database, and a new box has neither.

**Copilot CLI's `~/.copilot` is the fifth**, beside the memory GitHub keeps for it, its
program's own names found in what it asked for there and read in its package. A bad file
costs itself, so a take asks the box nothing of one. A hook or an extension that refuses a run
or holds it is the seat's all the same: each later run says so, and a person deletes it. Of
where a run starts, only what Copilot loads of a directory nobody trusts is the seat's, since
no launch trusts that one.

**A skill's name is one across the folders its harness reads.** A harness that reads
several starts the first skill it lists by a name, so a seat's in one could stand in for
the launch's in another. It is not the seat's under such a name, wherever it lies.

**Of a file that holds more than the seat's, the seat keeps a part.** Claude Code has
the MCP servers somebody added in its state, with an account, the machine's ids and
what it has asked and shown. So those servers are taken out of it, one at a time as
the settings are, and put into it as the box has it, and nothing else of it is stored.
Its vendor's runner seeds a session with that member of the file and no other.

**A settings file its launch writes into is read once it is the home's again.** A run's
Codex works on one file, so its launch lays the seat's part in the home's own, makes the
run's of that and holds the home's until the run is over. Read before that, the file would
give the seat the run's own server, its address and its instructions as settings of the
seat's. So a take reads the home's own, what the run changed merged into it, puts it back
first where a run was killed, and takes nothing of it while a run still has it.

**A kept hook runs, though nobody confirmed it.** Codex runs a hook only once a person has
trusted it on its own screens, and says nothing of one it leaves out. A run has nobody
there, and Claude Code runs a seat's kept hooks unasked. So each launch has Codex trust every
hook it finds, the image's too, for its run alone, and a person finds the seat's under
**Memory**. One of them may refuse a brief or a note, or stop the run. Codex tells that to a
client of the thread alone, so the run has one there, and its failure or its report names the
hook.

**So is the directory a run starts in trusted by its launch.** Codex loads the settings,
subagents, hooks and command rules of a directory once a person said they trust it. Claude
Code loads the same with nobody asked in a run, and what lies in a box's workspace is the
seat's or its image's. So the launch says it, for its run alone, and only where that costs the
run nothing: not where Codex can't read what lies there, nor where a setting there stands in
the place of the run's own instructions or changes a server it is given, since Codex ranks
that file over the one its launch writes into. A repository's checkout is not the launch's to
vouch for ([ADR-0215](0215-a-repositorys-harness-config-loads-only-at-the-digest-its-seat-trusted.md)),
and what the box's home says of a directory stands. Qwen Code runs the hooks of a
directory's settings only once somebody trusts it, and loads the rest of it unasked. So its
launch says it too, for its run alone and where it starts in no checkout, and of the whole box:
told which one directory is trusted, a `qwen` the run starts itself in another is refused its tools.

**Refused:**

- **The folder as one archive**, as the vendor's runner copies a host's: two runs
  of a seat overlap, and the second would put back what the first removed.
- **Carrying what a program fetched there.** One `node_modules` holds more files
  than a set does, and the program fetches it again.
- **Keeping the files of a plugin beside its settings.** A marketplace is a repository,
  33 MB for the vendor's own, which the set has no room for, and a copy would stay at the
  release it was taken at; so would an extension's.
- **Keeping what a plugin puts in its data folder.** Claude Code gives it that for
  packages and caches it can make again, and one that finds its own mark there and
  not its packages does not fetch them.
- **Keeping an installer's directory and its links as they are.** A link is a path
  of one box, and the installer's directory is shared by every harness in it.
- **The settings file whole.** The image's settings would become the seat's and
  outlive the image, and a run would put back the hook another one took out.
- **A list of the settings to keep.** Each release adds some, and a person's
  machine keeps them all. What is named is what decides a launch.
- **Handing the kept servers over with the run's own** (`--mcp-config`). A run could
  neither list one nor take it out, and one it changed would stand twice.
- **Moving what a run wrote for the project into the home.** A subagent of the
  project's holds over the home's of its name, and the home's settings reach a run
  that starts in a checkout, where the project's do not. Moved, each would mean
  something else in the next run.
- **Asking a person before a file is kept.** On their own machine nobody asks,
  and what it could do is held by the box it runs in.
- **Writing the trust into the home's settings.** It would be the seat's from then on,
  for a hook that a later run may have changed, whose hash is another, and for a directory
  that may be a repository's checkout by then.

## Amendment: a kept text names no box's home by its path

A `direct` box's home is a directory made with the box, so a path below it is good
for that box alone. Harnesses, installers and models write such paths everywhere:
in a hook's command, a script, a file a CLAUDE.md imports, a note. Kept as they
were, each named a home that was gone in the seat's next box, and nothing said so: a
harness goes on without a hook whose program is missing.

**So a kept text names its box's home `${BOX_HOME}`**, and each launch writes its own
box's in that place: for every harness and in every cell, since the seat's next run
may be in another. The harness reads a path of its own box, a person reads the name,
and a text the run left alone is no change. One that says `${BOX_HOME}` itself is
kept with a mark, so a box is given back exactly what was written.

**Only the seat's texts are converted, as they leave a box and as they enter one.**
What a launch records of the setup's files is of those files as they lie: a box made
again at another home (ADR-0204) holds the same files and that record.

**Refused:**

- **One path for every home.** A `direct` box shares its host's file system with
  others at work beside it, and a mount of its own needs rights the engine may lack.
- **Telling the model to write `~` or `$HOME`.** Programs write these paths too, and a
  harness starts some of what they name with no shell to expand either.
- **Keeping each text's own home beside it, for the next launch to replace.** Two runs'
  copies of one note would differ by it alone, and every merge would read a change.
