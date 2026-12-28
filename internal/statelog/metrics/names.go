package metrics

// THE INSTRUMENT NAMES, as constants, so every site refers to one spelling.
// The recorder drops a name it has no instrument for, catching a typo at a
// write site, but a typo at a read site (an alarm reading a percentile) reads
// no series, which renders as a healthy zero.
const (
	AlarmActive                      = "crewlet.alarm.active"
	AlarmTransitions                 = "crewlet.alarm.transitions"
	AlarmTransitionsDropped          = "crewlet.alarm.transitions.dropped"
	AuthAttemptsFailed               = "crewlet.auth.attempts.failed"
	BackupAge                        = "crewlet.backup.age"
	BackupDuration                   = "crewlet.backup.duration"
	BackupHolds                      = "crewlet.backup.holds"
	BrokerPeerRefusals               = "crewlet.broker.peer.refusals"
	CodeBoxInflightRefused           = "crewlet.code.box.inflight_refused"
	CodeBoxResyncs                   = "crewlet.code.box.resyncs"
	CodeCacheAdoptions               = "crewlet.code.cache.adoptions"
	CodeCacheBytes                   = "crewlet.code.cache.bytes"
	CodeCacheChained                 = "crewlet.code.cache.chained"
	CodeCacheCheckDuration           = "crewlet.code.cache.check.duration"
	CodeCacheChecks                  = "crewlet.code.cache.checks"
	CodeCacheDroppingBytes           = "crewlet.code.cache.dropping.bytes"
	CodeCacheFullRounds              = "crewlet.code.cache.full_rounds"
	CodeCacheHintHashes              = "crewlet.code.cache.hint.hashes"
	CodeCacheHints                   = "crewlet.code.cache.hints"
	CodeCacheLayerInstall            = "crewlet.code.cache.layer.install"
	CodeCacheLayers                  = "crewlet.code.cache.layers"
	CodeCacheMaintenanceRefusals     = "crewlet.code.cache.maintenance.refusals"
	CodeCacheMaintenanceRefused      = "crewlet.code.cache.maintenance.refused"
	CodeCacheMemoBytes               = "crewlet.code.cache.memo.bytes"
	CodeCacheMemoLookups             = "crewlet.code.cache.memo.lookups"
	CodeCacheProvenanceBackfilled    = "crewlet.code.cache.provenance.backfilled"
	CodeCacheProvenanceBehind        = "crewlet.code.cache.provenance.behind"
	CodeCacheReadPageDuration        = "crewlet.code.cache.read.page.duration"
	CodeCacheRebuildRefusals         = "crewlet.code.cache.rebuild.refusals"
	CodeCacheRebuilds                = "crewlet.code.cache.rebuilds"
	CodeCacheReports                 = "crewlet.code.cache.reports"
	CodeCacheRepos                   = "crewlet.code.cache.repos"
	CodeCacheSwaps                   = "crewlet.code.cache.swaps"
	CodeCacheSyncDuration            = "crewlet.code.cache.sync.duration"
	CodeChangeProposals              = "crewlet.code.change.proposals"
	CodeChecksClaims                 = "crewlet.code.checks.claims"
	CodeChecksDuration               = "crewlet.code.checks.duration"
	CodeChecksFinished               = "crewlet.code.checks.finished"
	CodeChecksQueued                 = "crewlet.code.checks.queued"
	CodeChecksRunning                = "crewlet.code.checks.running"
	CodeChecksWithheld               = "crewlet.code.checks.withheld"
	CodeCommitBatchSize              = "crewlet.code.commit.batch.size"
	CodeCommitBusy                   = "crewlet.code.commit.busy"
	CodeCompactBehind                = "crewlet.code.compact.behind"
	CodeCompactDuration              = "crewlet.code.compact.duration"
	CodeCompactRefusals              = "crewlet.code.compact.refusals"
	CodeCompactRuns                  = "crewlet.code.compact.runs"
	CodeConversationWrites           = "crewlet.code.conversation.writes"
	CodeExpungeDroppedBytes          = "crewlet.code.expunge.dropped_bytes"
	CodeExpungeDuration              = "crewlet.code.expunge.duration"
	CodeExpungeRuns                  = "crewlet.code.expunge.runs"
	CodeFetchDuration                = "crewlet.code.fetch.duration"
	CodeGitCPU                       = "crewlet.code.git.cpu"
	CodeGitLentCores                 = "crewlet.code.git.lent_cores"
	CodeGitProcesses                 = "crewlet.code.git.processes"
	CodeGitShare                     = "crewlet.code.git.share"
	CodeGitShareWait                 = "crewlet.code.git.share_wait"
	CodeGitWait                      = "crewlet.code.git.wait"
	CodeHomeFactsDuration            = "crewlet.code.home.facts.duration"
	CodeHomeMergeDuration            = "crewlet.code.home.merge.duration"
	CodeHomeNudges                   = "crewlet.code.home.nudges"
	CodeHomePasses                   = "crewlet.code.home.passes"
	CodeHostSpoolWait                = "crewlet.code.host.spool.wait"
	CodeHostSpoolWaits               = "crewlet.code.host.spool.waits"
	CodeHostWriteDuration            = "crewlet.code.host.write.duration"
	CodeHostWrites                   = "crewlet.code.host.writes"
	CodeIndexBuilds                  = "crewlet.code.index.builds"
	CodeIndexBytes                   = "crewlet.code.index.bytes"
	CodeSearchQueries                = "crewlet.code.search.queries"
	CodeSearchDuration               = "crewlet.code.search.duration"
	CodeSearchCoverage               = "crewlet.code.search.coverage"
	CodeImportChunks                 = "crewlet.code.import.chunks"
	CodeMirrorRuns                   = "crewlet.code.mirror.runs"
	CodePublishBytes                 = "crewlet.code.publish.bytes"
	CodeQueueProposals               = "crewlet.code.queue.proposals"
	CodeQueueRounds                  = "crewlet.code.queue.rounds"
	CodeQueueLanded                  = "crewlet.code.queue.landed"
	CodeQueueEjected                 = "crewlet.code.queue.ejected"
	CodeQueueRoundDuration           = "crewlet.code.queue.round.duration"
	CodeMergeOutcomes                = "crewlet.code.merge.outcomes"
	CodeMergeRecomputes              = "crewlet.code.merge.recomputes"
	CodePublishDuration              = "crewlet.code.publish.duration"
	CodePublishRefusals              = "crewlet.code.publish.refusals"
	CodePublishRuns                  = "crewlet.code.publish.runs"
	CodePushBytes                    = "crewlet.code.push.bytes"
	CodePushDuration                 = "crewlet.code.push.duration"
	CodeSeatworkHeld                 = "crewlet.code.seatwork.held"
	CodeSeatworkWaits                = "crewlet.code.seatwork.waits"
	EmailCheckDuration               = "crewlet.email.check.duration"
	EmailChecks                      = "crewlet.email.checks"
	EmailConnections                 = "crewlet.email.connections"
	EmailDNSQuestions                = "crewlet.email.dns.questions"
	EmailDoorOpen                    = "crewlet.email.door.open"
	EmailMessages                    = "crewlet.email.messages"
	EmailStepDuration                = "crewlet.email.step.duration"
	EmailTries                       = "crewlet.email.tries"
	EmailWaiting                     = "crewlet.email.waiting"
	EmailWorkerDuration              = "crewlet.email.worker.duration"
	EmailWorkerRuns                  = "crewlet.email.worker.runs"
	HistoryAnswers                   = "crewlet.history.answers"
	NotifyInboundDeadLetterExpired   = "crewlet.notify.inbound.dead_letter_expired"
	ObjectsS3Attempts                = "crewlet.objects.s3.attempts"
	ObjectsS3GateLimit               = "crewlet.objects.s3.gate.limit"
	ObjectsS3GateWaiting             = "crewlet.objects.s3.gate.waiting"
	ObjectsS3RequestAttempts         = "crewlet.objects.s3.request.attempts"
	StatelogAnchorsSwept             = "crewlet.statelog.anchors.swept"
	StatelogAppliedThrough           = "crewlet.statelog.applied_through"
	StatelogApplyBatchRows           = "crewlet.statelog.apply.batch.rows"
	StatelogApplyLagSeconds          = "crewlet.statelog.apply.lag.seconds"
	StatelogApplyLagSeq              = "crewlet.statelog.apply.lag.seq"
	StatelogApplyLatency             = "crewlet.statelog.apply.latency"
	StatelogApplyRecordDuration      = "crewlet.statelog.apply.record.duration"
	StatelogApplyRecords             = "crewlet.statelog.apply.records"
	StatelogApplyRetries             = "crewlet.statelog.apply.retries"
	StatelogApplyTxAborts            = "crewlet.statelog.apply.tx.aborts"
	StatelogApplyTxDuration          = "crewlet.statelog.apply.tx.duration"
	StatelogBarrierAppends           = "crewlet.statelog.barrier.appends"
	StatelogBarriersApplied          = "crewlet.statelog.barrier.applied"
	StatelogBarrierDuration          = "crewlet.statelog.barrier.duration"
	StatelogDeferredCount            = "crewlet.statelog.deferred.count"
	StatelogDeferredOldestAgeSeconds = "crewlet.statelog.deferred.oldest_age_seconds"
	StatelogDrainCommitsPerSecond    = "crewlet.statelog.drain.commits_per_second"
	StatelogDrainRowsPerSecond       = "crewlet.statelog.drain.rows_per_second"
	StatelogLingerYields             = "crewlet.statelog.linger.yields"
	StatelogLogBytes                 = "crewlet.statelog.log.bytes"
	StatelogLogBytesPerDay           = "crewlet.statelog.log.bytes_per_day"
	StatelogLogHeadroomFraction      = "crewlet.statelog.log.headroom_fraction"
	StatelogLogMaxBytes              = "crewlet.statelog.log.max_bytes"
	StatelogPublishConflicts         = "crewlet.statelog.publish.conflicts"
	StatelogPublishDuration          = "crewlet.statelog.publish.duration"
	StatelogPublishOutcomes          = "crewlet.statelog.publish.outcomes"
	StatelogPublishRefusals          = "crewlet.statelog.publish.refusals"
	StatelogPublishRejections        = "crewlet.statelog.publish.rejections"
	StatelogPublishRounds            = "crewlet.statelog.publish.rounds"
	StatelogReadRefusals             = "crewlet.statelog.read.refusals"
	StatelogReadServed               = "crewlet.statelog.read.served"
	StatelogReadWait                 = "crewlet.statelog.read.wait"
	StatelogRecordsGated             = "crewlet.statelog.records_gated"
	StatelogRecordsMalformed         = "crewlet.statelog.records_malformed"
	StatelogRecordsTampered          = "crewlet.statelog.records_tampered"
	StatelogRecordsUnverifiable      = "crewlet.statelog.records_unverifiable"
	StatelogTrimBlockedSeconds       = "crewlet.statelog.trim.blocked_seconds"
	StatelogWaiters                  = "crewlet.statelog.waiters"
	StatelogWriteSessionWait         = "crewlet.statelog.write.session_wait"
	StoreBytes                       = "crewlet.store.bytes"
	StorePoolWait                    = "crewlet.store.pool.wait"
	StoreWalBytes                    = "crewlet.store.wal.bytes"
	TrackerFeedDeadLetterDiscarded   = "crewlet.tracker.feed.dead_letter_discarded"
	TrackerFeedDeadLetterExpired     = "crewlet.tracker.feed.dead_letter_expired"
	TrackerFeedDeadLettered          = "crewlet.tracker.feed.dead_lettered"
	TrackerFeedDeferred              = "crewlet.tracker.feed.deferred"
	TrackerFeedUnreadable            = "crewlet.tracker.feed.unreadable"
	WorkPickups                      = "crewlet.work.pickups"
	SeatWakesRouted                  = "crewlet.seat.wakes.routed"
	SeatRunCalls                     = "crewlet.seat.runs.calls"
	SeatMeetCalls                    = "crewlet.seat.meets.calls"
	SignedaskIDsHeld                 = "crewlet.signedask.ids_held"
	TrackerSearchAnswers             = "crewlet.tracker.search.answers"
	TrackerSearchConcurrency         = "crewlet.tracker.search.concurrency"
	TrackerSearchScanDuration        = "crewlet.tracker.search.scan.duration"
)

