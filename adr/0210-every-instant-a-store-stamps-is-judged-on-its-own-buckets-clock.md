# ADR-0210: Every instant a store stamps is judged on its own bucket's clock

- **Status:** accepted
- **Authority:** `internal/coord`
- **Enforced-by:**
  - `coord.Stored[B]` and `coord.StoreNow[B]`, which make a stamp judged against another bucket's clock, or against a `time.Time`, a compile error
  - `internal/coord.TestAStampIsJudgedOnlyAgainstItsOwnBucketsClock`
  - `internal/coord.TestAMissingStampOrClockHasStoodForNothing`
  - `internal/coord/coordtest.TestTheSuiteCatchesAClaimThatDoesNotLapseAtItsOwnTTL`
  - `internal/engine.TestTheSpendsBucketIsOpenedAtTheLongestSpendClaimsLife`
  - `internal/api/setupapi.TestAStatesSpentClaimFitsTheSpendsBucket`
  - `internal/slack.TestALinksNonceClaimsFitTheSpendsBucket`
  - `internal/insights.TestASendClaimIsAgedOnTheStoresClock`
  - `internal/issuereport.TestASendClaimIsAgedOnTheStoresClock`
  - `internal/platformmail.TestNodesAnHourApartJudgeEveryMailOnTheRegistersClock`
  - `internal/platformmail.TestAnInvitationsMailIsAttemptedUntilItsLinksDeadline`
  - `internal/platformmail.TestAnInvitationsMailIsDroppedTwiceItsBoundAndALeadersSkewPastItsLink`
  - `internal/maintenance.TestANodeAnHourAheadJudgesEveryMarkOnTheRegistrysClock`
  - `internal/maintenance.TestAWorkerAnHourAheadJudgesEveryMarkOnTheBucketsClock`
  - `internal/maintenance.TestAMarkStampedOnOneNodeIsJudgedOnAnotherByTheRegistrysClock`
  - `internal/maintenance.TestAMarkStampedByOneWorkerIsJudgedByAnotherOnTheBucketsClock`
  - `internal/redeliver.TestABeatAfterAnHourWithNoNodeServingRecordsTheAbsence`
  - `internal/iamdomain.TestAPublisherAnHourOffTheLogResolvesTheSamePositions`
  - `internal/iamdomain.TestAnInstantTheBrokerStampedIsJudgedOnTheLogsClockWhateverTheNodeReads`
  - `internal/iamdomain.TestAFleetDeadlineIsJudgedOnFleetTimeWhateverTheLogsClockReads`
  - `internal/iamdomain.TestTheLogsClockIsReadOncePerTick`
  - `internal/iamdomain.TestEachColumnIsCollectedAgainstItsOwnCarriedInstant`
  - `internal/iamdomain.TestAnUnreadLogClockBoundsNothingTheLogStamped`
  - `internal/iamdomain.TestARecordTheLogsClockJudgesNamesTheFieldThatSaysSo`
  - `internal/iamdomain.TestTwoNodesStoreTheBrokersRevocationAndDeleteIdenticalRows`
  - `internal/sandbox.TestANodeADayOffJudgesABoxsAgeOnTheRunsBucketsClock`
  - `internal/sandbox.TestAReaderReadsAKeptBoxsAgeOnTheRunsBucketsClock`
  - `internal/sandbox.TestABoxTakenByANextTurnKeepsItsFirstLaunchsDate`
  - `internal/sandbox.TestAnUnreadRunsClockNeverReadsABoxAsYoung`
  - `internal/queue/jetstream.TestTheLogsClockIsTheOneItsRecordsAreStampedOn`
  - `internal/assistant/proposal.TestABrokerStampedWindowFiresAtItsEdgeOnTheLogsClockWhateverTheNodeReads`
  - `internal/assistant/proposal.TestAnUnreadLogClockPassesNoWindowTheLogStamped`
  - `internal/assistant/proposal.TestAWindowOnAStoredStampIsNeverEarlyOnTheBrokersNanoseconds`
  - `internal/assistant/proposal/approval.TestAClaimWindowClosesAtItsEdgeOnTheLogsClockWhateverTheNodeReads`
  - `internal/assistant/proposal/approval.TestAClaimOnAnUnreadLogClockIsRefusedRetryably`
  - `internal/assistant/proposal/approval.TestAnUnreadLogClockOffersNoRetry`
  - `internal/assistant/proposal/approval.TestAnApproverOnNoLogClockIsRefused`
  - `internal/api/assistantapi.TestABrowserClaimOnAnUnreadLogIsARetryableUnavailable`
  - `internal/assistant.TestTheReaperReadsTheLogsClockOncePerPass`
  - `internal/assistant.TestAnUnreadLogClockLeavesOnlyFleetExpiriesToTheReaper`
  - `internal/assistant.TestAServiceOnNoLogClockIsRefused`
  - `internal/assistantdomain.TestTheBackstopNominatesExactlyTheTurnsLapsedCloses`
  - `internal/assistantdomain.TestTheBackstopNeverNominatesABrowserCallEarlyOnTheBrokersNanoseconds`
  - `internal/assistant/evals.TestTheTwinHoldsATurnExactlyWhileLapsedSaysItWaits`
  - `internal/coord.TestASitOutAndAWaitAreJudgedFromTheRowsStampOnTheStatusBucketsClock`
  - `internal/coord.TestASitOutWithNoTimeLeftIsNotInForce`
  - `internal/coord.TestATimeLeftIsNeverReadBackShorterNorAWaitLonger`
  - `internal/engine.TestARetryClearsWhatWasOpenedBeforeTheAskOnEveryNodesOwnClock`
  - `internal/engine.TestANodeThatHearsLateKeepsWhatItOpenedAfterTheAsk`
  - `internal/engine.TestAnAskIsAppliedOnce`
  - `internal/engine.TestARetryHeardOnAnUnreadClockClearsAtTheHearing`
  - `internal/advisordomain.TestAHoldLapsesAtItsSpanFromTheLogsStampWhateverTheWritersClockReads`
  - `internal/advisordomain.TestAnUnreadLogClockLiftsNoHold`
  - `internal/advisordomain.TestTheExpiryKeepsAHeldKeyUntilItsHoldLapsesOnTheLogsClock`
  - `internal/advisordomain.TestAHoldStandsThroughItsStoredLapsesMicrosecond`
  - `internal/advisordomain.TestTheExpiryKeepsAHeldKeyThroughItsStoredLapsesMicrosecond`
  - `internal/advisordomain.TestTheRetentionCutsOnTheLogsStampsNeverARecordsInstant`
  - `internal/advisordomain.TestAZeroStampOrSpanCutsNothing`
  - `internal/store.TestAnUpgradedEstatesAdvisorRowsCarryTheLogsStamps`
  - `internal/engine.TestASitOutIsJudgedOnTheStatusBucketsClock`
  - `internal/engine.TestTheLatestWindowAcrossNodesIsTheOneWithTheMostLeft`
  - `internal/engine.TestAWaitIsCountedFromTheRowsStampNeverEarly`
  - `internal/engine.TestAWindowThatOnlyRunsDownIsNotRewrittenEachPass`
  - `internal/api/queries.TestAModelsWindowIsJudgedOnTheStatusBucketsClock`
  - `internal/coord.TestEveryEventOnAModelRowIsAgedFromTheRowsStampOnTheStatusBucketsClock`
  - `internal/coord.TestARowThisNodeBuiltKeepsItsSpansAsBuilt`
  - `internal/coord.TestAnAgeIsNeverReadBackLongerNorATimeLeftShorter`
  - `internal/coord.TestAWindowWithNoTimeLeftWrittenNeverTurnsOverOnItsRow`
  - `internal/coord.TestARefusalStandsOverAnAnswerNoYoungerThanItATieReadingRefused`
  - `internal/engine.TestARefusalIsOrderedAgainstAnAnswerByAgeOnTheStatusBucketsClock`
  - `internal/api/queries.TestAReaderAnHourOffItsWriterIsNeverEarlyOnStaleOrTurnover`
  - `internal/api/queries.TestTheNewestWindowAcrossNodesIsTheYoungerByAge`
  - `internal/api/queries.TestARefusalAndAnAnswerOnTwoNodesAreOrderedByAgeOnBothPages`
  - `internal/api/queries.TestASeatJobsNewestHomeIsTheYoungestByAge`
  - `internal/api/queries.TestARowWithNoSpansGoesStaleLateAndNeverTurnsOver`
  - `internal/api/queries.TestAMembersWorkInFlightDatesItsLastServeByItsAge`
  - `internal/engine.TestAPeersWindowSitsThisNodeOutNeverEarlyWhateverItsWritersClock`
  - `internal/engine.TestARestartEndsWhatBeganBeforeTheAskOnEveryNodesOwnClock`
  - `internal/engine.TestARestartAskIsAppliedOnce`
  - `internal/objstore/collect.TestACollectorAheadOfTheStoreDeletesNothingEarly`
  - `internal/objstore/collect.TestACollectorAheadOfTheStoreAbandonsNothingEarly`
  - `internal/objstore/collect.TestAStampExactlyAGraceOldIsKept`
  - `internal/objstore/collect.TestAStoreWhoseClockCannotBeReadHasNothingJudged`
  - `internal/objstore/s3obj.TestTheBucketsClockIsItsDateFlooredToTheSecond`
  - `internal/objstore/s3obj.TestABucketThatAnswersNoDateHasNoClock`
  - `internal/objstore/natsobj.TestTheBucketsClockIsItsStreamsTime`
  - `internal/objstore/memobj.TestContract`, `internal/objstore/natsobj.TestContract` and `internal/objstore/s3obj.TestContract`, each running objstoretest's `the_clock_reads_no_earlier_than_what_it_dated`
  - `internal/engine.TestARestartHeardOnAnUnreadClockRestartsAtTheHearing`
  - `internal/engine.TestARestartTriesAFailedSeatChildNowAndStartsItsScheduleAgain`
  - `internal/coord.TestALogWindowPassesOnlyPastItsEdgesMicrosecond`
  - `internal/statelog.TestATombstoneIsAgedOnItsLogsClock`
  - `internal/statelog.TestAnUnreadLogClockUncountsNobody`
  - `internal/statelog.TestAnEvictionIsEffectiveExactlyWhenTheGateSaysSo`
  - `internal/statelog.TestAnEvictionIsEffectiveOnlyOnceEveryLogHoldingItHasPassed`
  - `internal/engine.TestOnlyANodeNoLogCountsLosesItsBackup`
  - `internal/engine.TestAnEvictedNodesBackupIsForgottenOnceNoLogCountsIt`
  - `internal/engine.TestTheAgeFloorCutsOnTheLogsClockWhateverTheDutysClockReads`
  - `internal/engine.TestTheDayMeasuredIsTheLogsOwn`
  - `internal/engine.TestALogsCreationIsAgedWithRoomForTheClockThatStampedIt`
  - `internal/engine.TestADomainsLogClockIsReadOnlyWhereThisNodeRunsItsLog`
  - `internal/engine.TestTheMediaGateAgesAnEvictionOnTheExecutorLogsClock`
  - `internal/engine.TestTheReportReadsAnEvictionEffectiveOnItsLogsClocks`
  - `internal/engine.TestAnEvictionStopsEveryIdentityLogCountingTheNode`
  - `internal/gitlet/compact.TestAPublicationIsJudgedOnTheCodeLogsClockWhateverTheNodeReads`
  - `internal/gitlet/compact.TestAnUnreadCodeLogClockAgesNoRow`
  - `internal/gitlet/compact.TestAPublicationsIntervalIsNeverEarlyOnTheBrokersNanoseconds`
  - `internal/gitlet/mirror.TestAPullMirrorsLastSyncIsAgedOnTheCodeLogsClock`
  - `internal/atlasdomain.TestAnAgentsClaimIsStampedWithTheLogsInstant`
  - `internal/atlas.TestAnAgentsClaimPassesAWindowStrictlyOnTheLogsMicroseconds`
  - `internal/atlas/gather.TestAnAgentsClaimLapsesOnTheAtlasLogsClock`
  - `internal/agent/builtin.TestAnAgentsReconfirmIsJudgedOnTheAtlasLogsClock`
  - `internal/agent/builtin.TestAnAgentsReconfirmWaitsForTheAtlasLogsClock`
  - `internal/engine.TestTheAtlasToolsReadTheAtlasLogsClockWhereThisNodeRunsIt`
  - `internal/worklet.TestADutyNodeAheadDoesNotRepairALiveWritersEdge`
  - `internal/worklet.TestTheRepairIsNeverEarlyOnTheLogsClock`
  - `internal/worklet.TestAnUnreadLogClockRepairsNothing`
  - `internal/worklet.TestEveryNodeKeepsTheEdgesBrokerInstant`
  - `internal/executordomain.TestASealedBoxAgesFromTheLogsStampWhateverItsAttachSays`
  - `internal/executordomain.TestASealedBoxIsNeverAgedEarlyOnTheBrokersNanoseconds`
  - `internal/executordomain.TestASecondNamingKeepsTheFirstNamingsStamp`
  - `internal/engine.TestASealedBoxIsAgedOnTheExecutorLogsClockWhateverTheNodeReads`
  - `internal/engine.TestAnUnreadExecutorLogClockAgesNoSealedBox`
  - `internal/coord.TestTheFleetViewIsFreshestFirstByTheStoredInstantThenByNodeID`
  - `internal/engine.TestAPeerCountsWhileItsRowIsFreshInTheStoreWhateverItsClock`
  - `internal/engine.TestAGhostStopsCountingOnceItsRowHasStoodTheBoundOnTheStoresClock`
  - `internal/engine.TestAnUnreadApplyStatusClockFailsOpenAsAnUnreadPlaneDoes`
  - `internal/engine.TestAPeersRowIsJudgedOnAClockReadAfterIt`
  - `internal/seataccess.TestARequestLapsesOnTheRegistersClockNotItsAskers`
  - `internal/seataccess.TestAnUnreadRegisterClockLapsesNoRequest`
  - `internal/seataccess.TestTheOpenRequestsAreEveryOneStillOpen`
