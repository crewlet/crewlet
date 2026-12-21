# ADR-0203: A deadline signed on one node is stamped at the fleet's latest and judged at its earliest

- **Status:** accepted
- **Authority:** `docs/guides/deployment.md`
- **Enforced-by:**
  - `internal/fleettime.TestAClockBracketsTheFleetsTimeOnlyWhileAMeasureBoundsIt`
  - `internal/fleettime.TestADeadlineAnotherNodeStampedIsNeverPassedEarly`
  - `internal/fleettime.TestALapseAnotherNodeStampedIsNeverHonouredLate`
  - `internal/fleettime.TestAStartAnotherNodeStampedIsNeverAgedEarly`
  - `internal/fleettime.TestAProofAnotherNodeStampedIsNeverFreshLate`
  - `internal/fleettime.TestAProofsAgeIsNeverReadYoung`
  - `internal/fleettime.TestAProofDatedAtReceiptIsNeverFreshLate`
  - `internal/backup.TestABackupsPointIsItsStartOnTheFleetsTime`
  - `internal/statelog.TestABackupIsJudgedOnTheFleetsTimeNeverFreshLate`
  - `internal/engine.TestTheBackupTermJudgesAPointOnTheFleetsTime`
  - `internal/api.TestAnAcknowledgementRecordsWhenItsCopyWasTaken`
  - `internal/fleettime.TestAStartAnotherNodeStampedIsNeverAheadEarly`
  - `internal/fleettime.TestStampsOrderByThemselves`
  - `internal/fleettime.TestTheCompilerRefusesAStampWherePolarityWouldBreak`
  - `internal/fleettime.TestAZeroDeadlineHasPassed`
  - `internal/fleettime.TestAQueryBoundSelectsExactlyTheStampsPassedWould`
  - `internal/iamdomain.TestASessionAnotherNodeStampedIsNeverSweptEarly`
  - `internal/runtoken.TestASignerWithNoClockIsRefused`
  - `internal/runtoken.TestATokenIsStampedAtTheLatestAndJudgedAtTheEarliest`
  - `internal/iam/session.TestADeadlineAnotherNodeSignedIsNeverReadAsPassedEarly`
  - `internal/artifactserve/ticket.TestATicketAnotherNodeMintedIsNeverExpiredEarly`
  - `internal/engine.TestASignInLandsOnANodeWhoseClockRunsAhead`
  - `internal/slack.TestASpentLinkStaysSpentWhileAnyNodeHonoursItsState`
  - `internal/gitlet/checkrun.TestAHomeAheadOfTheFleetNeverEndsALiveCheckEarly`
  - `internal/gitlet/checkrun.TestARunnerStampsItsClaimOnTheFleetsTime`
  - `internal/gitlet/host.TestACheckTokenNamesItsAttempt`
  - `internal/api/auth.TestASessionsStandingIsJudgedAtTheFleetsEarliest`
  - `internal/api/authapi.TestEndingANamedSessionJudgesItOnTheFleetsTime`
  - `internal/api/iamapi.TestASessionIsListedLiveOnTheFleetsTime`
  - `internal/coord.TestADeviceSignInAnotherNodeStartedIsNeverLapsedEarly`
  - `internal/coord.TestAModelCheckAnotherNodeRanIsNeverLostOrLapsedEarly`
  - `internal/api/setupapi.TestAStateAnotherNodeMintedIsNeverRefusedEarly`
  - `internal/api/setupapi.TestASpentStateStaysUsedWhileAnyNodeStillOpensIt`
  - `internal/api/setupapi.TestAStatesClockCountsNoMeasureErringPastItsCap`
  - `internal/api/authapi.TestAFlightAnotherNodeBeganIsNeverLostEarly`
  - `internal/fleettime.TestTheTimeLeftBeforeADeadlineNeverEndsItEarly`
  - `internal/iam/credential.TestATokenAnotherNodeMintedIsNeverRefusedAsExpiredEarly`
  - `internal/iamdomain.TestAResetLinkAnotherNodeIssuedNeverClosesEarly`
  - `internal/iamdomain.TestAFirstPasswordLinkAnotherNodeMintedNeverClosesEarly`
  - `internal/iamdomain.TestAnInvitationAnotherNodeIssuedNeverLapsesEarly`
  - `internal/iamdomain.TestAMintAskingTheLongestLifetimeStandsWhileTheMeasureMoves`
  - `internal/iamdomain.TestAnIdentityWindowIsHonouredAtMostFourCapsLate`
  - `internal/iamdomain.TestAMeasureWiderThanTheCapJudgesAnIdentityWindowOnTheRawClock`
  - `internal/iam/credential.TestATokenIsJudgedOnTheRawClockPastTheMeasuresCap`
  - `internal/iam/session.TestASessionIsJudgedOnTheRawClockPastTheMeasuresCap`
  - `internal/api/auth.TestATokensLifetimeIsCarriedOnTheRawClockPastTheMeasuresCap`
  - `internal/api/auth.TestAGrantIsCutOnTheRawClockPastTheMeasuresCap`
  - `internal/api/iamapi.TestAnInvitationIsStampedOnTheRawClockPastTheMeasuresCap`
  - `internal/artifactserve/ticket.TestATicketIsJudgedOnTheRawClockPastTheMeasuresCap`
  - `internal/engine.TestAFounderSeedIsStampedOnTheRawClockPastTheMeasuresCap`
  - `internal/engine.TestAHealthyMeasureIsWithinTheIdentityWindowsCap`
  - `internal/api/auth.TestAGrantNeverEndsBeforeTheSessionItWasCutFrom`
  - `internal/api/stream.TestASocketsTimerNeverFiresBeforeTheFleetIsSurelyPastItsEnd`
  - `internal/fleettime.TestAProofsWindowIsNeverHonouredLate`
  - `internal/fleettime.TestTheSoonerOfTwoLapsesPassesFirst`
  - `internal/fleettime.TestAPinnedClockKeepsItsOneReading`
  - `internal/authz.TestAProofAnotherNodeTookIsNeverFreshPastItsWindow`
  - `internal/authz.TestAStepUpWindowEndsAtMostFourCapsEarlyAndNeverLate`
  - `internal/authz.TestAMeasureWiderThanTheCapNeverEndsAStepUpWindowAtOnce`
  - `internal/api/auth.TestATierATokensProofIsStampedOnTheCappedClock`
  - `internal/authz.TestEveryCheckOfARequestIsDecidedOnItsRoutesReading`
  - `internal/authz.TestARouterWithNoClockNeverDecidesOnTheWallClock`
  - `internal/fleettime.TestTwoLapsesOrderByThemselves`
  - `internal/fleettime.TestTheTimeLeftBeforeALapseNeverHonoursItLate`
  - `internal/fleettime.TestTheTimeLeftBeforeALapseRunsOutExactlyAsItPasses`
  - `internal/fleettime.TestALapseWritesItsYAMLAsItsTime`
  - `internal/config.TestAGrantIsNeverHonouredPastItsExpiryOnAnyNode`
  - `internal/config.TestAGrantsClockCountsNoMeasureErringPastItsCap`
  - `internal/config.TestAGrantWithNoExpiryIsPermanentOnEveryClock`
  - `internal/sandbox.TestARunsTurnCapIsNeverPassedEarlyOnAnyNode`
  - `internal/sandbox.TestATurnsCapIsJudgedOnTheRawClockPastTheMeasuresCap`
  - `internal/sandbox.TestTheTurnCapsJudgesAgreeAtItsEdge`
  - `internal/sandbox.TestAZeroTurnCapIsNeverPassed`
  - `internal/sandbox.TestAHeldCallsLapseIsNeverHonouredLateOnAnyNode`
  - `internal/sandbox.TestACallWithNoLapseNeverLapses`
  - `internal/sandbox.TestAGrowthActsLapseIsShapedAgainstItsHold`
  - `internal/sandbox.TestASaveIsCountedNoShorterThanItsUntilOnAnyNode`
  - `internal/sandbox.TestASeatsSaveRoomIsReadOnTheFleetsTime`
  - `internal/sandbox.TestTheFleetStampsKeepTheirWireBytes`
  - `internal/agent/turn.TestTheLoopJudgesTheTurnsCapAtItsEdge`
  - `internal/agent/turn.TestATurnsCapIsNeverReachedEarlyOnANodeAhead`
  - `internal/agent/turn.TestACappedTurnWithNoFleetsTimeIsRefused`
  - `internal/agent/execstate.TestAParkedTurnsCapKeepsItsBytes`
  - `internal/engine.TestATurnsCapIsStampedOnTheFleetsTimeNeverEarly`
  - `internal/engine.TestATurnsCapIsStampedOnTheRawClockPastTheMeasuresCap`
  - `internal/engine.TestAZeroCapMintsNoDeadline`
  - `internal/objectives.TestTheBeaconNeedsAMeterAndAClock`
  - `internal/objectives.TestAnHonestReportIsAdmittedWithBothEdgesAtTheCap`
  - `internal/objectives.TestAReportWhoseTicketOpensIsNeverRefusedAsEndedOnANodeAhead`
  - `internal/artifactserve.TestAFilesMaxAgeNeverOutlivesItsTicketOnTheServingNode`
  - `internal/artifactupload.TestAPipelineWithNoFleetClockIsRefused`
  - `internal/artifactupload.TestAHoldStandsUntilItPassesOnTheFleetsTime`
  - `internal/artifactupload.TestAHoldsLedgerKeepsItsBytes`
  - `internal/artifactupload.TestANodeAheadReleasesNoLiveUploadEarly`
  - `internal/engine.TestAReservationCountsOnANodeAheadUntilItsHoldPasses`
  - `internal/api/artifactsapi.TestAnOutstandingUploadsRetryAfterIsTheHoldsTimeLeftRoundedUp`
  - `internal/fleettime.TestATruncatedLapseIsNeverLater`
  - `internal/assistant/proposal.TestAProposalExpiresNeverLateAndAtMostFourCapsEarly`
  - `internal/assistant/proposal.TestAMeasurePastTheCapNeverStretchesAProposalsWindow`
  - `internal/assistant/proposal.TestADraftOnNoClockIsRefused`
  - `internal/assistant/proposal.TestAProposalsDigestBindsTheSecondItShows`
  - `internal/assistant.TestAServiceOnNoFleetClockIsRefused`
  - `internal/assistantdomain.TestTheBackstopNominatesExactlyTheTurnsLapsedCloses`
  - `internal/assistantdomain.TestAProposalsExpiryKeepsItsRecordAndRowBytes`
  - `internal/fleettime.TestTheLaterOfTwoDeadlinesPassesLast`
  - `internal/seataccess.TestASettlingIsNeverClearedEarlyOnAnotherNode`
  - `internal/seataccess.TestASettlingIsConvertedOnceAtReceipt`
  - `internal/seataccess.TestALaneKeepsTheSettlingThatEndsLast`
  - `internal/seataccess.TestASettlingEncodesAsItsTimeDid`
  - `internal/seataccess.TestASyncWithNoFleetClockIsRefused`
  - `internal/googlecloud.TestEachSpanIsNeverEarlierThanTheRawTermItReplaced`
  - `internal/googlecloud.TestAnObserveWithNoFleetClockIsRefused`
  - `internal/watch.TestAWatchsEndIsNeverEarlyOnAnotherNode`
  - `internal/watch.TestAWatchsEndIsRoundedUpToItsRow`
  - `internal/watch.TestAWatchsNextRunIsNeverEarlyOnTheNextHolder`
  - `internal/watch.TestADutyWithNoFleetClockIsRefused`
  - `internal/agent/builtin.TestAWatchsEndIsConvertedAtReceipt`
  - `internal/worklet.TestAWatchsEndEncodesAsItsTimeDid`
  - `internal/worklet.TestAWatchEndFinerThanItsRowIsRefused`
  - `internal/worklet.TestATrackerReadIsNeverEarlyOnASkewedAsker`
  - `internal/worklet.TestTheFlowDutyIsNeverEarlyOnANodeAhead`
  - `internal/worklet.TestABackfilledFlowIsTheRecordedFlow`
  - `internal/pickup.TestAPassReadsReadyWorkAtTheFleetsEarliestEdgeOnce`
  - `internal/agent/builtin.TestTheWorkToolsAskAtTheFleetsEarliestEdge`
  - `internal/agent/prefetch.TestATurnsOpenAsksAreReadAtTheFleetsEarliestEdgeOnce`
  - `internal/api/queries.TestTheWorkAnswersAskAtTheFleetsEarliestEdge`
  - `internal/seataccess.TestAStepThatFailsAfterItsWriteKeepsItsSettling`
  - `internal/googlecloud.TestAGrantWrittenByAStepThatThenFailedStillSettles`
  - `internal/googlecloud.TestAWriteWhoseAnswerWasLostStillSettles`
  - `internal/googlecloud.TestAnAccountMadeByAStepThatThenFailedStillSettles`
  - `internal/advisor.TestAnAppliedFixIsIneffectiveOnlyOnceItsHorizonPassedOnFleetTime`
  - `internal/advisor.TestAnUnconfirmedFindingExpiresNeverEarlyWhenTheLeaseMoves`
  - `internal/advisor/duty.TestEveryPassJudgesTheEffectCheckOnTheFleetsTime`
  - `internal/advisor/duty.TestNoGroupRunsEarlyWhenTheLeaseMovesToANodeAnHourAhead`
  - `internal/advisor.TestTheAlarmWindowCountsOnTheLogsStampsAndTheTrackersSpan`
  - `internal/advisor.TestAClearIsQuickByTheSpanItsTrackerMeasured`
  - `internal/api/queries.TestTheAlarmsHistoryIsReadOverTheFleetsWeek`
  - `internal/api.TestAnAppliedMoveMintsItsEffectCheckOnTheFleetsTime`
  - `internal/api/queries.TestTheLatestRunPrefersNewerTruthOverAStaleLiveRun`
  - `internal/advisor/duty.TestALineIsWrittenOnlyWhileThisHoldersOwnClaimStands`
  - `internal/advisordomain.TestAnInterruptedRunBeginsAtItsDeadHoldersFleetStart`
  - `internal/fleettime.TestStartedMeasuredStampsWhatStartedStampsAndSaysWhetherAMeasureBoundIt`
  - `internal/queue/memory.TestConformance` and `internal/queue/jetstream.TestConformance`, for queuetest's `publish_mints_a_zero_timestamp_from_the_contracts_mint` and `a_set_timestamp_is_kept`
  - `internal/engine.TestTheEventMintCountsTheInstantsItStampsOnItsOwnClock`
  - `internal/engine.TestEveryEventInstantANodeMakesComesFromItsMint`
  - `internal/engine.TestAHeldParkNoticeCarriesOneInstantThroughEveryAttempt`
  - `internal/coalesce.TestARecordSealedWithNoInstantCarriesOneInstantThroughEveryAttempt`
  - `internal/sandbox.TestALaunchsTwoCopiesCarryOneInstant`
  - `internal/sandbox.TestACompletionsTwoCopiesCarryOneInstant`
  - `internal/engine.TestTheEventMintNeverStepsBackAcrossMeasures`
  - `internal/notify.TestAnAppsInstantIsHeldToItsReceipt`
  - `internal/notify.TestAWakeWithNoInstantTakesItsDeliverys`
  - `internal/slack.TestTwoRepliesOfOneThreadAreReadInSlacksOrder`
  - `internal/datadog.TestEveryDatadogCopyIsSequencedOnDatadogsClock`
  - `internal/changefeed.TestADeliveryCarriesItsRecordsBrokerInstant`
  - `internal/engine.TestADomainsWakesAreReadAsItsLogStoredThem`
  - `internal/fleettime.TestAStartsQueryBoundSelectsExactlyTheStartsOlderWould`
  - `internal/fleettime.TestAReadAskedAtOneReadingBracketsTheFleetsTime`
  - `internal/store.TestThePurgeKeepsARowExactlyARetentionOldOnTheFleetsTime`
  - `internal/store.TestAMeasuredFastNodeNeverPurgesEarlierThanTheFleetsTime`
  - `internal/store.TestASettledCustodyBatchAgesOnThisNodesOwnClock`
  - `internal/store.TestEveryHistoryReadIsRefusedUnpinned`
  - `internal/eventfan.TestAnUnpinnedQuestionIsAskedAtBothEdgesOfOneReading`
  - `internal/eventfan.TestAQuestionMissingAnEdgeIsRefusedNamingIt`
  - `internal/eventfan.TestARequestWithoutFloorAtIsDeclinedNamingIt`
  - `internal/usage.TestTheFloorIsCountedOnTheFleetsTimeNotThisNodesClock`
  - `internal/engine.TestASeatsPastCoversExactlyTheFloorItWasReadAt`
  - `internal/api/queries.TestALivePauseStraddlingTheFloorStillStopsTheSeat`
  - `internal/schedule.TestAFireIsStampedOnTheFleetsTimeNotTheSchedulersClock`
  - `internal/api/queries.TestAFireSettlesOnTheFleetsTimeNotEitherNodesClock`
  - `internal/engine.TestAFounderSeedsIDIsJudgedWithItsAllowancesOnThisNodesClock`
