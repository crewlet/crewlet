# ADR-0204: A conversation's box outlives its turn

- **Status:** accepted
- **Authority:** `docs/concepts/code-sandbox.md`
- **Enforced-by:**
  - `internal/sandbox.TestAConversationsNextTurnContinuesInTheBoxItsLastTurnLeft`
  - `internal/sandbox.TestABoxIsKeptOnlyForANextTurnThatCanContinueInIt`
  - `internal/sandbox.TestAKeptBoxHoldsNoCredentialItWasHanded`
  - `internal/sandbox.TestEveryValueIsRecordedBeforeItIsInTheBox`
  - `internal/sandbox.TestABoxTakenAgainIsScrubbedOfItsUnfinishedLaunchFirst`
  - `internal/sandbox.TestALaunchInItsTurnsBoxRecordsWhatItHandsItFirst`
  - `internal/sandbox.TestABoxOfAnUnknownHomeIsNeitherTakenNorSealed`
  - `internal/sandbox.TestEveryFieldALaunchHandsItsBoxIsAccountedFor`
  - `internal/sandbox.TestNoSweepReclaimsAKeptBox`
  - `internal/sandbox.TestTheWatchReleasesAKeptBoxNoNextTurnCanTake`
  - `internal/sandbox.TestKeptBoxesStayWithinTheNodesBudgetLongestIdleFirst`
  - `internal/sandbox/homecache.TestAScrubRemovesEveryPathHoldingAValue`
  - `internal/sandbox.TestOneNextTurnTakesAKeptBox`
  - `internal/sandbox.TestAKeptBoxOutlivesItsEngine`
  - `internal/sandbox.TestABoxWhoseHomeLeftTheDiskIsFoundGone`
  - `internal/sandbox.TestRecordsThatCannotBeReadAreAnErrorNeverNone`
  - `internal/sandbox.TestARecordsWriteThatLandedIsNeverSaidToFail`
  - `internal/sandbox.TestALaunchCutAfterItsTakeTakesItsBoxBack`
  - `internal/sandbox.TestATakenBoxItsTakerLeftIsReleasedByTheWatch`
  - `internal/sandbox.TestAFailedLaunchGivesItsConversationsBoxBack`
  - `internal/sandbox.TestABoxIsGivenUpAfterThreeFailedLaunches`
  - `internal/sandbox.TestABoxNotClearedWaitsWithWhatItWasHanded`
  - `internal/sandbox.TestABoxLeftInALaunchIsGivenBackByTheNodesPass`
  - `internal/sandbox.TestALaunchWaitsForItsBoxToBeGivenBack`
  - `internal/sandbox.TestAnEndingFinishedAfterTheGiveBackLeavesTheBox`
  - `internal/sandbox.TestAHomeThatCannotBeClearedIsGivenUp`
  - `internal/sandbox.TestAHomeASetupBeganInIsGivenBackCleared`
  - `internal/sandbox.TestAHomeNoJobStartedInWaitsAgainHoweverItsPodEnds`
  - `internal/sandbox.TestABoxIsReclaimedOnlyWithNoRecordNamingItKept`
  - `internal/sandbox.TestATurnWhoseBoxALaterOneKeptIsToldItWasTaken`
  - `internal/sandbox.TestNoSweepReclaimsABoxItsEndingMayStillKeep`
  - `internal/sandbox.TestASealedBoxIsNeverBothTakenAndRestored`
  - `internal/sandbox.TestAnEndingRunAgainNeverTouchesTheBoxItKept`
  - `internal/sandbox.TestATurnsEndWaitsForItsRowToSayItsBoxIsDoneWith`
  - `internal/sandbox.TestABoxAnEndingLetGoIsNeverKeptLater`
  - `internal/sandbox.TestAnUnansweredKeepLeavesItsBox`
  - `internal/sandbox.TestAStoreSilentAltogetherCostsNoBox`
  - `internal/engine.TestANodeWhoseStartsKeepFailingIsSilent`
  - `internal/sandbox.TestABoxWhoseRecordsCannotBeReadIsReclaimedAtItsEnding`
  - `internal/sandbox.TestASettledBoxItsEndingHasYetToKeepSharesTheBudget`
  - `internal/sandbox.TestAnUnreadClockFailsNoCountOfTheHeldBoxes`
  - `internal/sandbox.TestATakenBoxIsSealedForNobody`
  - `internal/sandbox.TestABoxOfAWipedVolumeStaysGoneOnceTheNodeKeepsAnother`
  - `internal/sandbox.TestAHomeWhoseKeepLandedUnansweredStaysForItsNextTurn`
  - `internal/sandbox.TestAHomeWhoseRecordCannotBeReadStaysForItsNextTurn`
  - `internal/engine.TestAKeptBoxOutlivesANodeThatDiscardsItsStore`
  - `internal/config.TestTheKeptBoxBudgetIsHeldToItsRange`
  - `internal/agent/prompts.TestARunInTheKeptBoxIsToldItsWorkIsThere`
  - `internal/agent/runner.TestANextTurnIsBriefedForEveryBoxItMayGet`
  - `internal/sandbox.TestANextTurnOnAnotherNodeIsToldItsBoxIsThere`
  - `internal/executordomain.TestARowSaysWhichNodeKeptItsTurnsBox`
  - `internal/sandbox.TestANextTurnWhoseSetupChangedStartsInANewBox`
  - `internal/sandbox.TestAKeptBoxIsTakenFromTheStateItIsIn`
  - `internal/sandbox.TestANextTurnIsToldWhatTheTakeFoundOfItsBox`
  - `internal/sandbox.TestAnEndNamesItsKeepingNodeOnlyOnceEveryReaderReadsIt`
  - `internal/engine.TestAnEndNamesItsKeepingNodeOnlyOnceEveryLogReaderReadsIt`
  - `internal/agent/runner.TestTheOpeningFrameStatesTheBriefForTheBoxTheLaunchGave`
  - `internal/sandbox.TestAnEvictedKeptBoxIsSealedAndRestoredForItsNextTurn`
  - `internal/sandbox.TestATakeOnTheNodeStopsItsBoxsSealAndContinuesInPlace`
  - `internal/sandbox.TestABoxNotSealedIsDeletedAtItsEviction`
  - `internal/sandbox.TestARestoreCutShortIsFinishedByItsTurnsRelaunch`
  - `internal/sandbox.TestASealedBoxThatCannotBeRestoredIsReleased`
  - `internal/sandbox.TestABoxSealedAgainstItsCachedHomeComesBackWhole`
  - `internal/sandbox.TestAnArchivedBoxWritesOnlyBeneathItsStaging`
  - `internal/sandbox.TestARestoreIsNotWholeUntilItsStreamEndsWhole`
  - `internal/executordomain.TestASealedBoxOpensOnlyUnderItsOwnRow`
  - `internal/executordomain.TestNoBoxArchiveOutlivesItsSession`
  - `internal/executordomain.TestASeatsBoxesAreHeldToItsBudgetOldestFirst`
  - `internal/executordomain.TestASealedBoxIsTakenByTheLiveTurnContinuingIt`
  - `internal/executordomain.TestABoxPastItsBoundIsNeverSealed`
  - `internal/engine.TestABoxIsSealedOnlyIntoABucketEveryLogReaderReads`
  - `internal/engine.TestAnAgedSealedBoxIsReleasedByTheReaper`
  - `internal/sandbox.TestAnAskedBoxIsSealedAheadOfTheEvictionsAndAnsweredOnceNamed`
  - `internal/sandbox.TestWhileTheDiskIsShortTheEvictionsAreSealedBeforeAnyAsk`
  - `internal/sandbox.TestASecondAskWaitingIsToldBusyAtOnce`
  - `internal/sandbox.TestAnAskNobodyWaitsForNamesNothingAndKeepsTheBox`
  - `internal/sandbox.TestAnAskWhoseWaitRunsOutWhileItsBoxIsSealedNamesNothing`
  - `internal/sandbox.TestAKeeperWithdrawingAnswersItsWaitingAsksWithdrawn`
  - `internal/sandbox.TestAnAskSealsOnlyUnderItsLicence`
  - `internal/sandbox.TestABoxAFailedLaunchTookIsGivenBackForATurnElsewhere`
  - `internal/engine.TestAnArchiveAskReplayedAfterTheNodeRestartsSealsNothing`
  - `internal/engine.TestAnArchiveAskThisBuildCannotReadIsRefusedAtOnce`
  - `internal/engine.TestAnArchiveAskIsCarriedOutOnlyForTheSeatsHolder`
  - `internal/engine.TestAKeeperNobodyAnswersForIsWaitedFor`
  - `internal/engine.TestANextTurnStartsFromItsKeepersAnswer`
  - `internal/engine.TestANextTurnRestoresOnlyTheRowItsKeeperNamed`
  - `internal/sandbox.TestANextTurnWhoseKeeperDidNotMoveItsBoxIsToldWhy`
  - `internal/sandbox.TestAConversationsKubernetesHomeIsKeptOnAClaimAnotherNodeTakes`
  - `internal/sandbox.TestAKeptHomeIsForgottenOnlyAsItWasRead`
  - `internal/sandbox.TestACellKeepingItsOwnBoxesIsHeldToNoNodeBudget`
  - `internal/sandbox.TestACellsOwnRecordIsDroppedForASetupChangeOnlyByALaterRevision`
  - `internal/sandbox.TestAKeptHomeNoNodeReachesIsToldItsStorageWasUnreachable`
  - `internal/sandbox.TestAKeptHomeIsMountedOnlyByTheTurnThatTookIt`
  - `internal/sandbox.TestAKeptHomeWhoseSetupChangedIsToldSoAtItsTake`
  - `internal/sandbox.TestAKeptHomeTakenIntoANewBoxIsToldWhatWentWithTheOldOne`
  - `internal/sandbox.TestATakeWhoseStartFailsLeavesNoPodOnItsHome`
  - `internal/sandbox.TestAFullClaimQuotaEvictsTheHomeKeptLongestAgo`
  - `internal/sandbox.TestANewHomeTheSchedulerRefusesForItsClaimGivesWayToThePodsOwnHome`
  - `internal/sandbox.TestANextTurnIsCountedByWhyItsKeptHomeWent`
  - `internal/sandbox.TestAHomeTakenSinceItWasReadKeepsItsClaimAndIsToldTaken`
  - `internal/sandbox.TestAHomeLetGoBeforeItsNextTurnIsToldWhy`
  - `internal/sandbox.TestAHomeThatWentBeforeItsTakeLandedIsCountedByWhy`
  - `internal/sandbox.TestAWatchThatJudgedAHomeBeforeItsTakeLeavesItTaken`
  - `internal/sandbox.TestAKeepRecordsItsHomeOnceItLandedAndOverNoTake`
  - `internal/sandbox.TestATakenHomeIsRecordedTakenHoweverItsTakeEnds`
  - `internal/sandbox.TestATakenHomeIsRecordedTakenByWhateverEndsItsBox`
  - `internal/sandbox.TestALaunchThatCannotAskForItsHomeEnds`
  - `internal/sandbox.TestALaunchThatEndsInItsTakeGivesTheHomeBack`
  - `internal/sandbox.TestAHomeNoLongerThisTakesIsNotGivenBack`
  - `internal/sandbox.TestAHomeThatCannotBeGivenBackIsNotDeleted`
  - `internal/sandbox.TestABoxesEndOutwaitsAStoreThatIsAway`
  - `internal/sandbox.TestANoteOfATakenHomeLeavesTheDeleteHalfTheTeardown`
  - `internal/sandbox.TestATakesDropWritesTheTakenHomeOnce`
  - `internal/sandbox.TestAHomeWhoseLastSetupIsUnknownEndsWithTheBoxThatTookIt`
  - `internal/sandbox.TestABoxWaitingOnThisNodeIsLetGoWhenItsConversationMovesToTheCluster`
  - `internal/sandbox.TestABoxKeptOnANodesDiskIsNotAskedOfTheCell`
  - `internal/maintenance.TestWhyAKeptHomeWentIsSweptAtTheAgeItsBoxIsContinuedIn`
  - `internal/sandbox.TestTheThirdFailedRestoreMakesANewBoxBesideTheSealedOne`
  - `internal/sandbox.TestWhatSaysNothingOfTheSealedBoxCostsItNoTry`
  - `internal/sandbox.TestAnEngineThatDiesInARestoreHasTriedIt`
  - `internal/executordomain.TestOneTakeOfASealedBoxIsCountedOnce`
  - `internal/engine.TestAMessageWaitsForItsConversationsBoxAsLongAsAnOutageLasts`
  - `internal/engine.TestAnOutageCostsAWaitingConversationOneTurn`
  - `internal/executordomain.TestATakeCutShortIsFinishedByItsRelaunch`
  - `internal/executordomain.TestABoxPassesOnlyFromTheHolderItsTakerRead`
  - `internal/sandbox.TestWhoHoldsASealedBoxIsItsRunsToSay`
  - `internal/executordomain.TestTheNewestTurnsWorkWinsOverAnOlderSealedBox`
  - `internal/sandbox.TestAnUnansweredReleaseIsAskedAgain`
  - `internal/sandbox.TestAnOutageDeletesNoKeptBox`
  - `internal/sandbox.TestAShortDiskDoesNotWaitAnOutageOut`
  - `internal/sandbox.TestABudgetSomebodySetIsNotPassedInAnOutage`
  - `internal/sandbox.TestABoxBeingNamedIsNeverBothTakenAndRestored`
  - `internal/sandbox.TestABoxOpensAgainOnlyOnceItsNameCanNoLongerLand`
  - `internal/executordomain.TestWhatCameOfABoxesNameIsReadOffItsOperation`
  - `internal/sandbox.TestABoxIsKeptByItsHostWhenItsSeatHasMoved`
  - `internal/engine.TestASilentNodeIsGoneOnceTheHostGraceIsOver`
  - `internal/sandbox.TestAHolderWaitsForABoxsHostAsLongAsItMayKeepIt`
  - `internal/sandbox.TestAHostAsksWhoseABoxIsBeforeItDropsIt`
  - `internal/sandbox.TestAHostSaysThatItIsAtTheKeep`
  - `internal/sandbox.TestAHostThatKeepsNoBoxSaysSoAtOnce`