- **Tag-status:** unreleased

## The decision

**An instant the coordination store stamps is judged only against the same
bucket's clock, read now.** coord/kv's stamp is the stream message's
timestamp, which the bucket's stream leader puts on it; a record's life, its
absence mark, a mail's attempts and deadline, a mailbox's retirement, the
webhook edge's absence and a peer's apply status (counted toward a node's
posture until it has stood four reconcile intervals; its node's own instant
is shown, and the fleet view is ordered by the stamp) are each judged against
that bucket's clock (`coord.StoreNow[B]`), never the reading node's. The bucket is the type
parameter of both, so the declaration is the gate. A mark is written with no
stamp, resolved on read to its revision's, and carried forward on every write
after, so no writer's clock enters it.

**A span a writer knows travels as a span, judged from the stamp.** A model's
status row carries what its window had left and how long its first parked
seat had waited when the row was built, how long ago its last answer, its
last failure, each limit reading, each fleet home and each piece of work in
flight were, and what each reading's window had left; a reader judges all of
them from the row's stamp on the node status bucket's clock: built before the
stamp, a window ends late by at most the write and a wait or an age counts
short, never early while one leader stamps and judges. So the newest report,
a refusal against an answer (a tie reads refused) and a member's last serve
are ordered by age, alike on the Models page, in the Fleets view and in the
model alarms, and a node's plan takes a peer's reading restated on its own
clock from them, once, at its first hearing.
A person's retry of a model, or restart of an MCP server, is an ask, which each
node applies once, clearing what it opened, or restarting what it started,
before the instant it heard the record less the record's age on the register's
clock; the asker's own instant is shown, never judged. An agent's grant
request ages the same way: its month (`seataccess.RequestTTL`) runs from the
register's stamp, read after the list, and lapses it from the open requests
and the sweep, which deletes it; its `AskedAt` is only shown. Unread, the
sweep deletes nothing and every request stays open. A reading judged only where it was gathered (the model
alarms', the Models page's) restates what is left as an instant on the
gathering node's clock, read after the bucket's.