- **Tag-status:** unreleased

## The decision

**A deadline one node signs and another judges is read on fleet time as an
interval** (`internal/fleettime`, over ADR-0201's offset and its bound `within`):
the signing node stamps at its **latest**, its clock less its offset plus
`within`, and the judging node reads at its **earliest**, its clock less its
offset less `within`. A deadline `L` is then honoured over
`[L, L + 2(w_sign + w_judge)]` of the fleet's time: late by the two bounds,
never early. The signer's bound rides inside the instant it stamps, so no
token or record carries a new field (a run token stays `rt1`), and a rolling
upgrade mixes builds freely.

**The edge is the type's, never the caller's.** No raw edge leaves
`internal/fleettime`; an instant leaves as one of five stamps, each minting
and judging on the edges its promise needs, none converting to another nor
comparing with a raw time: a `Deadline` promises its holder at least `L`
(never early), a `Lapse` its grantor at most `L` (never late), a `Started` an
age for its holder (never aged early), a `Proved` one for its grantor
(never fresh late), and a `Happened` orders two events for anyone, one after
the other only past both stamps' error (minted only on a measured clock). A
zero `Deadline` or `Lapse` has passed, a zero `Started` is never older, a zero
`Proved` never fresh and a zero `Happened` orders against nothing. A zero `Clock` panics, and
every holder of one refuses it unset at construction, so no judge falls back
to a node's own clock. A query reads a column of one polarity against the edge
its type's `Passed` judges at (`Clock.DeadlinesPassedBy`,
`Clock.LapsesPassedBy`).

