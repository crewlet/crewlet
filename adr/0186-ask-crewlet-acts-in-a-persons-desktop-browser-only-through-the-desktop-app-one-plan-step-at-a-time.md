# ADR-0186: Ask Crewlet acts in a person's desktop browser only through the desktop app, one plan step at a time

- **Status:** accepted
- **Authority:** `internal/assistant`
- **Enforced-by:**
  - `internal/assistant.TestBrowserToolsAreOfferedOnlyOnATurnBoundToAPlanStepsScope`
  - `internal/assistant.TestABrowserStepsSitesComeOnlyFromTheVendorsAllowlist`
  - `internal/assistant.TestABrowserCallParksAndGoesToTheTabHoldingItsScope`
  - `internal/assistant.TestPageTextInTheBrowserCannotTriggerAnEngineWrite`
  - `internal/assistant.TestADownloadedFileReachesTheTurnByNameAndNeverItsBytes`
  - `internal/assistant.TestAnUnansweredBrowserCallEndsTheStepAndTheModelGuidesInWords`
  - `internal/assistant/proposal/approval.TestABrowserCallIsClaimedOnceAndItsReportResumesTheTurn`
  - `internal/assistant/proposal/approval.TestAnUnclaimedBrowserCallFailsCleanlyOnceItsWindowCloses`
  - `internal/assistant/proposal/approval.TestAStopTakesBackAnUnclaimedBrowserCall`
  - `internal/assistant/proposal.TestABrowserCallIsRecordedOnlyAsABridgeCallInItsScope`
  - `internal/assistant/catalog.TestABrowserStepNeverTakesAnAddressACredentialOrTheScope`
  - `internal/outside.TestABrowserStepsSitesAreTheVendorsOwnHosts`
  - `internal/outside.TestAModulesStepIsWorkedOnlyWhereItsInstallSaid`
  - `internal/assistant.TestAModulesWordsReachTheModelOnlyAsItsAuthors`
  - `internal/assistant/plan.TestAModulesSentencesAreFencedWhereverAPlanIsTold`
  - `internal/assistant/plan.TestAModulesSentencesAreWorkedInOneRun`
  - `internal/assistant.TestASecondRunOfAModulesStepLooksForWhatTheFirstMade`
  - `internal/assistant.TestAGoalPlansFileGoesToTheAgentsOwnForm`
  - `internal/assistantdomain.TestTheBackstopNominatesATurnWhoseBrowserCallNoTabClaimed`
  - `internal/assistantdomain.TestAnAnsweredBrowserCallNeverHoldsItsTurn`
  - `internal/assistantdomain.TestTheBackstopNominatesExactlyTheTurnsLapsedCloses`
  - `internal/assistant/evals.TestTheTwinHoldsATurnExactlyWhileLapsedSaysItWaits`
  - `internal/assistant.TestTheStepEndsWhereverTheTabLetsGoOfItsScope`
  - `internal/assistant/wire.TestTheTabEndsABrowserStepOnTheEnginesEndingCodes`
  - `internal/assistant.TestABoundTurnKeepsItsStepAcrossResumesUpToItsCallBudget`
  - `internal/assistantdomain.TestTheAssistantDomainIsACertifiedDomain`
  - `internal/assistantdomain.TestATurnNamesThePlanStepItWorkedInABrowser`
  - `internal/assistant.TestABrowserStepIsDoneOnlyOnAnEndTheEngineValidated`
  - `internal/assistant.TestAnAnswerLeavingItsBrowserStepOpenIsSentBack`
  - `internal/assistant.TestTheDesktopHintChangesTheWordsAndNeverOffersABrowserTool`
  - `internal/assistant.TestAReplacedPlanIsNotWorkedInTheBrowser`
  - `internal/assistant.TestAGuidedPlanBindsNoBrowserStep`
  - `internal/assistant.TestGuideMeEndsABrowserRunInProgress`
  - `internal/assistant.TestASegmentResumedOnAGuidedPlanIsOfferedNoBrowser`
  - `internal/assistant.TestAStepTheAppDeniesIsToldAsAHandOffCue`
  - `internal/assistant.TestReopeningAStepClearsWhatThePlanRecordedOfItAndEveryLaterStep`
  - `internal/assistant.TestReopeningAStepEndsARunOfThePlanInProgress`
  - `internal/assistant.TestAQuestionToDoAStepAgainReopensItThroughThePersonsOwnMove`
  - `internal/assistant.TestATurnHoldingOutsideTextNeverReopensAStep`
  - `internal/assistant.TestPlanReopenIsOfferedOnlyOnAQuestionWithADoneStep`
  - `internal/assistant/plan.TestAReopenClearsOnlyWhatThePlanRecordedFromTheStepOn`
  - `internal/assistant.TestALateRunEndNeverLandsOnAReopenedStep`
  - `internal/assistant.TestAReopenKeepsTheGapBetweenChecks`
  - `internal/assistant.TestAResumedSegmentIsNeverOfferedPlanReopen`
  - `internal/assistant.TestAPlanWrittenAfterOutsideTextTaintsTheTurnsItIsToldTo`
  - `internal/assistant.TestAPlansTaintLabelsALaterTurnWithoutThePageRule`
  - `internal/assistant.TestAPlanATurnNamesLabelsItWhicheverPlanIsOnTheCard`
  - `internal/assistant.TestAPlanStepsRunIsLabelledByItsPlan`
  - `internal/assistant/plan.TestACardsReopenableMarksAreItsOwn`
  - `internal/assistant/plan.TestAStepsMarksLastAsLongAsThePlanNamesIt`
  - `internal/assistant/plan.TestADroppedStepsIDIsNeverNamedAgain`
  - `internal/assistant.TestEveryMoveOfAGoalPlanPrunesItsMarks`
  - `internal/assistant.TestATurnToldAShapedPlanMidTurnReopensNothing`
  - `internal/assistant.TestARevisionOfAShapedPlanLabelsItsTurn`
  - `internal/assistant/plan.TestAGoalPlansBrowserStepHandsItsFileToTheStepWhosePageTakesIt`
  - `internal/assistant.TestTheModelIsToldWhereAStepsDownloadedFileIs`
  - `internal/assistant.TestABrowserRunsRowsSayWhatEachCallDid`
  - `internal/assistant.TestABrowserStepBindsOnlyOnAPlanThePersonStarted`
  - `internal/api/setupapi.TestAnAgentsKeyIsSavedOnlyFromThePersonsOwnSession`
  - `internal/assistant/plan.TestAStepIsWatchedOnlyWhereThePlanCanSeeItDone`
  - `internal/assistant/plan.TestThePlanTheModelReadsCarriesEachVerifyAndWhoSavesTheKey`
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`a step's action runs once, and again only at a press of the person's for that step`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a key step waits for Continue on a plan drawn running, and again when a turn reopens it`)
  - `internal/assistant/plan.TestATaintOutlivesAnyLaterRevision`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a revision naming another agent saves no key the app holds for the first`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a step the model made current again after a later press waits for Continue`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`after one choice the plan starts the browser step, saves the key and checks the result`)
  - `internal/assistant.TestAStepTheModelReopenedWaitsForThePersonsPress`
  - `internal/assistant.TestARevisionAfterTheChoiceWaitsForThePersonsPress`
  - `internal/assistant.TestAStepBeingWorkedInTheBrowserBindsNoSecondRun`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a browser step a later revision adds waits for the person's press`)
  - `dashboard/src/app/assistant/chunk/session.test.ts` (`a question asked while the app holds a downloaded key carries neither the key nor its name`)
  - `internal/assistant/plan.TestAHeldChangeStepWaitsForThePersonsPrepare`
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`only a press on the step itself lifts the engine's hold, and a new revision forgets asks`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a Do it again press does not start a step a later revision changed`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a key step the engine holds for a press saves nothing on a press that predates the mark`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a press made before Walk me through it saves no key once the plan runs again from elsewhere`)
  - `internal/assistant.TestAMoveDecidesOnThePlanAsStored`
  - `internal/assistant.TestAChoiceOfModeNamesTheRevisionItWasMadeOn`
  - `internal/assistant.TestARevisionHoldsWhatItChangedOnAPlanChosenMeanwhile`
  - `internal/assistant.TestDoPlanStepRefusesAStepHeldForThePersonsPress`
  - `internal/assistant.TestEachRevisionOfAPlanIsRecordedUnderItsOwnOperation`
  - `internal/assistant.TestARevisionWhoseCardWasNotRecordedLeavesThePlanAsAReloadReadsIt`
  - `internal/assistantdomain.TestAPlanMoveThatRefusesRecordsNothing`
  - `internal/assistant.TestAStepHeldForThePersonsPressBindsNoBrowserRunUntilTheirContinue`
  - `internal/assistant.TestAMoveReadOnAnOlderRevisionKeepsANewerRevisionsHold`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`Continue on a held step begins the browser step only once the engine took the press`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`Prepare on a change a revision added after the choice lifts the hold before asking`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`the plan starts at the person's choice, and Let Ask Crewlet do it starts the vendor step at once`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`Change reopens the two ways, and the way already recorded sends nothing`)
  - `internal/assistant.TestATaintedPlanIsTakenAsChosenAndALaterRevisionsChangeWaits`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`after the choice, a tainted plan's key step after a browser step saves with no press`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a key step a revision written after outside text changed after the choice waits for Continue`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`before the choice a plan says whose words wrote it and where each key goes, and the record keeps it`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a press begun before a new revision was drawn makes no choice`)
  - `internal/assistant/plan.TestAReorderThatRepointsAKeyIsAChange`
  - `internal/api/assistantapi.TestTheModeRouteChoosesOnTheRevisionItsBodyNames`
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`a step this view saw the engine hold waits for a press on it, whatever a later answer says`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a Do it again on an earlier step does not start a later step the engine held`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a check sent before Stop and answered at its version keeps the card stopped`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a switch to Walk me through it while the key is being saved saves nothing`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`Prepare on a change step the engine holds lifts the hold before asking`)
  - `internal/assistant.TestABrowserStepWhoseGoalAlreadyHoldsIsAlreadySoAndThePlanMovesOn`
  - `internal/assistant.TestAStepThatBringsAFileIsDecidedByWhetherOneCame`
  - `internal/assistant.TestARunsLineIsRecordedAsOnePlainLine`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a browser step its run found already so reads Already so, and the plan goes on by itself`)
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`the runner works each step, watches it, or says why it waits`)
  - `internal/assistant.TestARunThatFindsALaterStepUnneededDropsItAndThePlanFinishesWithNoPress`
  - `internal/assistant.TestARunThatFindsANewStepNeededAddsItAndItWaitsForContinue`
  - `internal/assistant.TestAdjustPlanIsOfferedOnlyToAGoalPlanStepsRun`
  - `internal/assistant.TestARunAdjustsItsPlanAtMostThreeTimesAcrossItsSegments`
  - `internal/assistant/plan.TestAnAdjustmentChangesOnlyLaterWorkAndAFilesDestinationIsPartOfAStep`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a run's adjustment says what it was updated after, goes on past a drop, and holds what it added`)
  - `dashboard/src/app/assistant/chunk/Thread.test.tsx` (`a live run that adjusted its plan is drawn in the revised card's step, with every drop's reason`)
  - `internal/assistant/plan.TestARunDropsOnlyAStepItsOwnOutcomeCouldHaveFinished`
  - `internal/assistant/plan.TestTheStepsDroppedSinceTheChoiceStayListedWithTheirReasons`
  - `internal/assistant.TestAHeldStepIsNeverReadDoneInPlaceUntilThePersonsPress`
  - `internal/assistant.TestARetriedRunReadsThePageAfreshNotAnEarlierRunsWords`
  - `internal/assistant.TestAFirstRunIsToldNoEarlierRun`
  - `internal/assistant.TestARetriedRunsAddedStepStillWaitsForContinue`
  - `internal/assistant.TestAPlansCheckIsSaidInWordsBuiltFromItsFields`
  - `internal/assistant.TestAPlansCheckIsRecordedInWordsNotItsPath`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a run's end shows no warning and none of its words before the engine's record`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a run the plan holds no record of says nothing of its end, and the step offers its press`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a step made current again shows its earlier run's words nowhere and waits for Continue`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a run stopped or ended on an error is said as stopped, in the dashboard's words`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a plan's caution is said once above its steps, and each step it covers is tagged beside any hold line`)
  - `internal/assistant.TestAnEarlierRunLeftOutKeepsTheSummaryInLine`
  - `internal/check.TestAWatchIsSaidInTheEnginesOwnWords`
  - `dashboard/src/app/assistant/chunk/browserActions.test.ts` (`a report whose answer was lost keeps the step's scope for the turn's next read, and the resumed turn's next call runs in it`)
  - `dashboard/src/app/assistant/chunk/session.test.ts` (`a step's scope whose report nobody answered ends once the turn's next read shows the turn where the call left it, and not while that read gets no answer`)
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`no step a running plan reaches is handed back with the person's buttons`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`an agent's goal goes on past the setup to its own row, every step worked by the plan`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`walked through, a step its run did is checked on its own, and only a step done by hand asks the person's word`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a step read in place is read again on its own, and nothing checks it`)
  - `dashboard/src/app/assistant/chunk/Thread.test.tsx` (`a stopped turn says why it stopped and what picks it up`)
  - `internal/assistant/plan.TestASetupPlanCarriesTheSeatGoalToTheEnd`
  - `internal/assistant/plan.TestASeatGoalWithNoLevelAsksForIt`
  - `internal/assistant/plan.TestNoStepTheEngineSeesIsThePersonsWord`
  - `internal/assistant/plan.TestABrowserRunNeverFinishesAStepItsCheckDecides`
  - `internal/assistant.TestAnAgentsGoalIsBoundByTheEngine`
  - `internal/assistant.TestAnAgentsGoalRevisesTheIntegrationsRunningPlan`
  - `internal/assistant.TestASeatStepsRunEntersTheEnginesValuesWhateverThePageSays`
  - `internal/api/setupapi.TestTheCompanyReaderIsCheckedByItsOwnListing`
  - `internal/seataccess.TestALaneViewSaysWhyItIsNotInSync`
  - `internal/assistant/plan.TestASeatGoalsStepsInheritNothingFromAnotherGoal`
  - `internal/assistant.TestASeatGoalsRevisionWithdrawsTheProposalOfEveryStepItReplaced`
  - `internal/assistant.TestASeatGoalsRevisionReadsAnAppliedProposalFromTheSeat`
  - `internal/assistant.TestASeatsInviteRunStandsUntilCrewletsReadAfterItRefutesIt`
  - `internal/assistant.TestASeatStepsRunIsToldTheVendorsRefusalOnlyAsTheVendors`
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`a run a check since refuted runs once more by itself, then is asked about`)
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`a step no check confirms within the window is asked about, and still watched`)
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`a watch is timed from its first look, per run`)
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`a run again and a question are claimed once for the run they follow`)
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`an agent's identity is read at the vendor once per run in this tab, across a reload`)
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`a seat goal's revised steps are new steps to the runner`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a refuted invite runs once more by itself, then the person is asked, and Try again runs it`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a card drawn again never reads the agent's identity at the vendor again by itself`)
  - `internal/assistant.TestAStepItsCheckReadsDoneBindsNoBrowserRun`
  - `internal/assistant.TestARunIsToldWhatCrewletsCheckReadBeforeIt`
  - `internal/assistant.TestAStepItsCheckReadsOnItsWayBindsNoBrowserRun`
  - `internal/assistant.TestAnActAfterAFailedActWaitsForARead`
  - `internal/assistant.TestAnActAfterACancelledActWaitsForARead`
  - `internal/assistant.TestARetryIsToldWhichOfTheLastRunsActsWereTaken`
  - `internal/assistant.TestARetryToldItsEarlierActsIsNotDoneWithoutAReadOfItsOwn`
  - `internal/assistant.TestARetryIsNotToldAnActRefusedBeforeSendingMayHaveBeenTaken`
  - `internal/assistant/wire.TestTheDashboardBoundsTheAssistantAtTheEnginesLimits`
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`a vendor step its check reads is checked before its browser run`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a vendor step its check reads %s is checked before its browser run begins`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`the runner starts its browser run and its question only once the answer under way has ended`)
  - `dashboard/src/app/assistant/chunk/planRunner.test.ts` (`every act that starts an answer waits on one under way, and saving a key does not`)
  - `internal/assistant/plan.TestAConnectionListingTheSameAppsInAnotherOrderKeepsTheSeatsProposal`
  - `internal/assistant.TestASummaryNeverCarriesARunsConclusion`
  - `internal/assistant.TestARetryReadsTheLedgerAndNeverTheEarlierRunsWords`
  - `internal/assistant.TestAPlanStepsRunsLeaveThePersonsExchangesInTheWindow`
  - `internal/assistant.TestAPlanStepsRunIsNeverOfferedRecall`
  - `internal/assistant.TestTwoTabsNeverBothTakeAStepsAct`
  - `internal/assistant.TestAClaimStandsAcrossAReloadUntilThePersonsPress`
  - `internal/assistant.TestAHeldStepTakesNoClaimUntilThePersonsPress`
  - `internal/assistant.TestAClaimHandedBackIsTakenAgain`
  - `internal/assistant/plan.TestAPlanKeepsAClaimOnlyForAStepStillToDo`
  - `internal/assistant.TestAPlanStepsQuestionIsTheEnginesAndNeverThePersonsWords`
  - `internal/assistant.TestAPlanStepRequestBindsOnlyAStepItsActFits`
  - `internal/assistant.TestAPlanStepsPrepareEndsInThatStepsProposal`
  - `internal/assistant.TestThePlansOwnQuestionsNameNothingOfThePersons`
  - `internal/assistant/wire.TestAClaimAndAPlanStepRequestNameOnlyWhatTheEngineKnows`
  - `internal/assistant/wire.TestTheDashboardShowsAPlansQuestionInTheEnginesWords`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a reload goes on with the plan the person let Ask Crewlet do, and never starts a step twice`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`two tabs never both start a step: the second is refused its claim and starts nothing`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a plan's question turned away for an answer still running is asked again once the answer ends`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a plan's question turned away twice with no answer in view waits for Try again`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a held step and a key's save still wait for a press after a reload`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a plan of every kind of step finishes with no press but the person's consents`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a browser step turned away for an answer still running starts again once the answer ends`)
  - `cmd/crewlet.TestTheShippedAssistantEvalSuitePasses`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a claim drawn before its hand-back does not hold the retry back`)
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a vendor step with a check is checked, then its browser run is claimed and starts`)
  - `internal/assistant.TestAPlanThePersonAskedToBeDoneStartsAtOnce`
  - `internal/assistant.TestARunNotThePersonsOwnInTheDesktopAppWaitsForTheirChoice`
  - `internal/assistant.TestAPlansOwnQuestionNeverStartsAPlan`
  - `internal/assistant.TestAResumedSegmentNeverStartsAPlan`
  - `internal/assistantdomain.TestAnAnswerNamesTheOutsideTextItWasWrittenAfter`
  - `internal/assistant.TestATurnIsToldOfOutsideTextItsHistoryCarries`
  - `internal/assistant.TestWordsTheHistoryCarriesAfterOutsideTextNeverStartAPlan`
  - `internal/assistant.TestPlanReopenIsNeverOfferedAfterAnAnswerWrittenAfterOutsideText`
  - `internal/assistant.TestAQuestionACardOfferedNeverStartsAPlan`
  - `internal/assistant.TestACardsQuestionIsNeverThePersonsOwnWords`
  - `dashboard/src/app/assistant/chunk/cards.test.tsx` (`a card that moved offers Prepare it again, which asks for the change afresh`)
  - `internal/assistant.TestOneQuestionStartsOnePlan`
  - `internal/assistant.TestAPersonAskingToDoAFailedStepMovesThePlanFromTheChat`
  - `internal/assistant.TestThePlansOwnQuestionNeverMovesThePlan`
  - `internal/assistant.TestAPlansOwnBrowserRunNeverMovesThePlan`
  - `internal/assistant.TestEachPlanMoveFromTheChatIsThePersonsPress`
  - `internal/assistant/plan.TestWhereTheChatMovesThePlanItsWordsNameTheMove`
  - `internal/assistant.TestAMoveFromTheWebDashboardSaysWhatThePersonCanDo`
  - `internal/assistant.TestATurnHoldingOutsideTextNeverMovesThePlan`
  - `internal/assistant.TestAPlanWrittenAfterOutsideTextMovesFromTheChatOnlyOnceStarted`
  - `internal/assistant.TestAfterOutsideTextTheChatMovesOnlyThePlanThePersonStarted`
  - `internal/assistant.TestAfterOutsideTextAStepARevisionAddedWaitsForThePersonsPress`
  - `internal/assistant.TestAQuestionACardOfferedNeverMovesThePlan`
  - `internal/assistant.TestTheChatsReachOverAPlanIsThePersonsWordsAndWhatReachedThem`
  - `internal/assistant.TestTheSamePlansMovesAreHeldToThePlanThePersonStarted`
  - `internal/assistant.TestARevisionWhoseHoldDidNotRecordWaitsForThePersonsPress`
  - `internal/assistant.TestAMoveIsRefusedOnTheOriginTheTurnsRowRecords`
  - `internal/assistant.TestARunAfterAContradictedRunLooksForWhy`
  - `internal/assistantdomain.TestATurnNamesThePlanStepItsQuestionAskedAbout`
  - `internal/assistant.TestOneRoundOfAStepIsOneActAcrossThePersonsViews`
  - `internal/assistant.TestTheChatsChoiceNeverSavesAKey`
  - `internal/assistant/plan.TestLetAskCrewletDoItPressesTheStepUnderWay`
  - `dashboard/src/app/assistant/chunk/planCard.test.tsx` (`a press asked in the chat runs the refuted step once, in one view`)