**A claim carries a duration, not a deadline.** The record holds its ttl and
lapses at its revision's stamp plus the ttl, on the claims bucket's clock; the
caller passes no instant. A spend claim, which must outlive the thing it
spends, is held for at least that thing's life plus both sides' clock error
plus twice `objstore.AssumedClockSkew`, and its bucket keeps every message at
least that long.

**A log's stamp is judged on that log's clock the same way.** The identity
log's leader stamps every trail row's `broker_at` and every instant its applier
stores: a session's end, an invitation's redemption, a credential's
revocation. The retention sweep's publisher reads that log's clock
(`iamdomain.LogClock`) once a tick, resolves the trail's horizons on it and
carries `Closed`, the row grace before it, for those instants. A deadline
issued on the fleet's time (a session's absolute deadline, an invitation's
expiry, a credential's) stays on it, carried as `Expired` at its earliest edge
(ADR-0203). Every node deletes by the carried values, so no node's clock, the
publisher's included, moves a row. A tick that cannot read the log's clock
carries no horizon and no `Closed`, and those rows wait for one that can; no
other clock stands in. The applier stores a revocation as the broker's instant
of the record that made it, kept by every later record, and the document keeps
its writer's only to order what a full set drops. Both change what an apply
does, so each is a versioned field of the identity log's records
(`Sweep.Closed`, `Credential.RevokedAt`), and an older build retains a record
carrying one rather than apply it another way.