It covers a person's session (idle and absolute deadlines, and its row's
standing: a session's name, a named sign-out, the sessions listing; and the
timer that ends a held connection at its end, armed for the time left at the
earliest), a person's step-up proof (a `Proved` stamped where it was taken,
whose window is a `Lapse` every node judges at its latest; each request is
judged on ONE reading of the fleet's time its route pins,
`fleettime.Clock.Pinned`, so a proof the route admitted is not refused a body
read later), a backup's copy (`coord.BackupPoint.At`, a `Proved` its taker
stamps at the copy's start, or an operator's acknowledgement dates at receipt,
`Clock.ProvedAgo`; the trim's backup term counts it fresh only while the latest
is within `backup_max_age`, and the backup-age alarm reads its `Age` at the
latest, so no node trims on a copy past the policy), an assistant grant cut to its session's ends and its step-up
ceiling, a machine token's expiry (stamped once, in the mint's decide, from a
lifetime held to its ceiling as a duration: a ceiling stamped beside it would
be a second reading, which can refuse the longest lifetime), a password reset
link and a first password link, an invitation (its row and every SQL read of
the open ones, bounded by `DeadlinesPassedBy`), an artifact's ticket and
preview (a ticketed file's `max-age`, the whole seconds left on the clock
`Open` judges on, cut down; and the ready beacon's judge of a frame's ticket:
refused as ended only once it passes, and a report's time refused only past the
lifetime less the time left plus both edges' widths, four caps), an MCP
server's OAuth sign-in (the state and the coordination record), a seat's Slack
install link (the state, and its nonce's
claims, held for `coord.MaxClaimTTL` with each side's bound capped at a
quarter of that less the link's life, so the spent claim outlives every
honoured state), a check's running attempt (its `StartedAt` stamped at
the runner's latest, aged by the home's sweep at its earliest), a model's
device sign-in and check (each record's deadline and linger), a GitHub App
creation's state (its spent claim held as the install link's is), an agent
seat's grant beside its level (its expiry a `Lapse`, minted at the earliest
and judged at the latest, so no node honours it late, and off the credential
`seataccess.LapseLead` before it at the latest), a scheduled turn's wall-clock
cap (a `Deadline` minted where the turn begins, judged by its segments, the
completion poll and the collection, which end it never early), a spend, public
or admin act's held call (its `LapsesAt` a `Lapse`, minted where it is held and
judged by the approval route, the coordinator and the lapse sweep, so no node
honours it late), a Dashboard Assistant proposal's expiry (a `Lapse` minted by
`proposal.New` at the earliest and truncated down to the second its digest
binds, judged by `StateNow`, `Lapsed`, the hold's wait and the expiry
backstop's SQL bound, `proposal.ExpiredBy`, which nominates on the one pinned
reading `Lapsed` then decides on, so no node approves it, nor shows it
waiting, past it), a seat's save of a running session (its entry's `Until` on
the seat's save ledger a `Deadline`, so no node that charges the seat stops
counting it early), a resume held on its seat's conditions (its
`sandbox.Refusal.Until` and its run row's `HeldUntil` a `Deadline`: a budget
window's end (ADR-0019), a model's limit converted at receipt, or the
backstop minted where the claim is handed back, no later than the turn's cap;
judged by every claim's compare-and-swap, the waiter's poll, nudges and
turn-cap watch, and the coordinator's keeps and their re-fires, so no node
resumes it early), an artifact upload's hold on the reservation ledger (its
`until` a `Deadline`, minted where an intent or a publish reserves and judged by
every ledger change, the storage limit's room and a refusal's `Retry-After`,
so no node drops it before the collector could have taken its bytes; its
`expires`, the window's end on the intent's own clock, only times when a change
asks the store's window lease, which decides: a node ahead by the raw clocks'
whole difference, twice `objstore.AssumedClockSkew`, asks early and is
answered open), an Advisor finding's effect check (its `EffectDueAt` a
`Deadline` minted where a fix is applied, `advisor.EffectDueOn`, and judged by
every pass on its one pinned reading, `advisor.FleetReading`, so no holder
finds a fix ineffective early), the Advisor's cadence and a finding no run
confirms (each run's end a `Started`, aged by the duty's step and every pass
on that pinned reading, so a lease that moves to a node ahead runs no group
early and expires no finding early), the Advisor's alarm window (the week
its alarm classes read, pinned once per read and set against the log's stamps
of each raise and clear, so off by at most `WindowClockErr` and the log
leaders' disagreement, an episode's length the span its own tracker measured),
the Advisor's deep run (its start a `Started` minted once before it runs and
carried on its progress lines, so a holder closing it after its writer stopped
records that start whatever its own clock reads; shown running only while the
log's stamp of its newest line is recent on the pinned reading), a schedule
fire's settle (its `FiredAt` a `Started` its claimer stamps, carried through
the dispatch ledger and the usage history and aged on that pinned reading, so
no node counts a still-running turn's fire as having moved nothing),
and an OpenID Connect flight
(aged at the earliest, its start refused as not yet
stamped only past the latest plus `oidc.Skew`, each side's bound capped at a
quarter of that skew). A check box's
token is a backstop the attempt's row gates, so it is taken twice
`objstore.AssumedClockSkew` past its expiry on the verifying node's own clock
(`host.CheckTokenAllowance`): honest only because the row's ending is itself
clock-safe.