// THE ARTIFACTS INSTRUMENTS, named before their recording sites exist. Each is
// catalogued by the package that records it, beside its first recording site,
// since a catalogued instrument nobody records fails
// TestEveryCatalogedInstrumentHasARecordingSite; until then a name here is
// published nowhere.
const (
	// The object store's own ceiling, recorded by internal/objstore.
	ObjectsBucketBytes    = "crewlet.objects.bucket.bytes"
	ObjectsBucketMaxBytes = "crewlet.objects.bucket.max_bytes"

	// The harness memory that waits to be applied, recorded by internal/engine.
	HarnessMemoryWaiting         = "crewlet.harness_memory.waiting"
	HarnessMemoryWaitingBytes    = "crewlet.harness_memory.waiting.bytes"
	HarnessMemoryWaitingMaxBytes = "crewlet.harness_memory.waiting.max_bytes"
	HarnessMemoryWaitingAge      = "crewlet.harness_memory.waiting.age"

	// Uploads and publishes, recorded by internal/artifactupload.
	ArtifactsUploadBytes         = "crewlet.artifacts.upload.bytes"
	ArtifactsUploadReservedBytes = "crewlet.artifacts.upload.reserved_bytes"
	ArtifactsPublishDuration     = "crewlet.artifacts.publish.duration"
	ArtifactsPublishRefusals     = "crewlet.artifacts.publish.refusals"

	// The artifact origin, recorded by internal/artifactserve.
	ArtifactsServeRequests   = "crewlet.artifacts.serve.requests"
	ArtifactsServeDuration   = "crewlet.artifacts.serve.duration"
	ArtifactsServeBytes      = "crewlet.artifacts.serve.bytes"
	ArtifactsTicketRefusals  = "crewlet.artifacts.ticket.refusals"
	ArtifactsAuthzPeerChecks = "crewlet.artifacts.authz.peer_checks"

	// The datastore, recorded by internal/artifactdata.
	ArtifactsDataWriteDuration  = "crewlet.artifacts.data.write.duration"
	ArtifactsDataWrites         = "crewlet.artifacts.data.writes"
	ArtifactsDataFootprintBytes = "crewlet.artifacts.data.footprint.bytes"

	// Presence and pushes, recorded by internal/presence and
	// internal/api/stream.
	PresenceFrames   = "crewlet.presence.frames"
	PresenceRooms    = "crewlet.presence.rooms"
	ArtifactsPushLag = "crewlet.artifacts.push.lag"

	// The browser-reported time from a ticket to a ready frame, and every
	// service objective's good and bad events, recorded by
	// internal/objectives.
	ArtifactsReadyDuration = "crewlet.artifacts.ready.duration"
	ObjectivesEvents       = "crewlet.objectives.events"

	// Platform mail, recorded by internal/platformmail.
	PlatformMailQueued    = "crewlet.platform_mail.queued"
	PlatformMailAttempts  = "crewlet.platform_mail.attempts"
	PlatformMailExpired   = "crewlet.platform_mail.expired"
	PlatformMailNotQueued = "crewlet.platform_mail.not_queued"

	// Push messages to people's browsers, recorded by internal/pushdevice.
	PushMessages = "crewlet.push.messages"
)

