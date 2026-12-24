// Package sandbox is the executor runtime: every agent seat's executor is its
// harness's own run, in a box in one of the catalogue's cells. See
// docs/concepts/code-sandbox.md; kubernetes: ADR-0192, ADR-0194, ADR-0197;
// a harness's passes: ADR-2865; a node's room for runs: ADR-3163.
//
// A run is DETACHED: the launch starts it, the turn suspends, and the engine
// resumes it with the run's report, on any node, across restarts. No goroutine
// waits on a job (a relaunch does, on its passes), which outlives a deploy.
//
// A run that asks a person something parks, and the seat goes free. The answer
// is matched by the CONVERSATION it was asked in ([ConversationRef.Answers]),
// never the inbox batch, which a reply often lands in a finer partition of: the
// first reply posted after [PendingRun.AskedAt]. It is RECORDED on the row
// before anything is done with it ("Owed answers"), and reaches the seat once:
// TAKEN by a resumed turn ([RecordedAnswer.TakenAt]) or LET GO back through the
// row's outbox ([PendingRun.HandBack]). An ending is DECIDED ONCE, on the row,
// before any of it is done ([RecordedEnding]), and announced once, before the
// delete ([Coordinator.announceEnding]). Every claim stamps its claimant's lease
// on the row, and a take under an older lease or none is refused
// ([PendingStore.ClaimForResume]). A reply's delivery is recorded worked as the
// reply leaves the run ([CoordinatorOptions.Spent]). The answer is sealed
// (ADR-0031). A reply too large is the question's refusal (ADR-0114). A tool
// call that needs approval parks its run as an ask does (ADR-0077, heldcall.go).
//
// A run's subjects are named by its row's seat ID (ADR-0013); the handle is
// this node's bookkeeping key, never an address. A box is touched only on its
// launching node's host (ADR-0065, boxhost.go). [HomeFiles] resolves a refused
// home file in its box and tries the target once, wherever it leads but the
// work dir; a relative link (os.Root's rule) may reach ~/.crewlet,
// harmless: file access runs as its owner. What a run pushed to Gitlet is its
// push record's account ([RunPushes]); an unreadable one is said unknown, never
// "nothing pushed".
//
// AND A HOOK'S NOTE IS READ ONLY ONCE ITS JOB'S SESSION SHOWS IT: a hook only
// SERVES it ([PendingStore.ServeHook]). Every read of a job's box at its end
// asks the job's main thread which serves it took and settles them BEFORE the
// take ([PendingStore.SettleHook]), so a capture's cursor counts only what was
// confirmed; a verdict the store does not answer is [ErrStoreSilent].
//
// A continuation's first request is judged in its box, whose harness alone
// knows where it compacts the run's model: the held telling only where that
// point is read and the count sits below it ([BoxPoint.SendsWhole]), else the
// summarized one. A session a run starts of its own keeps its task as a
// [LeadKindFresh] lead. The harness's estimate of a session's next request
// ([NextRequest]) is never carried along a lineage nor put on the executor
// log: a copy grown by its brief would be understated.
//
// # A launch's harness session is kept, and a turn's end recorded
//
// By session.go (ADR-0073). A session is taken wherever its box can still be
// read, on the box's host: a collection, a stop (which ENDS the job first,
// [Coordinator.endJob]), a loss whose box is left; so a capture is final
// wherever its job ended. The TAKE (scrub, seal, spool) runs on the read's
// frame within [SessionTakeBudget]; the KEEP (upload, record) runs off it
// within [SessionKeepBudget], so no waiter holds for an upload. Each capture's
// place is reserved on the row before a byte is spooled
// ([PendingStore.StampCapture]) with its save point and note cursor, and its
// outcome stamped: landed, refused, or unresolved (asked again).
//
// # Two reads of one job: one holds the place, the other stands by
//
// The store gives the place to one read; the other takes the session anyway
// and STANDS BY ([PendingStore.StandBy]), keeping its own only where the first
// does not land ([PendingStore.TakeOver]): one upload, and nothing lost.
//
// # A capture whose taker stopped is settled from the log, not waited out
//
// Every stamp names its process's TAKER LEASE ([coord.ClassTaker], taker.go). A
// taker is gone only where that lease lapsed or moved epoch, never on a store
// that cannot answer, and a wait settles a gone taker's capture from the turn's
// row on the executor log: LANDED where the row names its place, else REFUSED.
// A capture the log took is landed whatever its taker's lease. Not presence: a
// draining node gives presence up while its keeps still upload. A keep cuts
// every record attempt at its lease's exclusive window.
//
// WHAT THE FENCE CANNOT REACH is a record handed on before that window closed
// and taken by the log after a peer settled it refused. No refusal goes to the
// log, which would lose a session for a stamp's sake: the log keeps it, and
// only the relaunch that followed the settle starts without it, saying so
// ([namedThoughRefused]). A stamp's instant is its taker's clock, so every age
// bound adds twice objstore.AssumedClockSkew ([SessionCaptureBudget]).
//
// The turn's end is owed on the row ([PendingStore.OweEnd], [ErrEndOwed]) and
// recorded on the executor log once every capture of the turn has settled
// ([Coordinator.publishEnd]), off any frame somebody waits on; its first launch
// records its begin ([PendingRun.Base], internal/executordomain).
//
// # The session switch
//
// Off (internal/config's ConversationSession), nothing is captured or prepared,
// and a stop still ends its job.
//
// # A save under way
//
// A SAVE is a capture of a job still working (saving.go). A final take can
// overtake it while it uploads, so it keeps a second place on the row
// ([PendingRun.Saving]) until it can no longer become the turn's kept capture,
// read only through [PendingRun.savingTake], since a build without the field
// keeps it stale in Extra.
//
// # A save's license
//
// A save takes its place only while its job runs undecided ([licensesSave]),
// in one read-decide-write; every final read writes its decision first, so a
// final take never loses its place to a save. Place, save point and cursor come
// from ONE read before the pack.
//
// # A save taken as its job works
//
// save.go, saveledger.go: steps cheapest first, so a refused save costs its box
// nothing. The seat's allowance is charged by compare-and-swap before the
// stamp, amended at the keep to what it uploads, so a failure only over-counts.
//
// # A capture no read places is reserved at zero, and raised after its take
//
// savepoint.go. A save, a take of a job still working and a cut-off capture may
// lack calls the log holds, so each is raised to the point of a held capture
// with the same newest compaction ([sameRestart]): a session only grows between
// two such captures. Only for a release whose resume this build read; a raise
// its bounds refuse is dropped.
//
// # A save is offered by the poll, from memory
//
// The poll reaches every running box. The offer decides from memory, never blocking the keepalive;
// [maxConcurrentSaves] slots bound packs and uploads.
//
// # A save as its node drains
//
// A draining node saves each direct job it launched ([Coordinator.SaveHosted]),
// most stale first; container boxes outlive it. Every pack in a box
// sharing the node's memory takes the node's one slot ([Coordinator.sharedPack]),
// and an OpenCode save checks its room first ([ErrSaveNoRoom]); a final pack
// does not, since refusing it loses the job's newest state.
//
// # Each process's own spool directory
//
// A spool's age is no proof its process is gone, and a container restart keeps
// /tmp, so each process spools into a directory of its own, held by an flock
// the kernel drops however the process ends (spooldir.go). A sweep removes only
// a directory whose lock it takes; made under a staging name and renamed once
// locked, a live one is never found unlocked.
//
// # Every spool on a node in one room
//
// One room bounds every spool (spoolroom.go): saves take a take's room before
// their pack slot and never wait, leaving a final take its room; a take waits
// a minute for it before its pack and scrub slots, a save's order, then stamps
// its capture refused. Its scrub spool drains into its seals within it; a
// store it rebuilds takes a room after it (rebuildroom.go).
//
// # A turn's session is continued in whichever box its next launch gets
//
// restore.go. A relaunch continues the job before's newest kept capture, the
// only one holding all the turn's jobs were told, else a session of its own;
// never over a copy in its box that went past it ([copyWentPast]). While the
// turn has kept nothing, it continues the base the first launch froze, in a box
// of its own. One decision each: [ContinuityOf], [BaseContinuityOf]; each
// holds a session to its entry ([EntryContinues]).
//
// # The job before's capture, still being kept
//
// A relaunch waits only for what its decision depends on ([relaunchDependsOn]),
// as long as a capture of its size may take ([Coordinator.relaunchWaitOf]); a
// reader is told the answer is undecided rather than no ([ReadContinuityOf]).
//
// # Never a session that ran out of context
//
// Recorded on [PendingRun.SpentSessions] with how ([sessionSpent]); no path
// takes it up.
//
// # Never a failed launch
//
// An unreadable object, a silent log or a box that cannot take the session up
// starts one of its own, its loss said (sessionloss.go). The session is
// read whole before a byte reaches the box, then streamed in held to that
// read, never spooled ([Coordinator.fetchSession]); one that differs the second
// time fails the run's start. A cut-off session's calls are read by id (Claude
// Code) or by content (OpenCode): a held class is never a false hold
// ([HoldingsByContent]).
//
// # Resume routing
//
// [ErrResumeUnavailable] is a failure of routing, not of the run: settling it
// would discard the turn. [ErrResumeElsewhere] counts nothing toward the resume
// give-up while a live node may resume it ([CoordinatorOptions.ResumableElsewhere]).
// [Resumer] hands back an opaque blob, so this package imports no agent code.
//
// # Seat counts
//
// Both counts move in one step under the lock (a park moves both), clamped at
// zero, and the inbox hold follows at the transition.
// A seat holds up to its cap of runs in [Holding], one per conversation
// (ADR-0169): a launch or an answer's resume reserves its slot with its write,
// or waits ([SeatFull], [ConversationBusy]). Mail waiting on a run waits aside,
// readmitted as it leaves ([Coordinator.readmitFreed]).
//
// # Recounting a seat
//
// From one listing; an unreadable store leaves the counts alone. A recount during
// which this node moved the seat reads again.
//
// # Every write that moves a run between its seat's sets moves the count once
//
// Recorded before it is sent ([Coordinator.writingCount]), keyed by the run's
// turn; a recount counts a run with a write out where the moves so far leave
// it ([Coordinator.countedLocked]); the answer moves it once, under the lock,
// in recorded order; a write that did not land, a panic included, or one for a
// seat this node let go, moves nothing (countwrite.go). It puts the run in the
// set its own status names, never by its recorded from and to: an earlier
// write whose answer was lost may have landed.
//
// # The seat's inbox hold
//
// At the cap, with its aside mail full, or with an answer or ending owed
// ([SeatHold]); parked mail would loop. An answer by turn travels on the
// control topic and is recorded on arrival. This node's alone, taken for one
// [queue.Attachment], so a late one is refused.
//
// # Routing a control-topic delivery
//
// A refusal for a seat not held names [SeatLost]. While a clock runs on the
// store of its box's host, a completion is acknowledged only where its run
// settled ([ErrUnannounced]). A wait's wake carries its run on from the row,
// never as an answer, at one cost in a mixed fleet (waitover.go).
//
// # Launching a run
//
// The row comes first and names the box in the last write before the job's process
// starts ([RunRequest.Begin]); a box a crash leaves unnamed is its host's
// ([Waiter.sweep]). A first launch failing once its row may be written ends that job
// ([UnopenedLaunchError]): nothing claims it. A relaunch's row stays its CLAIM, the
// new job reserved on it ([RunRelaunch]), so one whose job never ran gives it back,
// by its launch or the seat's next holder ([Coordinator.reviveRound]). One whose job
// was opened may have run: the run ends, saying what was lost ([launchOpening.lost]).
// AN OLDER PEER gives a reserved claim back too, or ends it as a tail; it keeps
// [LaunchRecord.TookAnswer] unread, and a prepared box it leaves named may read lost.
//
// # The seat is held from the row, not from the announcement
//
// Off ExecutorLaunched, the seat's next mail could outrun the count.
//
// # Keys a later build adds
//
// Every section a later build may grow carries its own Extra; a section-only
// decode drops unknown keys on the next write.
//
// # A run's byte budget
//
// Each value is held to [RowBytes] as the encoder writes it: the row in
// [ExecuteStateBytes] and [RestBytes], the log in [BridgeLogBytes],
// [InFlightBytes] and [LogRestBytes]; [ExtraRowBytes] is a later build's room.
//
// # Collecting a box
//
// A collection PAUSES the box, for a relaunch, a park or a retry to reuse. A job
// its turn's cap ended is ended first, its bridge session closed before.
//
// # A node's collections
//
// A read of a box on this node holds one of its turns for itself
// ([Coordinator.collectionSlot]): the gate admits no completion ended at its
// deadline and no ending.
//
// # Box host failures
//
// Four kinds, handled apart: the box gone ([ErrBoxGone]); the host silent
// ([ErrBoxHostSilent], uncounted); its store silent ([ErrStoreSilent]); the
// box's own failure, counted.
//
// # Box read budget
//
// [BoxReadBudget] allows for all the read may do: a slow host is not a stopped
// one. The harness's memory is taken BEFORE the session, never on its time
// ([Coordinator.memoryContext]); an older asker's wait counts less of it.
//
// # Collection failures
//
// A retry is safe: nothing is written before a collection succeeds. Given up
// after [MinConnectFailures] attempts across [ConnectGiveUp], counted on the
// job's record; a box gone, at once. A cancellation of this node's own and a
// store's silence are uncounted. Each failure gets one verdict
// ([collectVerdict]). [reannounceCeilingPolls] stays inside the broker's
// delivery budget.
//
// # The clock on a box host's store
//
// [hostUnsettled]: a host whose own store alone is silent is given up after the
// host grace, as a silent host is, its job lost with it. Kept until the run
// settles.
//
// # Unannounced jobs
//
// While that clock runs, or the row says so, no waiter announces the job, so
// every hand-back is renewed ([renewReserve], five deliveries left): announced
// afresh, then acknowledged. Only a waiter's read since ends it ([rowAskedField]).
//
// # Lost jobs
//
// A job cut off by something outside it (its engine's restart, its box or node
// gone) is no result to judge. The waiter records the verdict on the row
// ([PendingRun.Lost]), where no forged completion can restart a round, and the
// seat's holder carries the round on ([Coordinator.carryOnLost]), at most
// [MaxRoundLosses] times.
//
// # Parking a question
//
// Freed and opened as one move: between two, the answer runs as another turn.
//
// # A box left on its host
//
// Each box has one reclaimer, by its record, which a kill deletes only with the
// box ([Provider.Kill]), so a failed kill is retried. One recording its run
// is its host's sweep's ([Waiter.sweep]), off its row, so a parked box lives
// to its pause TTL; a check's, its check runner's ([CheckBox]); any other,
// the orphan reaper's ([Local.reapOrphans]) once it is idle.
//
// # Releasing a claim
//
// To the status the claim took, the charge in the same write; a taken answer
// is the run's again.
//
// # Handing a claim back
//
// A hand-back that cannot be written ends the run only while it is still the
// claim; one the store did not answer is kept owed. No stop is reported.
//
// # Owed claim releases
//
// Kept and retried at most [answerRetryCeiling] apart, the seat's mail held; no
// claim of its job is taken here meanwhile, and a claim that wins proves it
// landed. A later job's release takes an earlier one's place.
//
// # Ending a claim
//
// Only while the run is still this call's claim, decided before reclaim.
//
// # Finishing an ending
//
// Each step a repeat makes harmless, the record deleted last; the store refuses
// a delete still owing ([ErrHandBackOwed], [ErrAnswerOwed], [ErrEndOwed]).
//
// # Resuming and settling
//
// It reports what it left the delivery: owed, gone, or spent.
//
// # What bounds a collected job's turn
//
// The turn's deadline and the resume give-up ([ResumeGiveUp]) end the run; only
// the run's own failures count.
//
// # Resumes blocked on an operator
//
// A node's failure no wait clears is raised as `executor_resume_blocked`.
//
// # Holding a refused resume
//
// A refusal of this node's models is held in memory (ADR-0064); a seat's budget
// on the row, by a fleet-time deadline (ADR-0203).
//
// # Holding a run open
//
// Its agent decides (ADR-0213).
//
// # Kept completions
//
// Each keep re-fires at its refusal's instant or [answerWaitBackstop]
// (ADR-0063).
//
// # Owed refusals
//
// On the job's record ([LaunchRecord.RefusalOwed]) before it is acknowledged,
// but an unreached job's, which may still be at work.
//
// # Re-arming owed refusals and holds
//
// The seat's recovery owes each again and asks its own gate at once.
//
// # Owed answers
//
// A reply handed back to the broker returns behind the person's next message.
// So the answer is recorded, its delivery acknowledged, and its resume retried
// ([answerRetryDelay], [MaxAnswerAttempts]) with the seat's inbox held.
//
// # A retry the seat's own conditions refuse
//
// Waits for the signal ([Coordinator.Readmit]), [answerWaitBackstop] at most.
//
// # A turn's notes
//
// They wait sealed on the run's record (ADR-0067); bounds are
// internal/agent/steer's ([NoteFiling]).
//
// # Filing and serving notes
//
// A filing is a person's note alone ([ErrNoteKind]); a serve is never a read.
//
// # A late call is handed to the job working as it lands
//
// A call whose outcome the working job's session lacks is filed as that job's
// item ([RunNote.LateCall]), only by the write that finds it late, unsealed
// since it is the log's account (ADR-0067, ADR-0073). A call outliving its
// round's collection is a late call of the round after, with no place.
//
// # A wake joins a running run
//
// The engine files somebody's message about a job's work as that job's wake
// item ([PendingStore.FileWake], ADR-3065), sealed in a domain of its own.
// Wakes between two steps join one unserved item, a meet's in room apart
// ([MaxMeetWakes]); a hook serves an item once.
// A read item is the turn's and outlives its job; an unread one goes with it,
// its delivery left to a turn of its own, but for a meet's, whose delivery is
// spent: the next job's brief reads it ([PendingRun.BriefWakes]).
//
// # Stopping a seat's running work
//
// A pause with `stop_running` must stop work in flight, which a run's turn
// hears only when it collects. [Coordinator.StopSeat] decides the stop on the
// row as every ending is decided; the ending ends the job, charges what it
// spent off its box before the box goes, and closes the turn as stopped. The
// seat fence, about ownership, leaves a running run alone.
//
// # Recovering a seat
//
// Per seat, on acquisition, never a fleet-wide boot scan, which would reap
// runs of seats peers own. Taking the seat's lease is what proves no live
// process holds a resumed or launching tail, so reaping is safe here only; a
// claim of an answer no turn took is revived instead ([Coordinator.revivable]).
//
// # The seat's recovery gate
//
// Every claim of the seat's runs here passes one gate before the store is
// asked ([Coordinator.claimGateLocked]) and waits out its pass
// ([ErrSeatRecovering]); a claim it refuses is carried past it, never lost.
package sandbox