**The identity windows are capped at `fleettime.WindowClockErr` (10 s)**: a
credential's (a reset or first password link, a machine token), an
invitation's, a session's absolute and idle ends, and every end carried from
them (an assistant grant, a live view's timer, an artifact frame's ticket).
Each side's bound counts only up to it, so one is honoured at most 40 s late,
where `objstore.AssumedClockSkew` per side would allow four hours, twice the
raw clocks' two. A step-up proof takes the same cap the other way: never late,
refused at most 40 s early, where an hour a side would end a five-minute
window as it is taken. A healthy measure errs by about a second across regions
(two stamp-to-acks and the store clock's drift, ADR-0201); one wider is puts
taking seconds, or a round trip someone on the path inflated to stretch a
credential's life, and reads the raw clock instead. The cap is applied where
each window's clock enters: `iamdomain.NewWriter` and every row predicate and
SQL bound, `credential`'s expiry check, `session.New`, `auth.NewTokens` and
`auth.NewDelegations`, `iamapi.New`, `ticket.New`, `objectives.NewBeacon`, the founder seed,
`auth.New` (the guard's proofs) and `iam.Principal.Fresh`, which caps whatever
clock it is handed: a route's pinned reading keeps its one instant, held to
the cap only where freshness is judged. An agent seat's grant takes the
step-up's cap and polarity: never late, ended at most 40 s early, where an
hour a side would end a one-hour grant as it is minted. The cap is applied in
the grant's one mint (`config.SeatGrantLapseIn`, and `config.SeatGrantedAt`
beside it) and its judges (`SeatGrant.Live`, `SeatGrant.Left`), each held to
`fleettime.WindowClockErr`. A turn's cap, a held call's lapse and a save's count take
it too, each minted and judged on a clock held to it (the turn cap's
`engine.wallClockDeadline` and `turn.Settings`, `sandbox.PendingRun.PastDeadline`,
`sandbox.HeldLapseIn` and `HeldCall.Lapsed`, the save ledger's mint and
`live`): a turn's cap and a save end never early and at most 40 s late, a held
call's lapse never late and at most 40 s early. An upload's hold takes it in
its mint and every judge (`artifactupload`'s `holdClock`, beside `Reserved`),
never early and at most 40 s late. A proposal's expiry takes the held call's
polarity, applied in `proposal`'s one helper at its mint and every judge
(`Expired`, `ExpiredBy`, `ExpiresIn`): never late, and at most 40 s early and
the up to a second its truncation takes, 41 s. A held call's `HeldAt` stays
on its node's raw clock, so its lapse is checked against it as a shape alone:
within `objstore.AssumedClockSkew` and twice the cap of a day after it. The
Advisor's effect check and cadence take it too, minted and judged on clocks
held to it (`advisor.EffectDueOn`, `advisor.FleetReading`): never early, at
most 40 s late. A held resume takes it too, in `sandbox.PendingRun.Held`, the
coordinator's keeps and the backstop's mint: never early, at most 40 s late.

**An instant from outside the engine is converted at receipt**: the node that
receives it measures what is left of it on one reading of its own clock and
mints a deadline that far out on that reading, held to `fleettime.WindowClockErr`.
It travels as that deadline wherever the record carrying it has no store
stamp of the write being judged (one that has carries the duration,
ADR-0210). It is never early relative to the receiving node's reading at
receipt, and at most 40 s late; the receiver's own skew against whoever
stated the instant is inherent to reading it, as checking it against now
already is. A seat access lane's settling (`seataccess.Settling`) is one: the
syncing node converts its vendor's guess on the pass's reading
(`syncer.settlingOf`) from every step that wrote or may have, failed or
not, the lane keeps the one that ends last (`fleettime.Deadline.Later`), and every judge (`seataccess.ToolOf`, the sync,
Google Cloud's read-back bound and `googlecloud.GrantSettled`, each a span
past the settling built with `Deadline.Plus`) reads `seataccess.SettleClock`.
A watch's end is another: the registering node converts the `until` an agent
names on the reading it validated it against (`watch.Registration.End`,
rounded up to the microsecond its row keeps), and the duty's holder judges it
on `watch.Clock`. A watch's next run is minted the same way by the holder that
ran it (`watch.Run.Next`) and judged by whichever node holds the duty next.
A model's limit is a third: the node a resume meets it on converts the
vendor's retry instant, or its limit probe's next call, into the refusal the
resume is held on (`engine.atReceipt`); the probe's own instant stays that
node's. The founder seed's invitation id is judged rather than converted:
whatever runs the engine minted its instant, and the receiving node checks it
on one reading of its own clock with explicit allowances, `founderSkew` (five
minutes) ahead for the two hosts' clocks and `statelog.MintHorizon` behind for
the operation keys the ledger keeps (`engine.Engine.founderIDFresh`); the
invitation's expiry is minted on fleet time.

**A tracker read is asked at the fleet's earliest edge** (`worklet.TrackerNow`,
held to `fleettime.WindowClockErr` and read once per pass): every judgment it makes
is "has X passed" (an item's start, its due date through the company's day,
the stuck and quiet windows, the due grace), so a node ahead never judges one
early, and an "as of" it dates reads at most 2·`fleettime.WindowClockErr` behind.
The instant crosses the estate as the operation's own `now`, so there is no
wire change, and in a mixed fleet an older asker still sends its raw clock.
What the read judges against stays as written: `updated_at` and
`status_entered_at` are their writer's or the log's instants. A backfill of an
item's past flow is judged at the historical instant it rebuilds, never at a
fleet bound.

**Unmeasured, both edges are the node's own clock**, today's rule, never a
corrected one: the first beats after a boot, a node that cannot reach the
register, or a measure erring past `objstore.AssumedClockSkew` (or past a
tighter cap a window asks, `fleettime.Clock.WithinAtMost`). Then a deadline is
honoured late or refused early by the two raw clocks' difference, and an
unmeasured signer ahead of the fleet stamps a later expiry than it should.

## An event's instant

**The queue mints an event's instant as it publishes it.** An event whose
`timestamp` is zero takes the publishing client's mint (`queue.WithMint`,
applied in `queue.Options.Stamp` before any listener, consumer or broadcast
sees it); one that names an instant keeps it. The engine's mint is one
function: `Started`'s latest edge on fleet time held to
`fleettime.WindowClockErr`, read without waiting
(`fleettime.Clock.StartedMeasured`). Unmeasured it is the node's own clock,
and counted (`crewlet.event_instants.unmeasured`). So events two measured
nodes publish order on the fleet's time within 2·`WindowClockErr`, where raw
clocks put them as far apart as the nodes' skew.