The assistant log's leader stamps a proposal's `CreatedAt` and `DecidedAt`,
and the windows that age them are elapsed time on that log's clock
(`coord.LogReading`), read once per request or reaper pass: a browser
call's claim and report windows with their grace, the expiry backstop's
cutoffs, and a write's `UnknownAfter`. A proposal's own expiry stays on the
fleet's time. Unread, none of those windows has passed: the backstop nominates
by expiry alone, no write reads unknown, and a claim is refused as
unavailable, never as late.

The tracker log's leader stamps a dependency edge's `broker_at`: the
applier writes the instant of the first record that carried the edge and
keeps it on every later one. The one-sided repair ages it on that log's clock
(`worklet.LogClock`), read once a pass. Unread, it repairs nothing.

The runs bucket's leader stamps every revision of a sandbox run. A box is
dated at the revision that opened the launch it was made for (`launch_opened`,
resolved on read and carried forward as a mark is), which precedes every
checkout in it, and a box a next turn takes or restores keeps its first
launch's date. Every judge of a box's age (its keep, the kept take, the kept
watch, a restore, a relaunch and a reader asking whether one would continue in
it) reads the runs bucket's clock (`sandbox.PendingStore.RunsNow`); unread, no
box is continued in. The box's age and its token's life together stay inside
the grace an expunge keeps a deleted branch's commits for with four times
`objstore.AssumedClockSkew` and four times `fleettime.WindowClockErr` to spare,
held at compile time by gitlet's `land.go`, so `sandbox.KeptBoxMaxAge` is
derived from that grace rather than chosen.