- **Measured:** boxes at their turn's end sealed to delta archives of 184 MB with a checkout only, 293 MB for a Node project and 1,253 MB for a Go build, whose box held 4.08 GB on disk; a Go build's box (1,047 MiB sealed) sealed cold in 62-66 s and a synthetic box at the 1,280 MiB bound in 66-71 s (unpaced, one cold seal 168 s under a disk spike), five runs each on two cores uploading at 22 MB/s, the slowest store pace the seal's codec still outruns; the bound box restored in a median 45 s. A kubernetes home's node-local floor, on kind (Kubernetes v1.37.0, one node, the `local-path` provisioner, no attach) over five rounds with a home of 46,900 files and 3,484 MiB: a new claim bound 2.1-3.4 s after it and its first pod were made, that pod ready at 3.7-4.7 s; a new pod on the kept claim ready in 0.6-0.9 s, every file and byte there; a deleted claim's volume gone in 5.2-10.1 s. A cloud volume's attach, and a force-detach from a lost node, come on top
- **Cost-when-tried:** a fresh box for every turn (#2213) left the continued session remembering tools, builds and uncommitted work its box no longer held
- **Tag-status:** unreleased

## The decision

**A box outlives its turn for its conversation's next turn**, in two tiers,
each the fallback for the one before:

1. **Kept where it ran.** At a settled ending a `container` or `direct` box
   that served a conversation whose session was kept is stopped, not
   reclaimed, and recorded in a file beside it, under the box root. Only
   the **head turn's** box is kept: never a box whose turn a later-reading
   turn of the conversation already ended after (a sibling). The
   conversation's next turn on that node takes it by a compare-and-swap on
   the record, so one next turn continues in it and every other starts in a
   new box, told so. The turn's end on the executor log names the node that
   kept its box (`executorkeep.Ending.KeptOn`), so a next turn launched on
   another node starts in a new box, told where its box is; written only once
   every node applying the executor log reads it, so during a rolling upgrade
   such a turn is told only that its box is new (`unknown_host`). A `kubernetes`
   box is kept where it is opted into with a StorageClass: its home is a
   PersistentVolumeClaim, the claim is the kept box and its own record, read
   by every node, and any node's next turn takes it into a new pod by a write
   at the version it read. Its end names no node, and it is never archived. A
   node's watch drops it for a changed setup only under a later revision than
   the one its claim records, so a node not yet on the newest revision never
   deletes a home kept under it. Why a home went is the one thing its claim
   cannot hold, since it goes with it: the coordination store keeps it
   (`kept_home`, one record per turn that left a home), which every node
   reads and which needs no second copy of the home's own record. Whoever
   deletes the claim writes the reason first, so a crash between the two
   leaves a reason beside a home still kept, which the take reads first. Once
   the claim holds the keep, the keep creates the record as `gone`, so a claim
   deleted outside the engine is told from one never kept, and a keep that
   failed leaves none. Every write is a compare-and-swap, and `taken` is
   replaced only by its taker's own reason (storage no node reached, or a last
   setup not known), which nothing replaces, or by `gone` again where the taker
   gives the home back: a deleter that judged the claim before the take lands
   after it. The taker writes it again at its keep or its
   drop, and the orphan sweep for a taker that died. While a taken home's box
   lives its claim names the taker, and goes with the box's pod where nothing
   keeps it, so the pod names the turn that left the home, and whatever ends
   the box writes `taken`, or its taker's own reason, before deleting the pod:
   no node has to remember that the store was away at the take. A write the
   store refuses blocks neither the keep, the take nor the delete: a keep's
   counts an outside deletion as `not_kept`, a reason's leaves `gone`, and so does
   `taken` where the store refused it at the take and at every write after
   (its taker's drop and its box's end try past an election of the store's
   leader), or at the take alone and the pod was then deleted outside the
   engine. The maintenance sweep, not the cell, removes a record seven days
   after its last write, so a company that drops the cell keeps none. The engine's account gets, lists,
   creates, updates and deletes claims in the boxes namespace, and nothing more (no
   watch or patch); it reads the StorageClass only where granted and leaves
   it unchecked where refused. `crewlet-operator` grants those verbs and no
   StorageClass read; it checks the class itself and names it to the engine
   only while the class binds at first consumer and reclaims by Delete; its
   admission accepts from the engine only home claims of that class, each of
   at most `home_bytes`, and refuses any resize; and it bounds them with a
   quota on their count, so they hold at most that count times `home_bytes`.
   A `requests.storage` bound would refuse the expansion of other volumes
   sharing the class
   ([Box Pods](https://github.com/crewlet/crewlet-operator/blob/main/docs/reference/box-pods.md)).
2. **Archived only when it has to move**: sealed to the object store when the
   next turn lands on another node or the node needs the room, never at a
   drain, which every rolling upgrade runs.

**A sealed box is its home alone, as the session is one object**: a tar
keeping hard links, gzip at level 1, and `internal/secrets`' sealed stream
under associated data naming the seat, the turn and the object, streamed into
one object of the object store's new `expendable` standing (nothing is owed it:
its reader starts in a new box), named by a row of `executor_box_archives` the
log's applier releases with its turn's session at every site through one
helper. A container box whose home began as a cached home the node still holds
is sealed as its delta from that home, deletions listed; every other box
whole. The restore takes the row for its turn on the log first, untars through
`os.Root` into a staging directory keeping nothing until the stream
authenticates to its end, and releases the row once its run is attached. One
box seals to at most 1,280 MiB and a seat's sealed boxes to its
`max_box_archive_bytes_per_seat`, the oldest released first. Only on `s3`, and
only once every node applying the executor log reads the record.

**A sealed box is deleted only once the log has said what came of its name.**
Deleted at a name nobody answered, its work is lost where the name did not
land; taken in place, it is two copies of one work where it did. So the box's
own record holds the name before it is asked, closed to every take, and its
node asks that name again under one operation until the log answers, from its
operation ledger as much as from the row: a row that is gone says nothing of
whether it ever was. It opens again only past the time its object may be named
in, on a ledger that reaches back to the name and holds none.

**A next turn on another node asks the keeper to seal the box**, over a
fleet-signed channel on the keeper's own subject, naming the keeper's boot so
a replay after a restart seals nothing. The licence has three parts, each read
before the seal and the last again before the name: the base turn's row names
a session of the asked conversation and the keeper as its box's keeper; the
keeper's own record holds the box waiting for that seat, given back first where
a failed launch took it; and the asking process holds the seat's lease. The asking turn's run row cannot serve: at a
first launch it is written after the probe that asks. The keeper answers once
the log names the box, with the object the
asker restores only if the row names it. Asked seals share the node's one seal
at a time and go ahead of its evictions, one waiting at most (a second is told
busy at once), except while the box disk is short of its floor: then the
evictions go first, so free space waits on an ask only for the seal already
running. An asker whose wait ran out, counted on the keeper's own clock from
the ask's arrival, or that lost the seat, before the name leaves the box kept
as it was and nothing named. One that gives up after the keeper's
last check leaves a sealed box for a turn its conversation has moved past,
released with that turn's session and held meanwhile to the seat's budget.
The asker waits a stated bound, two seals at the bound at the slowest
measured plus the crossings, before its lead is written; an ask nobody serves
(a keeper gone, or an older build) is answered by nobody at once, so only a
keeper that is there costs a wait. It restores only the row a `linearizable`
read after the answer names with the answer's object. A keeper that is busy,
slow, stopping, or starting again, however many of its starts fail, still has the
box, so the launch ends and its message waits, until the box is past its age or
somebody evicts the node. A turn whose messages are settled
and cannot wait, a meet's start or a resumed one, asks for fifteen minutes
instead and then starts in a new box, as one whose keeper refuses or is gone
does at once, told why.

**No credential is kept.** Every file the engine wrote from a credential is
removed at the stop, and the box's home is scanned for every value the run was
handed by the home cache's own scan (`homecache.Scrub`); a path holding one is
removed and named to the next turn. The take writes the launch's own
credentials again. **A taken box's record says what it was handed**
(`KeptBox.Handed`, sealed for that box), each value written there before it is
in the box and gone from there only once a scan has read the home whole, so
whoever has the box next scans for all of it first. A launch that goes on in its
own turn's box does the same, in the run's set too. A box with such a set is
never sealed. **The session is always restored from its kept copy**, into
a kept box too, over the box's own copy, so a turn continued in place and one
restored elsewhere start from the same scrubbed, possibly trimmed, session.

**A home on a claim is deleted only on an answer about the home**: no node
reaches it, its last pod did not end, its claim is gone, its last setup is
not known, or a setup step failed in it. A take that ends on anything else (its
launch cancelled, a pod the engine may not make, an API server away past the
wait) says nothing of the home, and a new box would need what failed, so the
launch ends with that error and gives the home back, for a later turn to take:
its trigger, delivered again, runs under a new turn id. The look for the home
waits once for the whole start, in the one cell the run would land in; a
person's stop, a seat that moved or a drain ends it. Until the setup begins the
home goes back as it was; from its first step on, cleared (below).
The claim is nobody's before the pod goes, or the collector deletes it with the
pod, and only a claim still this take's is written. A give-back that fails
deletes nothing and is logged. The home stays its taker's until that turn is
launched again, its pod ends or the claims' sweep finds it.

**The take reads the box's state, never what its keep left.** A reboot or a
daemon restart between turns leaves the box stopped, and a runtime may lose or
refuse its container, so the take asks the runtime and the node's disk: a
running container goes on as found, a stopped one is started where the
runtime kept it, and one the runtime no longer lists, or whose start it
refuses, is made again from the recorded image (`recreated`). That is sound
because a local cell's home is a host directory under `local.state_dir`,
bind-mounted into the container, and holds the checkout: the container's
writable layer holds only what the turn wrote outside its home, which is what
a container made again loses, and the lead says so. A box whose home is gone
from the disk is gone (`gone`), its record kept as that tombstone, and the
launch starts in a new box, told so. Where the turn's end names this node as
its keeper and no record is here, the answer is only what the disk shows:
`gone` where none was ever kept here, or the records began only after that
turn ended (the first keep writes when beside them), the whole volume replaced;
`taken` where the box's record names a later turn that kept it since, each
record naming the turns before its own; `not_kept` otherwise. Nothing a turn left running survives a
keep, which always stops the box, and every lead says so.

**A launch that starts no job in the box it took gives the box back.** Its
message comes back as a new turn (ADR-0017), and the uncommitted work in the box
is that turn's: deleting the box for a failed launch would lose it for a fault
that is seldom the box's. So the box waits again, cleared as a turn's end clears
one it keeps, and the watch does the same for a box whose taker's engine died in
the launch. A home on a claim waits again as its pod ends, whichever node ends
it, since the claim would go with the pod. A box that could not be cleared waits
with what its record says it was handed. Two launches of one turn may be at a box
from two nodes, so each take seals a text of its own, and a launch writes or gives
back the record only as it last knew it. **The bound is three failed launches in
a row** (`KeptBox.Cut`): one more in each take's own write, since an engine that
dies in the launch writes nothing after it; taken off where nothing in the box
failed the launch, which a home that answers that it cannot be cleared did, and
gone once a job starts. **The count alone deletes nothing**: three launches fail
as well on what every box would fail on, such as a registry that is down. At three
the box waits and a new one is made beside it, since a box no job starts in would
hold its conversation for almost seven days. Only a job started there, on record first,
shows that the box was at fault: then it goes and the turn is told
(`unstartable`). Where the new box fails too, the kept one is tried again. A
relaunch in the box its own turn worked in is not this: that box holds a half-made
setup over the turn's own job, and goes.

**A sealed box is tried by the same bound, counted on its row**, since each try
may be another node's. The take counts, so an engine that dies in a restore has
tried it, and a failure that says nothing of the box takes its try back as it
gives the box back: the log, the object store or the cell did not answer, or the
node's restores stayed busy. An object that gave no byte is a store that is out;
one that began and broke off is counted, since it may never be whole. A launch
that ends uncounted leaves its message waiting aside on the seat's inbox under a
key of the conversation. A timer looks whether the box can be reached again, and
only then does a turn try it: a failed message's own backoff spends its
deliveries within minutes, a turn at each wait would run some 288 a day to learn
that a bucket is still down, and a park would hold the seat's other
conversations, which need nothing of this box. The box's age bounds the wait.

**Not known is neither off nor taken.** Whether the company restores sealed
boxes has three answers, and one that could not be had waits as above.

**Whose a taken box is, the taker's run says.** The log cannot: a turn's end may
never reach it, and the later begin proves nothing, since a turn parked on a
question gives its seat up and the next runs beside it. The run's record is
opened before a launch takes a box and goes only when the turn is over. So a box
whose taker has no run is taken over; one whose taker may still restore it is
waited for; and one whose taker works, there or in another box, is left, since a
second restore would put two turns to work in copies of one box. The box made of
an archive is known by the date it takes from the archive's row, which no other
box of that turn has: a new one is dated at the turn's own launch. Every act names the holder it read, which
fences what an earlier turn still writes, and an unanswered release is asked
again, or a box whose work went on would be restored.

**An outage deletes no kept box, but for a limit somebody wrote.** A seal that
what it needs does not answer leaves its box kept, past the default budget, until
the disk has no room for a new box. A budget an operator set is never passed: it
is a promise to what the engine cannot see, such as a volume whose own limit
evicts the whole pod, every box in it. Which boxes hold uncommitted work is not
asked: a look at a home's checkouts would miss what lies outside them.

**The keep is the box's host's, whoever holds the seat.** Only the host reaches
the box, and a large home takes minutes to read, in which a seat may move. Left
to the seat's holder, every such move deleted the work the turn had not pushed.
So the host decides on the box and says on the run's row where it is kept, a
write held to the ending rather than to the seat's lease. Every other step of
the ending stays the holder's, which waits for that write with the run's slot
and conversation alone. The host names its process on the row while it is at it,
so that the holder tells a long keep from one nobody makes. Neither side takes
silence for an answer. A host whose write is refused reads who decided, off the
row or the turn's end, before it deletes a box it kept.

**A node that went without a word is waited for as long as its jobs are**, the host
grace from when an engine last ran on it, both by the holder of a box still to be
kept and by the message that wants a kept one. A killed node writes nothing, and its
boxes are on its disk while its machine boots, so giving it up at the first look
that found it missing cost the work of every crash. One count serves every such
wait ([ADR-0065](0065-a-local-box-is-driven-by-the-node-that-launched-it.md)), so no
two of them disagree about a node. Whoever knows better evicts the node.

A node that is started again, however many of its starts fail, is given up on that
count by the holder alone: its wait takes one of the seat's slots, where a message
that wants a kept box takes none and waits until the box's age.

**A keep that gets no answer is decided without one after eight minutes**, as long as a
take asks a cell that is away, counted for each it asks over tries in a row without its
answer: the cell, the coordination store, the executor log. Waiting on costs the seat a
slot for as long as the fault lasts; deciding costs at most what the turn left
uncommitted, its session being saved by then. Where the cell or the coordination store
is silent the box goes, for the store only once the run's row takes that it did: a store
that takes nothing ends no run either, so the box would be deleted and the slot stay
held. Where the log is silent the box is kept: the log would only say that a later turn
has made the box useless, and a useless box goes by its age or the budget. That log has
yet to take the turn's end too, and the run waits for it without a slot, holding its
conversation alone. A holder whose looks at another node's keep get no answer lets the
box go after the same eight minutes, or, where the row names a keeper at work, once that
one has said nothing readable for as long as a keeper may be silent.

**The record lies beside the boxes, never in the node's database.** Only the
host whose disk holds a box has to agree that it is kept, and the record must
live exactly as long as the box does. A node without `data` discards its
database at every start, and a database may be on another volume than the
boxes: either way a record there is lost while its box is not, and the next
sweep reclaims the box as nobody's. So each kept `container` or `direct` box
is one file under `<box root>/kept/`, replaced whole, every write under a file
lock the kernel frees with its process. Records that cannot be read stop the
sweep rather than answer "none kept".

**A record and what became of its box never part.** A write that landed is never
answered as failed, and an ending that cannot write one removes what it may have left
before it reclaims the box. A box a turn's job has run in is sealed for no asker, that
turn's own later launches included. An ending that keeps its box, or lets one go it
might have kept, marks the turn's row before the turn's end is recorded, without which
no next turn takes the box. So an ending run again never touches a box a later turn took
or kept, nor keeps one the end names nobody as keeping. A read or write that gets no
answer decides nothing: the box stays and the ending is tried again, for eight minutes
whichever of them is silent (above), and for as long as a store is that takes no word
that the box went. From the settled decision to that mark, the row holds the box from
the sweep. A box's record is closed before the log names its archive, so no box is both
taken in place and restored.

**Bounded:** a node's kept boxes, with the boxes of its runs parked on a
person's question or settled and not kept yet, hold at most `providers.sandbox.local.kept_boxes_max_bytes`
together (32 GiB by default, about eight Go-build boxes or 38 checkout boxes;
0 keeps none, otherwise at least 5 GiB, one Go-build box), the longest idle
kept box evicted first, and kept boxes are evicted while the box disk has less
free space than one new box needs. A parked box is live, on the same disk, so
it counts, measured at its park and again after a restart, until its run
resumes or its pause ends; it is never evicted, and a park is never refused:
parked boxes past the budget alone leave no box kept. A settled run's box waits
for its ending to keep it, held from the sweep however long that ending is
stuck, so it counts as a parked one does. A kept box is
gone at the earliest of its seven-day age, the release of its session's row, a
change of its seat's image or setup, its home leaving the disk, and an
eviction.

## Why the obvious alternative is wrong

**A fresh box for every turn** discards the environment the continued session
relies on: the run spends time and tokens redoing it, and its uncommitted work
is lost. **Archiving every box at its turn's end** uploads one box per turn,
mostly for conversations that never resume; **archiving at drain** uploads
every kept box on every rolling upgrade, mostly of boxes whose node comes
back. **Keeping the box paused** holds memory for a conversation that may
never have another turn; a stopped box holds disk alone.

## What this does not decide

An object store slower than the asker's wait assumes (22 MB/s per upload):
each ask ends unanswered while the seal goes on for the next to find, and the
wait is not a setting. A kept box is plaintext on its node's disk, as a
running box is; the volume under `local.state_dir` is the operator's to
encrypt.