**A node's measured instants are monotonic.** A measured instant is held at
the latest measured one the node minted before it, so a later measure with a
smaller `within` or a larger offset cannot reorder a seat's events. A held
stamp leads the fleet's time by at most 2·`WindowClockErr`: a measured stamp
is the fleet's time plus the measure's error plus its `within`, the error at
most `within` and `within` at most the cap (`WithinAtMost(WindowClockErr)` in
`newEventMint`, which `fleettime.Clock.read` applies: a measure past it reads
as none). **An unmeasured instant carries no fleet guarantee**, of order or of
monotonicity across the boot or a lapse past the cap: it is the node's own
clock, off by its skew (at most `objstore.AssumedClockSkew`), about 10 seconds
after a boot while its beats land and at most 40 seconds on failed beats
([deployment](../docs/guides/deployment.md#every-machines-clock)). It neither
raises nor reads the floor: raised by a fast clock, the floor would pin every
later measured instant for as long as that clock's skew; read by a slow one,
every unmeasured instant would pin to one stale instant as long. A client with no
mint stamps the wall clock (`fleettime.New(nil, nil)`), which steps back only
when the wall clock does, as every stamp did before the mint.

**Within 2·`WindowClockErr` is the worst case**, 20 seconds: fleet time
orders events better than raw clocks only where their skew passes about twice
a measure's `within`. A healthy `within` is about three round trips to the
register. Measured on one host (a 1 Gbit/s link, 30 beats, true skew zero):
0.8 to 1.2 ms on a member and 3 to 4 ms on a leaf, p50 to max, and two nodes'
leads differing by at most 4 ms. Inferred from those round trips: a few
milliseconds on a LAN and about seconds across regions, where NTP holds
clocks within 0.1 to 1 ms.

**So a wake takes the instant its change's sequencer gave it**, and a
thread's order does not rest on the band. A vendor's delivery wakes under the
vendor's own instant (Slack's message `ts`, Jira's and Confluence's
`timestamp`, Datadog's alert `date`, and on GitHub and GitLab a comment's, a
note's or a review's creation, the events that add to a thread), held to [receipt − the vendor's
retry window, receipt] at receipt (`notify.Sequenced`): a retry keeps its
instant, one ahead of the receipt is the receipt, and a payload with none is
the receipt. GitHub's and GitLab's instants are whole seconds before GitLab
19.0, and two replies within one fall back to arrival order, which the
dispatch's stable sort keeps. A domain's change wakes
under its log's broker instant (`changefeed.Record.StoredAt`), the instant
its rows order by, which the change feed reads off the record it relays and
every redelivery reads alike. The band applies only to events minted on
several nodes with no sequencer: a2a, the scheduler, and a code host's event
that adds to no thread.

**A producer that publishes one value more than once seals its instant from
the same mint as it builds it**: a held park notice, a coalesced record, the
two copies of an executor's launch and completion announcements. The instant
is half the store's `(event_time, event_id)` key, so a retry or a second copy
the queue minted anew would be a second row. a2a stamps a channel's row and
the wake it sends from one reading of the mint.

**The type is `Started`**: its readers order and age events, and its mint is
the edge that never ages one early. `Happened` would make every publish wait
for a measure. `events.Event.Timestamp` takes this type, its JSON unchanged
([#1406](https://github.com/crewlet/crewlet/issues/1406)); until then its
readers take it as a plain time.

Rejected, **the broker's stamp** (JetStream's message time) as the mint,
though a domain log's stamp a change feed relays is a wake's instant (above):

- the event store's row is written by the publishing node's publish
  listener (`observe.Writer`), which runs before any acknowledgement and
  sees no broker stamp;
- custody reads another stream, whose leader stamps another instant;
- a live feed hands the handler the event without the message's metadata;
- each re-publish of one value is stamped anew, and the instant is half the
  retry identity the store collapses on.

**The event log's history is cut on the fleet's time too.** Its sweep deletes
a row older than `store.EventRetention` before the earliest the fleet's time
may be (`fleettime.Clock.StartsAgedAt`), strictly, so a node whose clock runs
fast never sweeps early. A history read is asked at one reading's two edges
(`fleettime.Clock.AskedAt`): it floors `store.EventHistory` back from the
earliest, the edge the sweep counts from, so a read never reaches below any
node's sweep while the day of slack between the two exceeds twice the
measure's cap; it caps a window at the latest, which no row stamped at the
true time passes (one its producer stamped ahead, by up to twice its error,
comes in on a later read). The store reads no clock for either and refuses a
read that pins neither (`store.ErrUnasked`); a peer refuses a question
missing `floor_at`, or `at` where it caps a window, and is named in the
asker's coverage. What this node alone stamped, a custody batch's settle, ages
on its own clock. The usage publisher's floor, which a day must start after
to be derived again, is the same earliest edge less `store.EventHistory`: on
this node's clock, a fast one would skip a day the sweep still keeps whole.

## Why the obvious alternative is wrong

- **Read both sides at the fleet's estimate alone**: the two estimates err
  by up to `w_sign + w_judge` the wrong way, so a deadline can be refused
  early, which no deadline a person is given may be.
- **Carry the signer's `within` in the token**: a new field or format the
  older peer of a rolling upgrade cannot read, for nothing the stamped instant
  does not already hold.
- **Add an allowance on the judging side alone**: an allowance wide enough to
  cover raw clocks (two hours) keeps a fifteen-minute token alive nine
  times its life; fleet time keeps it within seconds.

## What this does not decide

A deadline a node signs and judges itself (the assistant's grants, held by a
node-local registry), tokens with no expiry or a lifelong one (the fleet's
own signatures, the MCP bridge's), and the long-lived box and OTLP tokens,
which stay on the verifying node's clock. Records the coordination store
times on its own clock (leases, and every stamp ADR-0210 judges) are
ADR-0201's sibling and stay as they are.

## Amendment: no A2A channel stamps an instant

The A2A channels this record counts among the producers with no sequencer are gone ([ADR-0215](0215-agents-meet-live.md)), and so is their gate.