The executor log's leader stamps a sealed box's `made_at`, the instant of the
record that first named it, which a second naming keeps. The trash reaper
releases the box `sandbox.KeptBoxMaxAge` past that stamp on that log's clock,
read once a pass, never by the box's date, which the runs bucket's clock
stamped. The naming follows the launch that dated the box, so none is released
early; one outlives its last restore by at most its seal less that launch, at
most `KeptBoxMaxAge`, which nothing restores. Unread, it releases none.

Every log's trim ages that log's stamps on its clock (`coord.LogReading`),
read once a tick after its state: `min_age` cuts the records' stored instants,
the day a log's intake is measured over ends at it, and an eviction's fence
window ages its tombstone, wherever a counted set is taken (the trim, the
retention report, the snapshot loop, the object collector and the executor
log's readers). A log's creation instant is its creator's clock, so it reads
settled only with twice `objstore.AssumedClockSkew` of room. A backup point is
no log's stamp: its taker stamps it on the fleet's time (ADR-0203). Unread, no
tombstone ages, so nobody is uncounted, and the tick neither publishes nor
purges that log. The code log's push and publication instants pace Gitlet's
publications, and a pull mirror's last sync its next, on that log's clock read
once a pass; a node's own marks (when it first listed a tail, its last
attempt) stay on its own clock. Unread, only a repository never published is
published, by its own wait, and no mirror already synced is synced.