// THE DASHBOARD ASSISTANT'S INSTRUMENTS, recorded by internal/assistant. No
// attribute names a person, a conversation or free text: every dimension is a
// closed set of the assistant protocol's own (internal/assistant/wire).
const (
	AssistantTurns              = "crewlet.assistant.turns"
	AssistantTurnDuration       = "crewlet.assistant.turn.duration"
	AssistantFirstOutputLatency = "crewlet.assistant.first_output.latency"
	AssistantSteps              = "crewlet.assistant.steps"
	AssistantStreamsActive      = "crewlet.assistant.streams.active"
	AssistantBriefs             = "crewlet.assistant.briefs"
	ToolPolicyRefusalLoops      = "crewlet.tools.policy_refusal_loops"
	ToolArgsOutsideSchema       = "crewlet.tools.args_outside_schema"
	AssistantBriefRowsDropped   = "crewlet.assistant.brief.rows_dropped"
	AssistantCardsShownAsNotice = "crewlet.assistant.cards.shown_as_notice"
	AssistantOutsideUnlinked    = "crewlet.assistant.outside_unlinked"
	AssistantPlanMissed         = "crewlet.assistant.plan_missed"
)

// THE CODE SANDBOX'S INSTRUMENTS: the room an engine process's
// executor-session spools share, which internal/sandbox measures and
// internal/engine records (the sandbox links no state log). Named under
// crewlet.executor, the sessions they spool, because crewlet.sandbox. is
// the sandbox's subject head (topics.SandboxPrefix).
const (
	ExecutorSpoolHeldBytes = "crewlet.executor.spool.held_bytes"
	ExecutorSpoolWait      = "crewlet.executor.spool.wait"

	ExecutorBoxRoomMemory    = "crewlet.executor.box_room.memory_bytes"
	ExecutorBoxRoomCores     = "crewlet.executor.box_room.cores"
	ExecutorBoxRoomWait      = "crewlet.executor.box_room.wait"
	ExecutorBoxRoomCorrected = "crewlet.executor.box_room.corrected_bytes"

	ExecutorReadingsDropped          = "crewlet.executor.readings.dropped"
	ExecutorReadingsCountsOverBudget = "crewlet.executor.readings.counts_over_budget"

	ExecutorSessionNotContinued  = "crewlet.executor.session.not_continued"
	ExecutorSessionHoldings      = "crewlet.executor.session.holdings"
	ExecutorResumeShort          = "crewlet.executor.session.resume_short"
	ExecutorSessionTrimmed       = "crewlet.executor.session.trimmed"
	ExecutorSessionCarryFallback = "crewlet.executor.session.carry_fallback"
	ExecutorCollectWithheld      = "crewlet.executor.collect.withheld"
	ExecutorSpendGaps            = "crewlet.executor.spend.gaps"
	ExecutorSubagentGaps         = "crewlet.executor.subagent.gaps"

	ExecutorHomeCuts = "crewlet.executor.home.cuts"

	ExecutorNextTurnBox    = "crewlet.executor.next_turn.box"
	ExecutorKeptBoxesBytes = "crewlet.executor.kept_boxes.bytes"

	ExecutorBoxArchiveBytes   = "crewlet.executor.box_archive.bytes"
	ExecutorBoxArchiveRestore = "crewlet.executor.box_archive.restore"
	ExecutorBoxArchiveWait    = "crewlet.executor.box_archive.wait"
)