- **Amended-by:** ADR-0187 (a site the person allows, outside a plan step)
- **Tag-status:** unreleased

## The decision

Ask Crewlet works an outside step of a plan (ADR-0183, ADR-0184) in the
browser the Crewlet desktop app shows beside the dashboard, and nowhere else.
The engine never drives a browser itself; the desktop app's bridge is the
only way in, and its own approvals, drawn by the app and never by a page, are
the person's say over every risky step there.

- **One plan, started by the person's choice; one step at a time.** A plan
  whose steps the browser can work starts at the person's press on one of its
  two ways, buttons that act at once (a radio must not act as the arrow keys
  move its selection), which records how they work it (its first mode move);
  before it no step binds and the card shows no step's action, and after it
  the choice folds to one line saying what was recorded, with Change to open
  the two ways again. With Let Ask Crewlet do it, that press is the start for
  the whole plan, and the engine's record of it arms every view of the plan
  the person opens (a reload, another tab), never only the one it was made
  in: the dashboard's plan runner asks the app for
  each browser step's scope in turn (`browser.begin`, which needs no click in
  the page), and the app's own question before the step starts is the
  person's say over that step; a step whose run is live binds no second one.
  A turn is bound to a browser only by a
  structured request naming a plan card, one outside step on it and the scope
  the app started for it, on a plan proceeded with Let Ask Crewlet do it. The
  engine reads the plan as the person and binds the step itself: its sites
  are the vendor's own hosts (`internal/outside`), at most five, and its first
  page the step's engine-built page, on the conversation's active plan (the
  plan of its newest plan card). An installed module's hosts are those of the
  pages its file names, which the question before the install lists, saying
  that Ask Crewlet may work there; what its file has done there in one go is
  one step, so a run goes from its first page to its last, and one after a run
  that stopped is told to look for what that one made; the words of its steps
  and checks are its author's, so the run reads them fenced and is labelled
  from its start. An answer that is only told the plan reads them fenced too
  and is not labelled, or every module's setup would carry a label that says
  nothing any more: so a change it proposes outside the plan shows no caution
  for them. Only a bound turn is offered the browser tools, the scope is never
  an argument the model sees or writes, and no tool takes an address. A
  question asked from the desktop app may say so, which changes the words the
  model is given about how the plan's steps are worked and never its tools.