The atlas log stamps an agent's claim: its writer leaves the claim's instant
off the record, as a person's, so the applier stores the broker's. The fold
lapses an agent's claim and marks it stale, and the agent tools judge when a
seat's own claim is due again, on that log's clock read once per read of the
atlas (`gather.Request.Clock`). Unread, no claim lapses or goes stale, and a
record that turns on its own claim's age is refused retryably. Whether an
entry was used recently stays on the reader's own clock: a month against
stamps from several writers, which a skew shifts by at most that skew.

A dismissal on the advisor log carries its hold as a span, and the applier
stores its lapse as the broker's instant of the record plus that span, so
every node stores the same one. The writer judges it on that log's clock
(`advisordomain.LogClock`), read only for an opening a dated hold covers;
unread, the hold stands and the opening is refused as held, never admitted.
The retention keeps a held key until its lapse, on the expiry record's own
broker instant, and cuts every other row the same way: the expiry carries each
retention as a span, and the applier deletes what it stamped longer ago than
that span before the expiry's own stamp, never by an instant a writer's clock
put in a record. A zero stamp (nothing stamped yet) or a zero span cuts
nothing. A span changes what an apply does, so each is a versioned field
of the expiry (`Expiry.ClosedFor` and its like), and an older build retains the
record.

**The object store's backend is a store too.** It dates every object's
`Written` and every unfinished upload's `Started` on its own clock, which it
answers (`objstore.Backend.Clock`): an S3-compatible bucket's response `Date`,
floored to the second, the `nats` bucket's stream time, the twin's own. The
collector reads it once, as a pass begins, and deletes or abandons only what
it stamped strictly more than the grace before that reading, so a floored
reading judges late, never early. A backend answering no time
(`objstore.ErrNoClock`) ends the pass incomplete and reported, deleting and
abandoning nothing; neither the node's clock nor a LastModified stands in. A
key's mint instant is its minter's clock, judged on the collector's own within
`objstore.RecordWithin`'s allowance (ADR-0027).

A log stores its broker's instant floored to the microsecond, so every judge
of a stored log stamp compares strictly in the store's microseconds: a window
passes only once the reading's microsecond is past the stamp's plus the
window. None passes early, and one passes at most a microsecond late.

ADR-0201 measures every node against the fleet and states the premise this
rests on: exact while one leader stamps and judges, off by two members'
disagreement across a failover. For a window that ages a stamp, that
disagreement, at most twice `objstore.AssumedClockSkew`, can fire it early:
a write read unknown and offered a Retry while it can still land.

## Why not

Judging a store's stamp on the reader's clock, with an allowance of twice
`AssumedClockSkew`, was the rule this replaces. It turned an hour's skew into
two hours of lateness at every site and still failed early wherever the
allowance was left out. A node an hour ahead took over a claim still held,
sent a mail twice, and silenced the webhook edge's beat for an hour. Reading the bucket's clock costs one read
per judgment, already on the path that read the record.