// THE AUXILIARY PASSES' BUDGET GATE, which internal/engine asks before the
// Advisor's model pass (advisormodel.go).
const (
	AuxiliaryDeclined = "crewlet.auxiliary.declined"
)

// A SPEND RECORD'S DAYS, which internal/agent/runner bounds when it records a
// phase (internal/agent/toolloop.FoldDays).
const (
	UsageSpendDaysFolded = "crewlet.usage.spend_days.folded"
)

// THE CONFIG APPLY'S FOLLOW STEPS a refusal for now keeps pending, which
// internal/engine re-runs on the reconciler's tick (followpending.go).
const (
	FollowStepsPending = "crewlet.config_apply.follow_steps.pending"
)

// A TURN'S PREFETCH, which internal/agent/prefetch renders and internal/engine
// records once per turn.
const (
	PrefetchSystemsLate = "crewlet.prefetch.systems.late"
)

// THE NODE'S ANSWER BUDGET'S INSTRUMENTS, which internal/queue measures and
// internal/engine records: every payload answer's wait for its weight, and the
// bytes the budget holds.
const (
	QueueAnswerHeldBytes = "crewlet.queue.answers.held_bytes"
	QueueAnswerWait      = "crewlet.queue.answers.wait"
)

// QueueFeedGaps and QueueFeedRestarts count the live feeds' gaps and restarts,
// which internal/queue/jetstream reports and internal/engine records
// ([jetstream.Queue.OnFeedGap], [jetstream.Queue.OnFeedRestart]).
const (
	QueueFeedGaps     = "crewlet.queue.feed.gaps"
	QueueFeedRestarts = "crewlet.queue.feed.restarts"
)