- **A browser call is the page's to run.** Each call is a browser-scope
  proposal the turn records and approves itself, sent once the turn has parked
  to the tab holding the scope, which claims it exactly once across tabs
  (ADR-0051's arbitrated claim), runs it through the bridge and reports. The
  report resumes the turn on a grant derived from the reporting request
  (ADR-0050). A call no tab claims within thirty seconds fails: a late claim or
  a tab's word that it cannot run it settles it, and the turn is told in the
  engine's words to guide the person instead. With no tab at all, the call
  stops holding its turn fifteen seconds after its window, and the expiry
  backstop, which runs once a minute, closes the turn 45 to 105 seconds after
  the call was made; a call already answered never holds its turn. A claimed
  call is reported within three minutes (fifteen for a hand-off to the
  person); past that the tab ends the step's scope in the app and reports the
  call `cancelled`. A tab that never reports leaves the backstop to close the
  turn. These windows are elapsed time on the assistant log's clock, which
  stamped the call (ADR-0210). A Stop takes back a call no tab has claimed. A
  turn makes at most sixty browser calls across its resumes, and its model
  reads only the newest page it read.
- **The run is the step's.** The bound turn's record names its plan and step,
  so the drawer draws the run inside that step (its calls, a wait on the
  person, a change it prepares, how it ended), never as a question of the
  person's. A segment that answers while its step is still open is sent back
  once to hand the page over or end the step. How it ended is the engine's
  record alone, never the turn's own words. The step says it is reading
  where the step stands for one plan read after the run's end, never
  longer: until that read is drawn, fails (the card stays as drawn) or is
  dropped by the person's press. A run stopped or ended on an error says
  so, and one the card then holds no record of (a step made current again
  since, an answer that left the step open, or a read that failed) says
  nothing of its end, leaving the step its own press.
- **A step is done only on an end the engine validated.** `browser_end` says
  `done`, `not_done` or `already` with one line, judged on the step's own
  goal (its title and its check, never a later step's work); the engine
  records it on the plan's state. `already` is a goal the run found met on
  the page, so it did nothing: the plan counts the step done and the card
  draws it already so. It rests on what the page showed, so a run that read
  no page in its run is recorded not done. A step that yields a file is decided by the
  evidence alone: done once a file reached the person's tab during the
  run, whatever the model said (the engine's line replaces the model's
  where it overrode it), and not done with "No file came from the browser"
  otherwise, `already` included, since such a step's goal is the file. The
  line is recorded as one plain line: Markdown marks dropped, whitespace
  folded, cut at a word within 200 characters, checked for a credential
  before the cut. Any other ending (a hand-off left, a refusal, a stop, an
  error) leaves the step current, waiting on the person's Try again.
- **Every run decides on the page as it is now, and never on a guess.** A
  run reads the page first and does one thing: ends `already` where it shows
  the goal met (never a step whose goal is its file), does the step's job
  where it does not, adjusts the plan with a one-line reason where it must
  change, or hands the page over or ends `not_done` for something it saw
  block the step, never for a guess about what might happen. A run of a step
  that ran before is told so and how the last run ended, and that the page
  may have changed since; the earlier runs' messages are left blank where
  they stand in its conversation, so what they saw or said is history, not
  a fact about now, and a summary of the conversation's first messages
  still covers exactly those. No summary ever folds in a run's words, a run
  is never offered `read_conversation`, and how each earlier run ended
  reaches it only as the engine recorded it, in the ledger told beside its
  instruction. A run's messages take none of the history's places for the
  person's exchanges, so many runs never push the person's words out. A
  retry loosens nothing: what it adds or changes is held as any run's is.
- **A step is checked before it is worked, and an act is never repeated on
  a guess.** Before a run binds to an outside step with a check, the engine
  runs that check as the person, unless one ran within `wire.PlanCheckGap`,
  and records it; the runner checks such a step before it asks the app for
  a scope, so a step done since asks the person nothing. A step the check
  reads done binds no run, and one on its way at the vendor binds none and
  is watched. Both sides fail the same way: a check that could not read the
  step lets the run start, which decides on the page, and a check move the
  engine refuses (the plan moved on or stopped) starts nothing. The run is
  told what the check read and, on a goal plan, the agent's row as Crewlet
  reads it, as Crewlet's record; page text never decides that a step is
  done. An act the browser never confirmed (`failed`, a cancelled step, no
  report) may have been taken: the run's next act is refused until a read of
  the page answers, and the step's next run is told the last run's acts from
  each row's state and browser refusal code, the unconfirmed one marked (an act the engine refused before sending it is not
  taken) and their control names fenced as the site's at external trust, and
  acts only once it has read the page.
- **A step's check is said in words built from its fields.** The engine
  names what a plan's check read in the person's words (`check.Env.Words`),
  never a route's path: an agent's row at an integration by the agent, the
  vendor and the Agents tab's word for its status, any other read by what its
  route reaches and its field, and a value the model wrote quoted and cut,
  holding only letters, marks, digits, spaces and a key's punctuation, so no
  quote, lookalike or character that draws nothing can close its quotes. A
  name it wrote reads bare only as an ASCII key, becomes words only where the
  engine knows it (a lane in the lane catalog, an integration, a field the
  row's answer type or the probe declares), and is quoted the same way
  otherwise. A watch hands no words and
  keeps the engine's own sentence.
- **The plan adjusts itself to what a run finds.** A run of a goal plan's
  step is told the plan and offered `adjust_plan`, before its
  `browser_end`, with a one-line reason the card draws as "Updated after:
  <reason>": it drops later steps no longer needed, changes a later step,
  or adds steps after one, at most three times across its segments. A run
  is never offered `start_plan` or `revise_plan`, in any segment, since a
  whole new step list could drop, change or re-point its own step. Kept steps are carried exactly as bound, and
  where each browser step's file goes is bound again over the new order,
  so a step whose file now goes elsewhere counts as changed. The run's own
  step, a step that happened and the page that takes their file are never
  dropped or changed, and a setup plan is never adjusted. The adjustment is
  a revision, recorded as one. A run drops with no press only what its own
  outcome could have finished: an outside step with no check that neither
  brings nor takes a file. Every other step (a check, an outside step with
  a check, a change, a setup, a step in Crewlet, a step that brings or takes
  a file) Crewlet decides itself, so a run's drop of it is refused, saying
  what decides it, and it finishes when that reads it done. A step a run
  adds or changes waits for the person's press on a running plan, the card
  saying "Ask Crewlet added (or changed) this step after <reason>",
  whatever the run read (a run that read a page always has, so its revision
  is labelled with that page and every step it adds or changes is held). A
  held step is never done by a read in place (an identity that already
  works) until the person's press lifts the hold. The card lists every step
  dropped since the person's choice, each with the revision and the reason
  that took it out, and the reason is one plain line of at most 160
  characters with no credential. The runner goes on by itself after a drop
  and stops at the first held step.
- **The tab and the engine end a step together.** The step ends on any
  answer to `browser_end` and on a refusal whose code ends the scope
  (`unavailable`, `cancelled`, the dashboard's `ASSISTANT_BROWSER_ENDING_CODES`):
  the tab ends the scope in the app and lets it go, and the engine offers no
  browser tool after it. The tab also ends a step's scope when the turn is
  refused, when it leaves the step's conversation or a newer turn takes the
  step's place, when the engine refuses its report, and when it sees the
  turn end in any way; a call for a scope it saw end is answered as over. A
  report nobody answered may have landed and resumed the turn, so the tab
  ends the scope only once its next read of the turn shows the turn where the
  call left it (the call's step still waiting when the engine says nothing
  follows), or is refused. A claim nobody answered ends nothing: its
  landing moves no frame, so no read tells it from another tab's claim
  running the call in the scope.
- **Nothing on a page is the engine's.** What the browser reads is fenced as a
  browser page at external trust and taints the turn, so a change it proposes
  afterwards is held to what the person asked about, and every write is still
  a server-rendered approval card (ADR-0051). Sign-in, codes and secrets are
  the person's: the model hands the page over, and text shaped like a
  credential is never typed. The page's text reaches the model through the
  engine's secret redaction alone, so a token a vendor shows once in page text
  can reach the model; the vendor steps this targets deliver their secrets as
  downloads, which never reach it, and the app withholds password fields.
  The app also fences the step to its sites: a link, form, redirect or popup
  a step would take to another site is cancelled and answered `denied`, which
  the engine tells the model as a hand-off cue (do not take it again; hand the
  page to the person, saying why, with no address taken from the page's
  text), as it tells the person's own no.
- **A file the step downloads goes to the plan's next page that takes it,
  never the model.** The engine names that step from the page's own setup as
  the person reads it (a setup form's file field, the one such field of an
  agent's own form at an installed module, an agent's identity sheet), never
  from a step's words. The desktop app saves a copy to the person's Downloads
  as the file arrives and says so itself, and holds the file for the dashboard
  (thirty minutes for one it is asked to keep), answering for it across a
  reload; the dashboard keeps only where it goes and where it is now, reads
  its bytes from the app when a page takes them, and draws no notice of where
  it is. On a step that is the person's own, that step's own button opens its
  form or sheet with the file in place, as a person choosing it would, and the
  save is the person's press (ADR-0183); a plan stopped or switched to Walk me
  through it lets the file go, and the person chooses it from Downloads. With
  Let Ask Crewlet do it, a key for an agent's identity is saved by the
  dashboard's plan runner once the step that takes it is current: to the agent
  and lane the step's binding names, through that sheet's own save, on the
  person's choice and with their re-authentication in the application's own
  step-up dialog, which names who asked. The choice is the person's consent to
  the plan as it stood on the revision they pressed on, which they saw,
  written after outside text or not: it covers the steps and the key
  destinations the card drew at that revision. Before it, the card says above
  its steps when the plan was written after outside text, which may hold words
  written outside the company, and asks the person to check each step, each
  step it covers carries a quiet tag beside any hold line saying why it waits,
  and every key step's row names the agent and identity its key is saved as,
  from the engine's binding and never a step's words; the record of the choice
  keeps them. A press binds to the revision drawn when it began, so a revision
  drawn under the pointer makes no choice. A step unchanged since runs by
  itself, the key's save included, and only what the choice did not cover (a
  step a later revision added or changed, tainted or not, where a browser
  step's file going elsewhere counts as a change, or one the model reopened)
  waits for their press, below. Taint still labels the plan's steps and every
  proposal, and still refuses `plan_reopen`. The model never sees, routes or
  triggers it: its bytes reach no turn, no tool or proposal reaches the
  identity and credential routes (verbs Ask Crewlet never takes), and the
  runner does a step's action once after the person's recorded press, and
  again only at their press for that step. The app is told the file was taken
  only once it is saved. The report names the file and where it went, and the
  model reads the name fenced as the site's; a later question tells the model
  where a step's file is, by its step and never by its name.
- **The person chooses how a plan is worked.** A plan whose steps the browser
  can work asks once, Let Ask Crewlet do it or Walk me through it, and starts
  at the press on either; the choice is kept in the plan's state, drawn as
  one line once made, and switchable after with Change, where a press on the
  way already recorded changes nothing.
  Each mode draws its own actions, and neither weakens a gate: the app asks
  before each browser step starts and before every risky action in it, a
  password is never typed by Crewlet, and every change waits on its approval.
  A plan the person is walked through binds no browser step, and switching to
  Walk me through it, or stopping the plan, ends a run of it in progress as
  the person's Stop would; a segment that resumes on such a plan anyway is
  offered no browser call. With Let Ask Crewlet do it the runner also
  prepares or fills a change for approval, and watches a step that waits on
  something to be true, as the step's `watch` says: its own check run again
  on a backing-off schedule that keeps the engine's gap between checks, or a
  read in place; a step with neither is never said done by the plan. A step
  something stopped (the app's question declined, a confirmation cancelled, a
  run ended undone) waits on the person's Try again, and nothing retries by
  itself, save two cases. A question the engine turned away because an answer
  in the conversation was still running (`assistant_turn_running`, one this
  view had not seen, such as another tab's) was never asked: the runner
  hands its claim back and asks again once that answer ends, and after two
  such refusals with no answer in view it waits on Try again. A run whose `done` a check made after it reads
  missing runs once more by itself (`wire.PlanRunsByItself`, counted per
  round as the run's `attempt`), told to look for why: it reads where the
  step's record and the entries the check names are listed, and ends naming
  the one thing that blocks the step. The runner then asks Ask Crewlet to
  tell the person that blocker and its fix, never a bare choice to try
  again. A watch that has
  not confirmed its step within `wire.PlanWatchAskAfter` (10 minutes, the
  vendor's own grant settle window) asks the same way and keeps watching, so
  no plan watches forever in silence. Each act is claimed once per step and
  round on the plan itself (the `claim` move, naming the act, the run it
  follows and the tab), judged on the plan as stored like every move: a
  reload or a second tab is refused a claim the plan holds and starts
  nothing, so no two views run one act. A round is one act across the
  person's views: once a tab claimed it, another tab's claim of any act in
  it is refused (a view the browser reaches would run a refuted step again
  where one it does not would ask about it), and only the tab that took it
  moves on to another act there. A press since a run asks for a run, which
  a view the browser does not reach leaves to one it does, never asking in
  its place. A claim lasts until the person's
  press on its step (Continue, Try again, Do it again on it or a step before
  it), a Stop, or Let Ask Crewlet do it chosen again; only the tab holding
  it hands it back (`release`), and the plan drops the claim of a step it
  finishes or no longer names. A claim grants nothing: a held step takes
  none until the person's press. The check before a step's run takes no
  claim: it reads the step as the person and starts nothing, so two views
  checking it change nothing, and the run it lets start is claimed. An agent's identity is re-read at the
  vendor once per run in the tab's session, so a card drawn again repeats
  neither. A browser
  run or a question is an answer of Ask Crewlet's, which the engine takes
  only while no other runs, so the runner starts one only once the answer
  under way ends and no message of the person's waits to go after it (the
  signal a queued message is sent on). The model
  is told what a running plan does or waits for, never a press it does not
  show; walked through, the step's button.
- **The person's own request may be the choice.** Asked to do something
  for them (do, grant, set up, fix it), `start_plan` and `start_setup_plan`
  take `run`, and the engine then records the person's Let Ask Crewlet do it
  on the new plan, on its first revision, before its card is drawn: the
  same record their press makes (`plan.Choose`), so every view runs it as
  above with no further press. Only the person's own typed question records
  it: the first segment of a question asked in words, never a plan's own
  question (`plan_step`), a question a card offered (a brief's Ask or
  follow-up, a change's Prepare it again: Ask Crewlet's words, which the
  engine knows from the cards it drew), a bound run, a brief or a segment
  an approval resumed; from the desktop app whose browser works a plan step
  (`desktop_browser`); on a turn that has read no text from outside the
  company, is told no plan such text shaped and carries no answer written
  after it (below); and on a plan with a step the browser works. One
  question starts one plan: a second the same answer asks to run waits.
  Anywhere else the card waits for the press and the model is told why,
  the web dashboard as "this needs the desktop app". A revision keeps the
  way the person chose. The model judges whether the
  words ask it to do or ask how; what it cannot do is reach past a gate
  above, and nothing it sets weakens one: the app's question before each
  browser step and each risky act, and each change's approval, stay.
- **Let Ask Crewlet do it reaches the person's goal.** On a running plan
  every step is the runner's: it runs a browser step, saves a key the app
  holds, prepares a change and waits on its approval, asks Ask Crewlet to do
  a step in Crewlet that needs choices (which prepares its change from the
  goal, or asks one question with at most three options and the one it
  recommends), and watches a step the plan sees done. Each such question is a
  `plan_step` request naming the card, the step and the act (`wire.PlanAct`),
  bound only to a step of the active plan that takes that act and is neither
  finished nor held, and, but for the person's own Prepare and Do it, only
  on a plan they let Ask Crewlet do. The question recorded is the engine's own
  words for the act; the step and the plan's titles reach the model beside
  it as the plan author's words, so no gate that reads the person's words
  reads a title the model wrote. Only a step that truly
  needs the person waits (a value only they hold, a sign-in, another
  integration's own setup), saying why in one line with at most one quiet
  way out; the person's word ("I've done it") is that way out only for a
  step at a vendor that no browser reaches and nothing Crewlet runs can see.
  A setup plan carries an agent's goal: the model names the agent and the
  level the person's words settle, the engine binds both against the
  integration's Agents tab, and the steps for every agent give way to that
  agent's own, all required, every value the engine's: turned on at its
  level on the entries the company's connection lists (a change prepared
  with do_plan_step), its own account invited at the vendor in the browser
  with the email, permissions and entries the engine holds (no run while the
  vendor cannot find the identity yet), and its row read until it works (In
  sync, or Role not checked where the vendor shows roles only to an admin).
  Named on the integration's running plan, the goal revises it, and what it
  adds waits for the person's press. An agent goal's step ids are keyed by
  the agent, the lane and the level, so a revised goal's steps are new steps
  that inherit no mark of the old goal's; the revision withdraws, in the same
  act, a change prepared for a step it replaced that still waits on approval,
  and one already applied is judged from the agent's row as it reads now.
  Approving applies only a change prepared for the step's own change, and the
  agent's apps are a set, so the connection listing them in another order is
  the same change. A bound
  run is never offered start_setup_plan, and the values a setup step's run
  enters are the engine's, so no page's words re-point them. A vendor's
  refusal of the agent's last sync reaches the run only in the vendor's own
  words fenced as an API answer at external trust, which taints the run; the
  goal and the row's reason say it in the engine's words alone.
- **A step Crewlet sees is confirmed by Crewlet, in either mode.** A run's
  `done` or `already` on a step whose requirement Crewlet checks leaves it
  checking, "done in your browser, not confirmed yet", until a check made
  after the run reads it done; a company reader is checked by its own
  listing, never the company document's list. A check whose read did not
  happen (it failed, or the vendor did not answer the listing) reads
  `unread`, which keeps the step checking; only a check Crewlet cannot make
  at all (`unchecked`) leaves the run's word. A step Crewlet reads in place
  (an agent's own account) is read again at the vendor, as its identity
  sheet's own re-read does, then watched. A finished run stands until a read
  made after it finds the account missing: while Crewlet has not read it
  since, or reads it present or still being prepared, no run invites it
  again. Such a step offers at most a quiet
  Check now, and the model is never told to press "I've done it" for it. The
  card ends on "Every step is done" only once the plan's goal holds as the
  engine reads it, and until then says what still blocks it, from the
  agent's row and its reason. A stopped run or turn says why, and what picks
  it up.
- **A done step can be done again, and only at the person's word.** The
  plan's `reopen` move clears what the plan recorded of the step and of every
  later step (a check, a browser run's end, a settled change), keeps what the
  person chose, a change still waiting on their approval and when a check
  last ran (its gap holds), undoes nothing outside Crewlet, and ends a run of
  the plan in progress first; a run's end that arrives after the reopen is
  not recorded. A step Crewlet reads from what is set up now stays as that
  read says, and the card marks the steps a reopen makes current
  (`reopenable`). The person makes it with the step's "Do it again". The
  model makes the same move with `plan_reopen`, offered only on a question's
  first segment whose turn has read no text from outside the company and
  refused once the turn has (taint is per turn, as for every proposal). A
  goal plan written after such text labels every turn it is told to or names
  (a later question, a plan step's run, do_plan_step or a revision), since
  its titles and verify are its author's words, so a page or a vendor's
  words never reopen a step. An answer written after such text labels the
  turns that carry it the same way: each answer records the outside source
  its turn had read (`MessageRecorded.Outside`), a card drawn after such text
  hangs on an answer recorded under it, and a turn whose history
  window, or the summary its prompt shows, holds one, or a run's closing
  words (a page's), is labelled at its start (`historyTaint`), before any
  gate reads it. Each answer records the label its turn carried, so once
  set it lasts for the rest of the conversation; the person's own typed
  words then make only the same plan's moves (below). The label is
  not the page rule: a turn that
  read a web page itself is held to the question's subject, but a turn only
  told such a plan is not, so the plan's own changes can still be prepared;
  each carries the label on its approval card. A
  reopened step is then worked as the plan's current step is, except that a
  reopen the model makes arms nothing: the plan runner does a step's action
  once, and again only at the person's own press for that step (Let Ask
  Crewlet do it, first or again after Walk me through it, for the step then
  current, Continue or Try again on it, Do it again on it or a step before
  it). The person's Let Ask Crewlet do it runs the plan as they saw it: it
  names the revision it was pressed on, and
  one older than the plan's, judged on the plan as stored in the same
  decision a revision records itself in once its card is recorded, is
  refused. The engine marks a step
  that waits for their press (`awaits_press`): the model's reopen marks the
  step and every later one, and a revision of a plan running on a choice
  made before it, decided on the plan as stored, the steps it added or
  changed; nothing else holds a step. The mark lasts until their
  next move on that step (Continue, a check, a skip, Do it again on it, or
  Let Ask Crewlet do it chosen again after Walk me through it, which takes
  the plan as it stands); their Do it again on an earlier step lifts no
  later step's mark. Only a press on
  such a step itself lifts the mark, never one that asked for it as a step to
  come, and the dashboard keeps a mark it saw until then. The engine binds no
  browser run to a held step, so the dashboard tells it of the press (a
  `resume` move) and acts only once it is answered; a key save, which no
  engine route ties to the plan, is held by the dashboard alone, so after a
  reload it waits for a press as a held step does. The model
  names Continue on such a step, Prepare (Do it on a setup plan) on a
  change, which do_plan_step refuses until the person's press. Asked to save a key for
  them, the model says the plan saves it, or names Continue where the step
  waits on it, and still helps with the rest of the request.
- **The person's moves are theirs from the chat too.** Asked in their own
  words, Ask Crewlet makes the moves their presses on the card make with
  `plan_move`: work the current step again (Continue or Try again), check
  it, choose or change how the plan is worked, skip an optional step, or
  stop. One rule gates it and `plan_reopen` (`reachOf`): offered only on the
  first segment of a question the person typed (never one a card offered,
  the plan's own, or a run), and refused once the turn reads text from
  outside the company itself. While no such text reached the conversation
  or shaped the plan, every move is theirs from the chat. Once it did, the
  same plan only: their words still go on with the plan they started (its
  mode is recorded) with Continue or Try again, check its step, or stop
  it, and every other move (a mode, a skip, a reopen, a plan started at
  once, a new site) or a move on a step that waits for their press is
  their press on the card again, which the refusal names; a plan they have
  not started is not moved from the chat at all, and while its latest
  revision is not recorded with the steps it holds (that record failed),
  only a stop is, since which steps wait for their press is not known. A
  question the plan asks for the person (a
  browser step's run, or a `plan_step` question) is recorded with the step it
  asked about on its turn (`asked`, beside `browser`), is told to later turns
  as the plan's words rather than the person's, and never moves the plan, so
  no runner message approves its own next run. A move from the chat is the
  person's press, recorded and judged as one, and the engine refuses it
  where the press would not do what they asked: a step not current, one a
  run is working, a key's save (the person's press in the view), or a
  browser step asked from the web dashboard, which says plainly that it
  runs once they open the conversation in the desktop app. The engine
  counts each press that asks for a step again (`presses`, the chat's
  included) and stamps the count on a run when it ends: a press since a
  refuted run's end asks for one more run of it, and a view follows a press
  it did not make from the count rising, then starts the act through the
  same claim its own press takes, so one view runs it, once. The plan's
  words to the model name the move wherever it is offered, and never a
  button for a move the chat makes.
- **Every move decides on the plan as stored.** A move is judged and
  recorded in one arbitrated decision and answered from what it recorded,
  counted on the plan's version: a move that lands after a Stop, or a step
  move made on a revision older than the one recorded since, is refused and
  records nothing, and the dashboard draws an answer only after every one
  it drew, by version and then by when its request was sent, so no answer
  draws back a plan a Stop or a switch moved on. A plan stopped or walked
  through lets go of every key the app holds for it, and a save under way
  when that happens saves nothing.

## Why the obvious alternatives are wrong

**A browser the engine runs (a seat's box browser, ADR-0181).** The vendor
pages a setup needs are the person's own signed-in sessions; an engine-run
browser would need their credentials, which a setup never holds.

**Letting the model hold a browser for the whole conversation.** A scope per
plan step is what the person approved in the app, and it ends with the step;
a browser any question could reach is one an injected page could reach too.

**A press on the card for every browser step.** The person said yes to the
plan at their choice, and the app asks before each step starts and before every
risky action in it; a press on the card before each step taught the person to
press through it, and stalled a plan meant to run on its own.

**A press on the card after the person asked Ask Crewlet to do it.** The
person's typed request already said how they want it worked; a card that
then waits for Let Ask Crewlet do it answered "do it for me" with "press
this first", and the press decided nothing the app's own questions do not
ask again. Their request records the choice only where a press could not
be told apart from it: their own words, in the app that runs the steps, on
a turn no outside text reached.

**Holding a plan written after outside text for a press on each key.** The
person saw that plan, its steps labelled as written after outside text, when
they chose; a hold on a step their choice took asks again what they
answered, and stalled the plan at the step after the browser's. What the
choice did not cover is held whatever its source.

**A retry handed the earlier runs' conversation.** A retry read its own
earlier run's answer as fact: a key that run had made showed revoked, it
guessed a new one would be revoked too, and it refused. The page is the
evidence, and the earlier run's words are only what it saw then. A summary
that folded those words in, or a read back of the conversation, would hand
them over again by another road.

**The run's own words until the engine's record comes.** The run's end
reaches the drawer before the plan read that carries its record, so every
step flashed the model's closing answer, raw markdown included, under Not
done before its real outcome, and a run that never got a record kept those
words. Only the record says how a step went.

**The model saving the key.** A key is a credential the model must never
hold; the dashboard has it from the app and saves it as the person, so no
page's words can move it or point it at another agent.

**Trusting the model's outcome on a step that brings a file.** A run judging
the plan rather than its step said `not_done` for a key it had made and
downloaded, because the next step had not saved it yet, and a run can say
`done` for a key that never arrived. Whether the file came is a fact the
engine sees, so it decides.

**A press for a run's drop.** A drop removes work the person already chose,
and holding it would stall a plan whose next step the run just found
needless. The cost is that a page the run read can talk it into dropping a
step at the vendor (a revoke step, say), so only a step no check, no file
and no setting of Crewlet's decides can be dropped this way, the card
keeps every step dropped since the choice in view with its reason, the
person can ask for one back, and nothing a drop does reaches outside the
plan. An addition or a change does new work, which is why it waits.

**Ending a step's scope when its report gets no answer.** The answer may be
all that was lost: the engine recorded the report and resumed the turn, and
its next call found the scope over and ended the step. The read the tab makes
to follow the turn says which it was: the call's step moved out of `waiting`
(on a frame, a snapshot or a reload's transcript) is the resumed turn, since
the engine settles it only as it resumes the turn past the call, and the
engine's word that nothing follows with the step still waiting is a turn
still where the call left it. Two reports the engine took still end the
step: one it is still deciding when the read answers, and one whose resume
the dropped request cut, which its expiry ends with or without the tab.

**A step with no runner act handed back to the person's buttons.** A plan
the person let Ask Crewlet do stalled at "Turn agents on", a step only their
word could finish, though Ask Crewlet could ask the one question it needed;
a step that truly waits must say why.

**A goal plan of the model's steps for an agent's access.** Its values to
copy are the model's words, while the agent's email, permissions and apps
are the engine's; built on the setup plan, as ADR-0183 builds a setup, no
page or model can point the invite at somebody else.

**Arming only the view the press was made in.** A reload, or the plan
opened in another tab, stalled a plan the person let Ask Crewlet do at its
next step, asking again what their choice answered. The choice is recorded,
and the claim, not the view, keeps each act to one run.

**A claim kept in the tab.** Two tabs each saw the step unclaimed and both
ran it. Judged on the plan as stored, one claim wins and the other view
starts nothing.

**Asking about a step in the model's words.** A question worded from a
step's title put the plan author's words where a gate reads the person's
own. The engine's words for the act carry no title.

**Approval cards in the dashboard for browser steps.** A browser step changes
nothing in the company, and a card for every click teaches the person to click
through cards. The desktop app asks before every risky step, where the step
happens, and the engine's own writes keep their cards.

## What this does not decide

The desktop app's own approval rules and its bridge, which the dashboard's
`lib/desktop` copies, and how the dashboard draws a step and its
progress (`dashboard/src/app/assistant`).