// EventInstantsUnmeasured counts the event instants internal/engine's one mint
// stamped on this node's own clock: every event the queue stamps and every
// instant a producer seals before it publishes (ADR-0203, "An event's
// instant").
const EventInstantsUnmeasured = "crewlet.event_instants.unmeasured"

// TWO PROCESSES UNDER ONE NODE ID, as an asker meets them: internal/estate's
// router, internal/engine's fleet broker and internal/assistant/live's stop
// record these.
const (
	AssistantDuplicateBoots = "crewlet.assistant.duplicate_boots"
	BrokerDuplicateBoots    = "crewlet.broker.duplicate_boots"
	EstateDuplicateBoots    = "crewlet.estate.duplicate_boots"
)

// THE MACHINE THIS NODE RUNS ON, which internal/machine measures and
// internal/engine records.
const (
	NodeCPUCores        = "crewlet.node.cpu.cores"
	NodeCPUIOWait       = "crewlet.node.cpu.iowait"
	NodeCPUSteal        = "crewlet.node.cpu.steal"
	NodeCPUUsed         = "crewlet.node.cpu.used"
	NodeLoadAverage     = "crewlet.node.load_average"
	NodeMemoryAvailable = "crewlet.node.memory.available_bytes"
	NodeMemoryTotal     = "crewlet.node.memory.total_bytes"
	NodeMemoryUsed      = "crewlet.node.memory.used_bytes"
	NodeNetworkIn       = "crewlet.node.network.in_bytes"
	NodeNetworkOut      = "crewlet.node.network.out_bytes"
	NodeOwnCPUUsed      = "crewlet.node.own.cpu.used"
	NodeOwnMemoryUsed   = "crewlet.node.own.memory.used_bytes"
	NodePressure        = "crewlet.node.pressure"
	NodeSwapTotal       = "crewlet.node.swap.total_bytes"
	NodeSwapUsed        = "crewlet.node.swap.used_bytes"
	NodeVolumeFree      = "crewlet.node.volume.free_bytes"
	NodeVolumeRead      = "crewlet.node.volume.read_bytes"
	NodeVolumeTotal     = "crewlet.node.volume.total_bytes"
	NodeVolumeUsed      = "crewlet.node.volume.used_bytes"
	NodeVolumeWritten   = "crewlet.node.volume.written_bytes"
)

// THE BOXES ON KUBERNETES, on machines no node reads: internal/sandbox asks the
// cluster what they use, and internal/engine records it on the one node that does.
const (
	BoxPodsCPUUsed    = "crewlet.box_pods.cpu.used"
	BoxPodsMemoryUsed = "crewlet.box_pods.memory.used_bytes"
	BoxPodsOpen       = "crewlet.box_pods.open"
	BoxPodsQuotaTaken = "crewlet.box_pods.quota.taken"
)
