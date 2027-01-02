package statelog

// The alarm table lives here, not beside a subsystem: an alarm answers "is
// this node doing its job" for every subsystem above it. The package doc is
// doc.go's alone (two package comments are ADR-0008's failure).

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/errorcount"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/words"
)

// The thresholds an alarm fires at.
//
// An alarm fires at the threshold some OTHER decision already made (a stall
// grace takes a copy out of service, a read budget is what a caller was
// promised), taken from the owning package where the constant is another's;
// its own number would be a second opinion that drifts.
const (
	// PositionHeartbeat is how often a node running a state log republishes
	// its row in the fleet's position register, which the trim, the snapshot
	// gate and a joiner's donor count read. Ten seconds, from what the readers
	// need: the snapshot gate's question (is there anybody else) changes when a
	// node joins or leaves, which an operator expects in seconds. Declared here,
	// for [TrimInterval]'s reason.
	PositionHeartbeat = 10 * time.Second

	// StallGrace is how far behind a node may be before its lag is worth a
	// person's attention: four coordination heartbeats
	// ([coord.ReconcileInterval]), long enough for a rolling restart or one
	// oversized record, short enough to name a stopped node within a minute.
	StallGrace = 60 * time.Second

	// FeedReopenCeiling is the longest a change feed waits between two attempts
	// to open its consumer (internal/changefeed), and half the stall grace
	// `feed_stopped` fires at: a feed whose broker answers again is reopened
	// inside the grace, so the alarm names a broker or consumer still refusing.
	// Shorter buys little, as each attempt is a consumer create with its own
	// deadline. Declared here because the alarm's remedy states it.
	FeedReopenCeiling = StallGrace / 2

	// AlarmInterval is how often a node running a state log evaluates the
	// table: the [PositionHeartbeat] itself, so a retune cannot leave the table
	// running at a cadence its inputs are not published at.
	//
	// Slower, `apply_lag` (fires at [StallGrace], remedy promises a stopped
	// node is named within a minute) would be late by up to that period; faster
	// buys nothing, as the fastest input is measured against positions the
	// heartbeat publishes.
	AlarmInterval = PositionHeartbeat

	// DeferralGrace is how long a node may hold records it could not apply
	// before its copy of that log goes out of service (its seats stay, its
	// operations go to the other data nodes, ADR-0079). The alarm and that step
	// share the number so an operator who sees the alarm knows how long they have.
	DeferralGrace = 30 * time.Minute

	// RelapseWindow is how long an alarm must stay clear before its next raise
	// starts a new run; one raised sooner is dated from its run's first raise,
	// so a flapping condition reaches a person as a steady one.
	RelapseWindow = DeferralGrace

	// SettledAfter is how long an alarm's run lasts before the node counts it as a
	// condition that stays ([coord.AlarmMark.Settled]), which is what the Advisor
	// makes a finding of. Past a server's restart, and past the five minutes the
	// fast burn pair's short window takes to read a fault as over: one gone sooner
	// is nobody's to look into.
	SettledAfter = 10 * time.Minute

	// ExplainsFor is how long after it cleared an alarm still explains the lines at
	// error it caused ([Explains]): as long as a name counts after its last line, and
	// five minutes for that line to come after the clear, as a retry gives up. For
	// less, what the alarm explained would read as a fault of its own once it is gone.
	ExplainsFor = errorcount.Within + 5*time.Minute

	// FloorCacheStale is how old a cached trim floor may be before the node
	// stops answering from it: a minute, four of the intervals that a node
	// renews its leases at, as every cached coordination fact.
	FloorCacheStale = 4 * coord.ReconcileInterval

	// ReadBudget is what a linearizable read was promised; the barrier alarm
	// fires at a quarter of it. A read spends it on its barrier's append and this
	// node committing every earlier record that writes a row, never a barrier's
	// own checkpoint ([Runner.Reached];
	// TestNoReadWaitsOnACommitThatWritesNoRow). Two seconds stays, and a refusal
	// is the answer, not a bound to grow: a device stall has no length to size
	// against, and in a fleet it is how long a walk waits on one data node before
	// the estate router asks the next.
	ReadBudget = 2 * time.Second

	// HeadroomAlarmFraction is how little of a log's byte ceiling may remain
	// before an operator is told: a tenth, as a tenth of a 29 GiB log is days
	// of writing, time to give a broker more room that has none left. The
	// ceiling is the one ordinary writes are held to ([Reservation.Headroom]),
	// [Reservation.Bytes] below the broker's on a log with a gate reserve: where
	// writes start being refused.
	HeadroomAlarmFraction = 0.10

	// ObjectsHeadroomAlarmFraction is how little of the nats object bucket's
	// byte reservation may remain before an operator is told: twice a log's,
	// derived from [HeadroomAlarmFraction]: where the broker has no more room
	// for it, the way out is another store, where every file has to be copied
	// first. A full bucket refuses only uploads.
	ObjectsHeadroomAlarmFraction = 2 * HeadroomAlarmFraction

	// EmailSystemStoppedWindow is how long the alarm about a listed system's stopped
	// email stands: a day, so that whoever looks once a day sees it. Nobody can tell the
	// engine that they did, and the email itself is kept for a month.
	EmailSystemStoppedWindow = 24 * time.Hour

	// EmailSpaceAlarmFraction is how much of the room for the files of agents'
	// emails may be used, or of the part of it that some of those who write have
	// ([EmailSpace]), before an operator is told: four fifths, as of the bucket
	// ([ObjectsHeadroomAlarmFraction]), since what makes room is the same.
	EmailSpaceAlarmFraction = 1 - ObjectsHeadroomAlarmFraction

	// EmailNotTakenAlarm is for how long nobody may reach the agents by email
	// before an operator is told. FIVE MINUTES: the tests of a mail server are
	// asked every minute and are over soon after a restart, and other mail servers
	// that came meanwhile come again within half an hour.
	EmailNotTakenAlarm = 5 * time.Minute

	// EmailMovingAlarm is the same while the company's mail servers hear different
	// things of where the mail server's name leads. AN HOUR: a DNS server goes on
	// saying an entry that was changed for as long as that allowed, which is no
	// longer at most providers, and nobody can hurry it. Nobody has measured it.
	EmailMovingAlarm = time.Hour

	// EmailLateAlarm is for how long an email may wait for a step that a mail
	// server could take before an operator is told: [DeferralGrace], which a
	// restart or a model's short limit is over within. Whoever wrote is promised
	// a word within a day, and most of that is left then.
	EmailLateAlarm = DeferralGrace

	// HarnessMemoryAlarmFraction is how much of either bound on the harness
	// memory that waits may be used before an operator is told. Past the bound a
	// run's memory is dropped, and a seat uses up the fifth left over in about
	// six turns that each write some.
	HarnessMemoryAlarmFraction = 0.8

	// HarnessMemoryAlarmAge is how long harness memory may wait before an
	// operator is told, however little of it there is. A DAY: the sweep has then
	// tried it some ninety-five times, longer than a restart or an upgrade
	// takes, and four weeks are left before it is dropped.
	HarnessMemoryAlarmAge = 24 * time.Hour

	// WALAlarmBytes is a write-ahead log large enough to say a checkpoint is not
	// happening: a gibibyte, where the driver's 1 000-frame autocheckpoint keeps
	// it at megabytes. A copy holds it too, for its whole run (store.DB.Copies):
	// it stops every checkpoint (a gibibyte is about 2.5 MB/s through a
	// seven-minute copy of the reference company's ≈ 44 GB estate). The bound
	// stays, as a gibibyte takes the same volume whatever holds it;
	// [Reading.WALCopy] names the copy.
	WALAlarmBytes = 1 << 30

	// VolumeHeadroomFactor is how much free space a node's volume must have
	// relative to its store: a restore, a vacuum and a snapshot each need room
	// for a second copy, so 1.1 is where the next routine operation would fail.
	// The log a copy holds back is added ([Reading.CopyHeldBytes]), as a tenth
	// covers it only while the node writes under about 10 MB/s (a tenth of the
	// ~104 MB/s the copy reads); before any copy has run, the tenth stands.
	VolumeHeadroomFactor = 1.1

	// VolumeClearFactor is the multiple of the store, plus the held log, a
	// raised `volume_low` waits for before it clears: 15% above the raise, so a
	// volume hovering at the raise keeps one alarm up rather than flapping.
	VolumeClearFactor = 1.25

	// BoxRoomHeldAlarm is how long a run may wait for room, on its node or in the
	// quota of its box's namespace, before the room is the problem. A JUDGEMENT
	// CALL, as no run's length is measured to anchor it: ten minutes is past a
	// burst of messages waiting on runs about to end, and short of a working day
	// lost to a full node. Lower, a busy healthy node alarms; higher, a starved
	// one stays quiet.
	BoxRoomHeldAlarm = 10 * time.Minute

	// SealedBoxAlarm is how long a conversation's messages may wait for its box
	// before a person is told. TEN MINUTES: an
	// election, a broker's restart and a provider's blip pass within it, and so do
	// the first four tries, half a minute, one, two and four apart.
	SealedBoxAlarm = 10 * time.Minute

	// SpendUnreadWindow is how long a launch whose spend Crewlet could not
	// read whole keeps `spend_unread` up: a seat's daily cap, the shortest
	// window a budget counts, is a company day, so the alarm stands as long
	// as the day the gap slipped under its cap may still be counting. Shorter
	// clears while that day's cap still holds the short figure; longer keeps
	// it up over days whose caps the gap no longer touches.
	SpendUnreadWindow = 24 * time.Hour

	// FleetSettingAlarmAfter is how long no more streams may come to have what the fleet is to have before a
	// person is told. HALF AN HOUR: a copy of a full log of 100 GB takes a quarter of an hour on a gigabit link,
	// and a server that restarts is back long before.
	FleetSettingAlarmAfter = 30 * time.Minute

	// FleetKeyAlarmAfter is how long the next of the fleet's own keys may wait for a node before a person is told.
	// HALF AN HOUR: each node takes a moment, and what holds one up for longer is its file, or its way to the store.
	FleetKeyAlarmAfter = 30 * time.Minute

	// FilesLeftAlarmAfter is how long past its time what the company's files left behind may still be there before a
	// person is told what keeps them. TWENTY-SIX HOURS: an upload that began there right before that time counts as one
	// under way for a day, and what holds the deletion up is looked at again every hour.
	FilesLeftAlarmAfter = 26 * time.Hour

	// PoolWaitAlarm is how long a caller may queue for a database connection
	// before the pool is the problem: already half a dashboard query's budget.
	PoolWaitAlarm = 100 * time.Millisecond

	// InteractiveSearchTarget is what an interactive search was promised.
	InteractiveSearchTarget = time.Second

	// CensusDriftFactor is how far an observed read rate may exceed the rate
	// the log's sizing was derived from. Twice: the byte ceiling, trim cadence
	// and join model are all functions of that number, so at 2× they describe
	// a different company.
	CensusDriftFactor = 2.0

	// LinearizableReadsPerSeatDay is the reference company's read rate per agent
	// seat (12 500 reads a day over 100 seats), what its seats' `linearizable`
	// logs are sized from and their read models declare ([ReadModel]); each read
	// is a barrier record, a term in the byte ceiling, trim cadence and replay
	// time. Per seat because seats' tools issue the reads: company-wide it fired
	// on a two-hundred-seat company sized right. Declared, so it needs an alarm:
	// nothing else notices outgrowing it. The seats' term of [Census].
	LinearizableReadsPerSeatDay = 125

	// CredentialNoticeDays and CredentialWarningDays are how far ahead a model
	// credential's expiry is said: thirty days as a notice, seven as a warning.
	// Fixed, with no setting: a one-year token needs a month's notice to be
	// rotated calmly and a week's to be rotated at all.
	CredentialNoticeDays  = 30
	CredentialWarningDays = 7

	// LimitWaitingGrace is how long a seat may wait parked on a model's limit
	// before it is a person's problem: fifteen minutes, equal to the provider
	// park's longest re-probe step (harness's limitBackoff), so a park past it
	// is one the engine will not end soon.
	LimitWaitingGrace = 15 * time.Minute

	// MCPOutageGrace is how long an instance of an MCP server may stay down
	// before the outage is a person's problem: the restart schedule's ceiling
	// (internal/mcp's RestartCeiling, five minutes) plus one heartbeat
	// ([coord.ReconcileInterval]); past it every attempt waits the whole
	// ceiling. Spelled here, not imported, so no package reading an alarm
	// depends on the MCP client; a test holds it to the schedule's constant.
	MCPOutageGrace = 5*time.Minute + coord.ReconcileInterval

	// MCPWaitingGrace is how long an agent's instance of an MCP server may be
	// held back for a credential a provisioning pass mints before the wait is
	// a person's problem: the longest an integration waits between two passes
	// that still owe work (internal/integration's DefaultSchedule.WaitingMax,
	// five minutes) plus one heartbeat. A pass that cannot mint until a person
	// acts is not a wait: the node calls that instance failed ([MCPOutageGrace]).
	// Held to the schedule by the same test.
	MCPWaitingGrace = 5*time.Minute + coord.ReconcileInterval

	// MCPSignInNotice is how long before an MCP server's OAuth grant runs out
	// `mcp_oauth_expiring` stands: a working week and a weekend to sign in again
	// before the agents lose the server, where a vendor that states a grant's
	// life at all states months.
	MCPSignInNotice = 7 * 24 * time.Hour

	// MCPApprovalGrace is how long a call held for a person's approval
	// (ADR-0077) may wait before an administrator is told: a third of the
	// default pause TTL of a parked run's box (internal/sandbox's
	// DefaultPauseTTL, 30 minutes), leaving the rest for an answer to carry the
	// run on in its own box. Sooner, every call at Needs approval would raise
	// it. Held to the TTL by a test (internal/engine).
	MCPApprovalGrace = 10 * time.Minute
)

// ReadModel is what one domain DECLARES about the linearizable reads its log
// takes: the barrier records a day each agent seat's reads append to it.
//
// Per domain, as a barrier lands on the log of the domain a read is about: one
// figure for every log held the identity estate's, which takes none, to a census
// it was never sized for. Required of every domain with a barrier (the engine's
// register): zero is a declaration, not a default; `census_drift` then names
// the first barrier.
type ReadModel struct {
	// PerSeatDay is the linearizable reads a day each agent seat's reads put on
	// this log; zero declares that no read of the domain takes a barrier.
	PerSeatDay int
}

// Census is what one log's expected read rate is derived from.
type Census struct {
	// Reads is the log's domain's declared read model.
	Reads ReadModel

	// Seats is the running company's agent seats.
	Seats int

	// Background is the barrier records a day the engine's own periodic reads
	// put on this log whatever the seats do: the object store's collector pins
	// the estate on a fixed cadence from one data node at a time
	// (collect.PinsPerDay), each pin a barrier on every log it reads. Without
	// it a one-seat company fired census_drift, louder the smaller the company.
	Background int

	// Clients is the linearizable reads a day a log's own sizing declares for
	// readers that are neither seats nor the engine's passes: the code log's git
	// clients (gitlet.GitReadsPerDay), people and their CI, which no seat count
	// predicts. Zero on every other log. Sized by the ceiling the log's stream
	// holds, not what the company hosts now. Without it a code log alarmed past
	// 1 300 git reads a day, which one CI exceeds tenfold. A seat's and its
	// coding boxes' reads are the seats' term, re-syncs held to it
	// (gitlet.ResyncBurst); a check box's are no term's.
	Clients int
}

// Expected is the log's census: the linearizable reads a day it was sized for.
//
// [ReadModel.PerSeatDay] times seats, a company with no agent seat counting as
// one or zero would fire on its operators' first read, plus [Census.Background]
// and [Census.Clients]. It is the whole company's figure on each log it reads,
// not a share: the ceiling is sized that way, and divided, the tracker's log
// would fire doing the work it was sized for.
func (c Census) Expected() int {
	return max(c.Reads.PerSeatDay, 0)*max(c.Seats, 1) + max(c.Background, 0) + max(c.Clients, 0)
}

// Kind names one alarm: a string because it travels (a metric attribute, a log
// field, a dashboard row) and an operator has to be able to type it.
type Kind string

// The alarm kinds, one per rule in [table]: constants so a misspelling is a
// compile error, not a dashboard row nobody can find. A kind's meaning is
// [alarmMeaning] and its remedy is its rule's, both rendered by
// [AlarmReference], whose suite refuses a rule whose meaning nobody wrote.
const (
	KindApplyLag            Kind = "apply_lag"
	KindLogStopped          Kind = "log_stopped"
	KindLogTruncated        Kind = "log_truncated"
	KindReadRefusals        Kind = "read_refusals"
	KindBarrierSlow         Kind = "barrier_slow"
	KindLogHeadroom         Kind = "log_headroom"
	KindLogCeilingShort     Kind = "log_ceiling_short"
	KindBackupAge           Kind = "backup_age"
	KindTrimBlocked         Kind = "trim_blocked"
	KindDeferredOld         Kind = "deferred_old"
	KindFloorUnknown        Kind = "floor_unknown"
	KindSearchSlow          Kind = "search_slow"
	KindSearchScoped        Kind = "search_scoped"
	KindHistoryPartial      Kind = "history_partial"
	KindRecordsGated        Kind = "records_gated"
	KindRecordsMalformed    Kind = "records_malformed"
	KindFeedUnreadable      Kind = "feed_unreadable"
	KindFeedDeadLettered    Kind = "feed_dead_lettered"
	KindInboundDeadLettered Kind = "inbound_dead_lettered"
	KindFeedStopped         Kind = "feed_stopped"
	KindVolumeLow           Kind = "volume_low"
	KindWALLarge            Kind = "wal_large"
	KindPoolStarved         Kind = "pool_starved"
	KindCensusDrift         Kind = "census_drift"
	KindObjectsMissing      Kind = "objects_missing"
	KindObjectStoreShared   Kind = "object_store_shared"
	KindFilesLeftBehind     Kind = "files_left_behind"

	KindObjectsBucketNearCeiling Kind = "objects_bucket_near_ceiling"
	KindEmailSpaceNearLimit      Kind = "email_space_near_limit"
	KindEmailNotTaken            Kind = "email_not_taken"
	KindEmailLockOpen            Kind = "email_lock_open"
	KindEmailNotSent             Kind = "email_not_sent"
	KindEmailSystemStopped       Kind = "email_system_stopped"
	KindHarnessMemoryHeldUp      Kind = "harness_memory_held_up"
	KindObjectiveBurn            Kind = "objective_burn"
	KindClockSkew                Kind = "clock_skew"
	KindStreamCopyShort          Kind = "stream_copy_short"
	KindStreamWritesStopped      Kind = "stream_writes_stopped"

	// The runs in boxes on the node's machine and the room it has for them
	// (docs/guides/deployment.md, "The boxes' line"): a harness whose largest
	// resumed session does not fit in it, and launches waiting for some.
	KindBoxLineShort Kind = "box_line_short"
	KindBoxRoomHeld  Kind = "box_room_held"
	// KindBoxQuotaHeld is the node's too: its agents whose boxes are pods, waiting for
	// room in the quota of their namespace, which the whole company's boxes share.
	KindBoxQuotaHeld Kind = "box_quota_held"
	// KindRunHoldTurnedAway is the node's: runs it launched, held open for work
	// still running, whose reports the fleet has not taken.
	KindRunHoldTurnedAway Kind = "run_hold_turned_away"
	// KindSealedBoxWaits is the node's: conversations of its agents whose box cannot
	// be restored yet, their messages waiting for it, and boxes that cannot be sealed yet.
	KindSealedBoxWaits Kind = "sealed_box_waits"
	// KindReadingCountsOver is the node's: its capped runs' counts.
	KindReadingCountsOver Kind = "reading_counts_over_budget"
	// KindIssuerUnconfirmed is the company's, on the node that asks the OpenID Connect
	// issuer again: sign-ins the issuer hasn't confirmed, or can't be asked about.
	KindIssuerUnconfirmed Kind = "issuer_sign_ins_unconfirmed"
	// KindSpendUnread is the node's event log's: a launch whose spend Crewlet
	// could not read whole, counted short against its seat's cap.
	KindSpendUnread Kind = "spend_unread"

	// KindAlarmsUnjudged is part of what the alarms are judged by going unread.
	KindAlarmsUnjudged Kind = "alarms_unjudged"
	// KindFleetSettingWaits is the fleet's, on the node that brings its settings about: one that some streams
	// don't come to have. KindFleetSettingNotSet is the node's: its file asks for one that nobody set for the
	// fleet, and that the streams don't have.
	KindFleetSettingWaits  Kind = "fleet_setting_waits"
	KindFleetSettingNotSet Kind = "fleet_setting_not_set"
	// KindFleetKeyWaits is the fleet's, on the node that renews its own keys: the next one can't come into use.
	KindFleetKeyWaits Kind = "fleet_key_waits"

	// Gitlet's: a Gitlet node's own work, beside the logs', and the
	// committer's on the data node that decides a repository's pushes.
	KindCodeMaintenanceRefused Kind = "code_maintenance_refused"
	KindCodeCompactionBehind   Kind = "code_compaction_behind"
	KindCodeCommitBusy         Kind = "code_commit_busy"
	KindCodeChecksBacklog      Kind = "code_checks_backlog"
	KindCodeMergeRateOver      Kind = "code_merge_rate_over_capacity"
	KindCodeRefsNearLimit      Kind = "code_refs_near_limit"
	KindCodeCopyDamaged        Kind = "code_copy_damaged"

	// The model kinds, each about ONE model entry ([PerEntryKinds]).
	KindLLMCredentialExpiring    Kind = "llm_credential_expiring"
	KindLLMCredentialExpiresSoon Kind = "llm_credential_expires_soon"
	KindLLMSignInRefused         Kind = "llm_sign_in_refused"
	KindLLMLimit                 Kind = "llm_limit"
	KindLLMLimitWaiting          Kind = "llm_limit_waiting"
	KindLLMNoServer              Kind = "llm_no_server"
	KindCodeMirrorFailing        Kind = "code_mirror_failing"

	// The executor's: a seat's run whose finished job waits for an operator.
	KindExecutorResumeBlocked Kind = "executor_resume_blocked"
	// And one that is over and can't be closed.
	KindExecutorEndingWaits Kind = "executor_ending_waits"

	// The MCP kinds, each about ONE configured MCP server ([PerEntryKinds]).
	KindMCPServerFailing     Kind = "mcp_server_failing"
	KindMCPServerPartial     Kind = "mcp_server_partial"
	KindMCPServerWaitingLong Kind = "mcp_server_waiting_long"
	KindMCPToolsRefused      Kind = "mcp_tools_refused"
	KindMCPOAuthNeedsSignIn  Kind = "mcp_oauth_needs_sign_in"
	KindMCPOAuthExpiring     Kind = "mcp_oauth_expiring"
	KindMCPApprovalWaiting   Kind = "mcp_approval_waiting"
	KindMCPToolsChanged      Kind = "mcp_tools_changed"

	// The node kinds, each about ONE other node of the fleet ([PerEntryKinds]).
	KindNodeGone         Kind = "node_gone"
	KindNodeFailing      Kind = "node_failing"
	KindNodeRemovalWaits Kind = "node_removal_waits"
)

// EmailSpace is how many bytes the files of some agents' emails take, and how many they may.
// Whose says in words of whom they are, for whoever has only a part of the room.
type EmailSpace struct {
	Whose           string
	Bytes, MaxBytes int64
}

// Reading is everything an alarm evaluation looks at, gathered once per tick.
//
// One struct, not a callback per condition: the table is evaluated together on
// ticks that already run (every [AlarmInterval], and after the trim's
// measurements land), so its cost follows the facts read, not the alarms defined.
//
// A field this node cannot measure stays zero, and every condition reads zero
// as "nothing to report", not "at the floor".
type Reading struct {
	// Up is the kinds this node's tracker had up at its latest evaluation
	// ([Tracker.Standing]): a rule that clears past its raise ([rule.stays])
	// is judged by it.
	Up []Kind

	// At is when it was gathered, and Unread every source that didn't answer then ([Reading.Misses]).
	At     time.Time
	Unread map[Source]Unread

	// ApplyLag is how far this node's furthest-behind log is behind, by the
	// figure a request is refused on: the backlog over the drain rate, or how
	// long the checkpoint has been frozen while it owed work, whichever is
	// larger. A log Stopped names is left out of it.
	ApplyLag time.Duration

	// Stopped is the stop one log's applier stays at until somebody acts
	// ([Runner.Halted]), nil while it runs or its stop needs nobody. Per DOMAIN:
	// every log's copy is judged on its own (ADR-0079).
	Stopped *Halt

	// Rewound is one log ending below rows the fleet holds ([Runner.Rewound]),
	// nil while it does not or Stopped names it. Per DOMAIN, as Stopped is.
	Rewound *Rewind

	// Refused is one log's reads refused with none served between
	// ([Reader.RefusedRun]), zero where none stands. Per DOMAIN: one node-wide
	// run would end at another log's served read.
	Refused RefusedRun

	// BarrierP95 is the read barrier's 95th percentile.
	//
	// Every …P95 here is a histogram quantile, the upper boundary of the bucket
	// the percentile falls in ([metrics.Snapshot.Quantile]): "up to" this. An
	// alarm holds one to a budget that is itself a boundary, so it fires exactly
	// when the percentile is past the budget
	// (TestEveryPercentileAlarmIsDecidedAtABoundary), and its detail says "up to".
	BarrierP95 time.Duration

	// HeadroomFraction is how much of the byte ceiling the log's ordinary writes
	// are held to is unused ([Reservation.Headroom]). A pointer: zero (a full
	// log) and "not measured" are opposite facts. Nil is every node until the
	// trim runs once, and every node whose domain declares no ceiling.
	HeadroomFraction *float64

	// BackupAge is how old the newest verified backup point the policy counts
	// for one log is, and BackupMaxAge what the operator asked for. A zero
	// BackupMaxAge is a deployment that wants no backup policy, not an alarm.
	// Per DOMAIN ([ReportInputs.BackupMaxAge]). BackupAge is a pointer for
	// HeadroomFraction's reason: zero is reassuring (verified this second), nil
	// is "none ever recorded", and the condition says so in words. LogAge is how
	// long the log has existed, nil where unknown: what "none" is judged by.
	// BackupEarlier is that the newest is of the log before it was re-anchored, which
	// no age excuses: BackupAge is nil beside it.
	BackupAge     *time.Duration
	BackupEarlier bool
	BackupMaxAge  time.Duration
	LogAge        *time.Duration

	// TrimBlockedFor is how long the trim has been unable to advance, and
	// TrimBlockedBy names the term holding it. Per DOMAIN.
	TrimBlockedFor time.Duration
	TrimBlockedBy  string

	// TrimStuck is the trim standing still for no term's sake. Per DOMAIN.
	TrimStuck TrimStuck

	// TrimPastWindow is how many of the log's sequences lie below the age term:
	// records older than ReplayWindow that a blocked trim is keeping. Per
	// DOMAIN. Exact on a strict log, at most that on a compacted one (hence the
	// detail's "up to").
	//
	// Measured from the age term's sequence against the log's first, not
	// assumed from how long the block has lasted: a log nobody wrote to is
	// blocked for ever and holds nothing. Zero is the benign end and so is
	// unmeasured, so it needs no pointer.
	TrimPastWindow uint64

	// DeferredAge is how long this node has held the oldest record it could not
	// apply on one log, from the position heartbeat's first sighting of it (the
	// instant [Health.Fault] measures the grace from, via [DeferredSince.Age]),
	// and DeferredRecord which record: its position and the fields it needs that
	// this build does not read ([Deferral.Told]). Per DOMAIN, from
	// [DomainInputs], never the node's oldest: every log's copy is judged on its
	// own (ADR-0079), and one alarm naming the oldest hid the others.
	DeferredAge    time.Duration
	DeferredRecord string

	// FloorUnknownFor is how long one log's trim floor has been unreadable on
	// this node (from the first alarm heartbeat that could not read it) and
	// FloorUnknownCause what the latest read said: the key could not be read
	// (coordination unreachable, or its row is no floor) or the floor is at a
	// generation this node has not reached, with different remedies. One
	// duration a domain: one still served from its memo ([FloorCacheStale])
	// would otherwise be given another's age as evidence.
	FloorUnknownFor   time.Duration
	FloorUnknownCause string

	// SearchP95 is the knowledge scans this node coordinated.
	SearchP95 time.Duration

	// SearchScopedFraction is the fraction of searches answered without the
	// whole corpus.
	SearchScopedFraction float64

	// HistoryPartialFraction is the fraction of this node's fleet history reads
	// answered without every live data node, and HistoryReadBudget the budget
	// those reads waited on the others (internal/eventfan's FleetReadBudget).
	// The budget travels with the reading, not imported: the scatter is a layer
	// above this framework (ADR-0015).
	HistoryPartialFraction float64
	HistoryReadBudget      time.Duration

	// RecordsGated, RecordsMalformed and FeedUnreadable are counts over the
	// last day. Any value above zero is an alarm: a gated or a malformed
	// record is recoverable by nothing, and a change record no build could
	// translate is a wake nobody gets until a build that reads it runs.
	RecordsGated, RecordsMalformed, FeedUnreadable int

	// FeedDeadLetters is every record one log's wake feed has dead-lettered, as
	// this node last read the dead-letter stream: how long ago each was kept
	// and how long until retention lets it go, oldest first. Per DOMAIN, from
	// [DomainInputs] (internal/changefeed's DeadLetterSubject).
	//
	// Every entry is a wake nobody has had: a record no node could read, kept
	// whole until a node able to read it replays it or retention lets it go.
	FeedDeadLetters []FeedDeadLetter

	// InboundDeadLetters is every delivery the notification service's inbound
	// group never handled, kept on its unhandled subject (internal/notify's
	// UnhandledSubject), as FeedDeadLetters says. Node-wide: the group is one
	// for the fleet. Every entry is a wake nobody has had.
	InboundDeadLetters []FeedDeadLetter

	// FeedsDown is every change feed on this node that holds no consumer: which
	// feed, how long, how many attempts have failed and what the latest said.
	//
	// The outages themselves, not a count: a broker that cannot be reached
	// stops every feed, a consumer it refuses stops one. A fact of its own, as
	// a feed that cannot reach its consumer publishes no wake and
	// `objective_burn` judges only wakes that were published.
	FeedsDown []FeedOutage

	// FreeBytes and StoreBytes are one volume's free space and what this node's
	// databases occupy on it, and StoreVolume its directory: of the volumes the
	// databases are on, the one with the least room for the next copy.
	// CopyHeldBytes is the write-ahead log that copy is expected to hold back
	// while it runs, as each file's last copy measured it
	// (store.DB.CopyHoldsBack); zero where none has.
	FreeBytes, StoreBytes, CopyHeldBytes int64
	StoreVolume                          string

	// WALBytes is the larger write-ahead log's size and WALFile its database.
	// WALCopy is the copy holding that log now (the part file it writes, and how
	// many more hold the log beside it) and WALCopyFor how long, empty and zero
	// when none does: a copy holds its file's log for its whole run
	// (store.DB.Copies) and its end folds the log back in, where a log nothing
	// holds is a checkpoint that is not happening.
	WALBytes   int64
	WALFile    string
	WALCopy    string
	WALCopyFor time.Duration

	// StoreVolumeUnmeasured says which database or volume could not be measured
	// and why, empty when all were. It is the alarm, not an absence: leaving it
	// out would judge the node on its other volume.
	StoreVolumeUnmeasured string

	// PoolWaitP95 is how long a caller queues for a database connection.
	PoolWaitP95 time.Duration

	// LinearizableReads and LinearizableReadsExpected are one log's observed
	// and designed-for daily read rates: the barrier records committed to the
	// log in the last day, from every node, and its census ([Census.Expected]).
	// Per DOMAIN, from [DomainInputs]: one reading naming only the log furthest
	// past its census said nothing of a second log past its own.
	LinearizableReads, LinearizableReadsExpected int

	// LogCeilingField is the Tier A field that sets this log's byte ceiling
	// (`stream.iam_log_max_bytes`, say), named in a log's census line: one
	// remedy naming the mutation log's sent every other log's operator to the
	// wrong field. Empty where the caller named none. Per DOMAIN, from
	// [DomainInputs.CeilingField].
	LogCeilingField string

	// LogBytesPerDay is what one log took in over the trailing day, LogMaxBytes
	// the ceiling its broker enforces and ReplayWindow the `min_age` the trim
	// keeps, the window the log must be able to hold. Per DOMAIN.
	//
	// A pointer: a log that took in nothing yesterday is a measurement (it can
	// hold any window), while an unmeasured node or a log in its first two days
	// (whose trailing day contains its import) knows nothing. One
	// representation would show it as idle, and any rule dividing by the rate
	// would fire on every boot.
	LogBytesPerDay *uint64
	LogMaxBytes    uint64
	ReplayWindow   time.Duration

	// ObjectsMissing is how many files' bytes the object store does not hold,
	// holds wrong (another size or digest, or no readable object) or would not
	// answer for, as the collector's last complete audit found: on the node
	// holding the collector's duty, zero on every other, as one node's count of
	// the shared store is the fleet's. Any value above zero is an alarm, for the
	// gated record's reason: no threshold makes an unopenable file acceptable.
	ObjectsMissing int

	// ObjectsBeside is when another company's collector was last in the object
	// store that this company's works in too, zero where none does: on the node
	// that holds the collector's duty alone, as ObjectsMissing is.
	ObjectsBeside time.Time

	// FilesLeftFor is how long past its time what the company's files left in
	// the broker's own bucket is still there, FilesLeftBytes how much it is, and
	// FilesLeftWaits what keeps it: on the node that moves
	// the files alone, zero where nothing is overdue.
	FilesLeftFor   time.Duration
	FilesLeftBytes int64
	FilesLeftWaits string

	// ObjectsBucketBytes is how many bytes the nats object bucket holds, and
	// ObjectsBucketMaxBytes the reservation the broker holds it to, as the
	// collector's duty holder last read them: zero on every other node and on a
	// fleet on S3, which reserves nothing. A zero MaxBytes is "not measured",
	// never "full".
	ObjectsBucketBytes, ObjectsBucketMaxBytes int64

	// EmailSpace is how much room the files of agents' emails take: all of them
	// first, and then those of each who have a part of the room together.
	// ...LargestBytes is what the largest takes and ...LargestOf the agent it is
	// of, unless that has left. As the collector's duty holder last read them:
	// nothing on every other node and while the company's agents have no email.
	EmailSpace             []EmailSpace
	EmailSpaceLargestBytes int64
	EmailSpaceLargestOf    string

	// EmailLockOpen is what a process got past that opens emails on this mail
	// server, and on which Linux, empty where every one is locked in.
	EmailLockOpen string

	// EmailShutFor is for how long none of the company's servers has taken email, or
	// had room for a stranger's, though it is on, and EmailShutWhy what this one's
	// tests say of that, or that no live node is a mail server, in whole sentences.
	// A server that the mail server's name has left takes none, whatever its door does.
	// EmailHiddenFor is for how long this server has turned away whoever came, since
	// nobody can tell who that is, EmailHidden how many that were and EmailHiddenWhy
	// what hides them.
	// EmailShutFor is zero on a node that is no mail server while a live one is, and on
	// a mail server that the name doesn't lead to while it leads to another live one,
	// unless that one has heard otherwise itself for [EmailMovingAlarm].
	EmailShutFor   time.Duration
	EmailShutWhy   string
	EmailHiddenFor time.Duration
	EmailHidden    int
	EmailHiddenWhy string

	// EmailHeldBack is why this mail server sends none of the agents' emails
	// though it works on them, in whole sentences, and empty where it sends or
	// the mail server's name leads to another live one, which is to send them.
	// EmailLateStep is the step that an email has waited longest for of those
	// that this server could take: "agents", "checks" or "deliveries".
	// EmailLateFor is how long, EmailLateCount how many wait for that step and
	// EmailLateWhy what keeps the server from it, empty where it knows nothing.
	// Where no server works on emails, the mail servers that are meant to say
	// what is late, and which of their tests keeps them from it. All of them
	// are zero on every other node.
	EmailHeldBack               string
	EmailLateStep, EmailLateWhy string
	EmailLateFor                time.Duration
	EmailLateCount              int

	// EmailSystemsStopped is how many emails of the systems and the sites that the
	// company listed were stopped within [EmailSystemStoppedWindow], and
	// EmailSystemStopped whose the newest is, as the company calls it. As the
	// collector's duty holder last read them, and zero on every other node.
	EmailSystemsStopped int
	EmailSystemStopped  string

	// HarnessMemoryWaits is how many captures of harness memory wait for a node
	// to apply them, HarnessMemoryBytes what they store, HarnessMemoryMaxBytes
	// the bound on that, and HarnessMemoryOldest how long the oldest has waited.
	// ...Seat is the seat using the most of its own bound and ...SeatUsed how
	// much of it, 1 being all. ...Unread is how many of their records do not read
	// and ...UnreadSeat the seat of the first. ...MissingKey is a keyring key some
	// of it is sealed under that no node says it holds. As the maintenance duty's
	// holder last read them: zero on every other node.
	HarnessMemoryWaits                        int
	HarnessMemoryBytes, HarnessMemoryMaxBytes int64
	HarnessMemoryOldest                       time.Duration
	HarnessMemorySeat                         string
	HarnessMemorySeatUsed                     float64
	HarnessMemoryUnread                       int
	HarnessMemoryUnreadSeat                   string
	HarnessMemoryMissingKey                   string
	// HarnessMemoryUnasked is a node that hasn't run long enough to know whether counting it is its duty.
	HarnessMemoryUnasked bool

	// ObjectiveBurns is every service objective this node is spending the error
	// budget of too fast, each over the fastest pair of windows that fires
	// ([objectives.Meter.Burning]). Carried already judged by internal/objectives,
	// which owns the targets, windows and factors (ADR-0015).
	ObjectiveBurns []objectives.Burn

	// ClockSkew is how far this node's clock stands from the fleet's, and
	// BrokerClockSkew how far the clock of the broker member leading the
	// position register stands from it, each signed (positive is ahead) as the
	// heartbeat last measured: the median of the data nodes' stamped-vs-stored
	// skew is the fleet's clock, over ClockSkewNodes clocks. ClockSkewBound is
	// objstore.AssumedClockSkew, handed in as this framework does not import the
	// object store (ADR-0015). Zero when unmeasured; a zero bound judges nothing.
	// Two clocks: against the member alone a node read the member's drift as its
	// own.
	ClockSkew, BrokerClockSkew time.Duration
	ClockSkewNodes             int
	ClockSkewBound             time.Duration
	// ClockSkewApart is a measure whose ClockSkewNodes leave this node out: a
	// node without `data`, measured off a clock row its own that never joins
	// the median, leaving the member's half to the data nodes.
	ClockSkewApart bool

	// FleetSettingsWaiting is the settings of the whole fleet that some streams don't have yet, on the node that
	// brings them about, and FleetSettingsNotSet those that this node's own file asks for in vain.
	FleetSettingsWaiting []FleetSettingWaits
	FleetSettingsNotSet  []FleetSettingNotSet

	// KeyWaitsFor is for how long a renewal of the fleet's own keys has waited for some node, and KeyWaits for which and why, in words: on
	// the node that renews them alone, zero where it waits for none.
	KeyWaitsFor time.Duration
	KeyWaits    string

	// ShortCopies is how many streams this node's embedded broker holds fewer
	// messages of than another member, as internal/shortcopy judged it;
	// ShortCopyStream the one missing the most, ShortCopyMissing how many,
	// ShortCopyMember who holds them, ShortCopyWhole every member known to hold the
	// stream whole, ShortCopyAlike those whose copies are alike where none counts as whole yet,
	// ShortCopyFor how long it has stood, ShortCopyRefill where its
	// refill stands, where it says, and ShortCopyHalt how the sentence goes on that says
	// the stream takes no writes now. Zero where there is none.
	ShortCopies      int
	ShortCopyStream  string
	ShortCopyMember  string
	ShortCopyMissing uint64
	ShortCopyWhole   []string
	ShortCopyAlike   []string
	ShortCopyFor     time.Duration
	ShortCopyRefill  string
	ShortCopyHalt    string

	// StoppedWrites is how many things this node's embedded broker no longer
	// writes, as internal/stoppedwrites read it, and the rest is the one that costs
	// the most: StoppedWritesAll for a broker that switched every stream off, else its
	// stream, "" for the broker's own list of streams, and the consumer, "" unless it is
	// a consumer's position. StoppedWritesCopies is how many copies the stream has, zero
	// where unread. StoppedWritesAside is a broker that switched them off by itself because its list
	// of streams stopped, and StoppedWritesKept what keeps one with such a list from that.
	StoppedWrites         int
	StoppedWritesAll      bool
	StoppedWritesStream   string
	StoppedWritesConsumer string
	StoppedWritesCopies   int
	StoppedWritesAside    bool
	StoppedWritesKept     string
	// StoppedWritesLast is of how many streams the broker may hold the last whole copy among those, and
	// StoppedWritesLastKnown whether those are known to be (coord.LastCopies). StoppedWritesBackBy is
	// when the node restarts by itself at the latest for all that, to take back changed settings, zero
	// where it doesn't, and StoppedWritesStays that it would and doesn't, for that.
	StoppedWritesLast      int
	StoppedWritesLastKnown bool
	StoppedWritesBackBy    time.Time
	StoppedWritesStays     bool

	// BoxLineHarness is the harness this node's company runs in boxes on its
	// host whose run resuming the largest session it resumes would hold more
	// than the node has for its boxes, the one furthest past it; "" where every
	// one fits, or the node keeps nothing for boxes. BoxLine is what it has,
	// BoxLineMost that run's peak, and BoxLineResumes the largest session the
	// harness resumes within it, in plaintext bytes.
	BoxLineHarness                       string
	BoxLine, BoxLineMost, BoxLineResumes int64

	// BoxRoomHeld is how many runs wait for room on this node now, each a launch's
	// or that of an agent with none whose messages wait, BoxRoomHeldSeat the seat of
	// the one waiting longest and BoxRoomHeldFor how long it has. BoxRoomLacksMemory
	// and BoxRoomLacksCPU are what the first in line needs past what is free, in
	// bytes and thousandths of a core. Zero where none waits.
	BoxRoomHeld                         int
	BoxRoomHeldSeat                     string
	BoxRoomHeldFor                      time.Duration
	BoxRoomLacksMemory, BoxRoomLacksCPU int64

	// BoxQuotaHeld is how many of this node's agents with no run have messages
	// waiting for room in the quota of the boxes' namespace, BoxQuotaHeldSeat and
	// BoxQuotaHeldFor the one waiting longest and for how long, and BoxQuotaLacks
	// what the quota lacks for the first in line, in words. Zero where none waits.
	BoxQuotaHeld     int
	BoxQuotaHeldSeat string
	BoxQuotaHeldFor  time.Duration
	BoxQuotaLacks    string

	// HoldsTurnedAway is how many runs this node launched are held open while the
	// engine has turned their boxes' reports away for a whole check interval,
	// HoldsTurnedAwaySeat the seat of the one longest without a report taken and
	// HoldsTurnedAwayFor how long it has been. Zero where there is none.
	HoldsTurnedAway     int
	HoldsTurnedAwaySeat string
	HoldsTurnedAwayFor  time.Duration

	// SealedBoxWaits is how many conversations of this node's agents wait for their
	// box, to be restored or to be kept by the node it is on, SealedBoxSeat and
	// SealedBoxFor the one waiting longest and for how long, and SealedBoxWhy what
	// its last try or look found. Zero where none waits.
	SealedBoxWaits int
	SealedBoxSeat  string
	SealedBoxFor   time.Duration
	SealedBoxWhy   string

	// SealsPutOff is how many kept boxes past this node's budget wait to be sealed because
	// what a seal needs does not answer, SealsPutOffSeat the seat of the one kept longest,
	// SealsPutOffFor how long it has been so and SealsPutOffWhy what did not answer. Zero
	// where none waits.
	SealsPutOff     int
	SealsPutOffSeat string
	SealsPutOffFor  time.Duration
	SealsPutOffWhy  string

	// IssuerSignIns is how many live sign-ins the OpenID Connect issuer is asked about
	// again, on the node that asks; IssuerUnanswered how many of them had no good answer
	// for the hour, IssuerUnasked how many have no refresh token to be asked with, and
	// IssuerUnkept how many answers the coordination store hasn't taken.
	// IssuerRefusal is what the issuer last refused with, empty for none, and
	// IssuerOffline whether it is asked for `offline_access`. Zero on every other node.
	IssuerSignIns    int
	IssuerUnanswered int
	IssuerUnasked    int
	IssuerUnkept     int
	IssuerRefusal    string
	IssuerOffline    bool

	// IssuerWaiting is how many sign-ins the issuer hasn't confirmed for over an hour,
	// while no node has got through them for as long, on every node that serves the API.
	IssuerWaiting int

	// SpendUnread is how many launch records this node's event log keeps from
	// the last [SpendUnreadWindow] whose spend Crewlet could not read whole
	// (`spend_gap` of either kind), SpendUnreadUnknown how many of them read
	// none, SpendUnreadSeat the newest one's seat, SpendUnreadHarness its
	// harness and release, "" where its record names none, SpendUnreadWhy why,
	// and SpendUnreadAgo how long since it. Zero where none.
	SpendUnread        int
	SpendUnreadUnknown int
	SpendUnreadSeat    string
	SpendUnreadHarness string
	SpendUnreadWhy     string
	SpendUnreadAgo     time.Duration

	// ReadingCounts is how many capped runs' counts this node keeps apart
	// from their readings, ReadingCountsHeld what they hold, and
	// ReadingBudget the budget its readings of its runs are held to. Zero
	// where it keeps none.
	ReadingCounts                    int
	ReadingCountsHeld, ReadingBudget int64

	// CodeMaintenanceRefused is how many repositories this node's git cache
	// cannot write a bitmap of: it (charged by the repository's objects, with
	// room for one clone) needs more memory than the node can give background
	// work. CodeMaintenanceLargest is the largest charge, CodeMaintenanceBudget
	// what the node can give (internal/gitlet/cache). Zero on a node serving no
	// git.
	CodeMaintenanceRefused                        int
	CodeMaintenanceLargest, CodeMaintenanceBudget int64

	// NodeMemory is how this node divided its memory when it started, which
	// [KindCodeMaintenanceRefused]'s remedy ends with. Zero on a node serving no
	// git.
	NodeMemory NodeMemory

	// CodeCompactionBehind is how many repositories this node maintains (as
	// their MAINTAINER, the Gitlet node that merges packs and publishes layers)
	// its compactor found at the most live packs allowed, so pushes carrying a
	// pack are refused `compaction_behind`; ...Largest is the most live packs
	// among them and ...Repo that repository. Judged against
	// gitlet.MaxPacksPerRepo by the compactor (internal/gitlet/compact; ADR-0015).
	CodeCompactionBehind        int
	CodeCompactionBehindLargest int64
	CodeCompactionBehindRepo    string

	// CodeCommitBusy is how many proposals this node's COMMITTER (the first live
	// data node in a repository's rendezvous order) refused busy for a backlog
	// over the last TrimInterval: a full repository queue, the node's whole
	// bound, or a proposal that lost its time behind earlier ones
	// (internal/gitlet's Committer.AlarmReading). ...Repo has the most, ...OfRepo
	// is how many were its, ...Node met the node's bound, ...Waited waited until
	// their asker gave up. Not counted: an arrival with its attempt spent, or one
	// that lost every compare-and-set round. Judged at the committer's bounds
	// (ADR-0015); window gitlet.CommitBusyWindow.
	CodeCommitBusy       int
	CodeCommitBusyRepo   string
	CodeCommitBusyOfRepo int
	CodeCommitBusyNode   int
	CodeCommitBusyWaited int

	// CodeChecksBacklog is how many queued check attempts have waited for a
	// runner longer than their own timeout (timeout_seconds), as this node's rows
	// hold them (internal/gitlet's Reader.ChecksBacklog), exact up to
	// gitlet.BacklogScan; ...More reports more. ...Oldest is the longest wait
	// and ...Check that attempt (repository, commit, branch, check, attempt).
	// Measured from the rows by every data node, never a runner: with every
	// Gitlet node gone no check runs, the case the alarm must not miss. Judged
	// at each attempt's own timeout (ADR-0015).
	CodeChecksBacklog       int
	CodeChecksBacklogMore   bool
	CodeChecksBacklogOldest time.Duration
	CodeChecksBacklogCheck  string

	// CodeMergeRateOver is how many merge queues this node is the home of were
	// asked to land more changes within CodeMergeRateWindow (internal/gitlet's
	// MergeRateWindow) than they can: enqueues, live or ended, past the capacity
	// (config's LandingCapacity, depth × batch a round at the mean round).
	// ...Target is the queue asked furthest past it, by branch and repository,
	// with ...Asked, ...Capacity and ...Round. Judged at the queue's own capacity
	// (ADR-0015, M5-D28); raised by the home, which alone builds and times its
	// trains.
	CodeMergeRateOver         int
	CodeMergeRateOverTarget   string
	CodeMergeRateOverAsked    int
	CodeMergeRateOverCapacity int
	CodeMergeRateOverRound    time.Duration
	CodeMergeRateWindow       time.Duration

	// CodeRefsNearLimit is how many active repositories, as this node's rows hold
	// them, will reach the most live refs allowed within the ref lifecycle's
	// window unless refs are deleted (internal/gitlet's NearLimit,
	// Reader.RefsNearLimit). ...Repo is the one with the most, ...Live its live
	// refs, ...Recent those set within the window. CodeRefsLimit and
	// CodeRefsWindow are gitlet.MaxRefsPerRepo and gitlet.RefExpiry. Judged at
	// those two decisions (ADR-0015), measured by every data node on the trim's
	// tick, not a Gitlet node.
	CodeRefsNearLimit       int
	CodeRefsNearLimitRepo   string
	CodeRefsNearLimitLive   int
	CodeRefsNearLimitRecent int
	CodeRefsLimit           int
	CodeRefsWindow          time.Duration

	// CodeMirrorFailing is how many mirrors of repositories this node is home to
	// (a pull mirror's syncs, a push mirror's pushes) have not been level for
	// longer than their refresh promise: gitlet.MirrorInterval plus mirror's
	// AttemptDeadline (Mirrors.AlarmReading). ...Repo is the one failing longest
	// and ...For how long since it was last level, or since this node first tried
	// it. Judged at the mirror's own promise (ADR-0015); raised by the home alone,
	// from its memory of its attempts.
	CodeMirrorFailing     int
	CodeMirrorFailingRepo string
	CodeMirrorFailingFor  time.Duration

	// CodeCopiesDamaged is how many repository copies this Gitlet node holds
	// damaged after a repair ended nothing, or a check left what it found
	// (internal/gitlet/cache's DamagedCopies). ...Said names the first of them,
	// each with why and whether it is being repaired now, and counts the rest.
	// Judged by the cache at each repair (ADR-0015); raised by the node whose
	// copies they are.
	CodeCopiesDamaged     int
	CodeCopiesDamagedSaid string

	// ExecutorResumesBlocked is how many seats' runs, across the fleet, finished
	// their executor's job and failed their last resume on a condition only an
	// operator clears (internal/sandbox's Coordinator.ResumesBlocked).
	// ...Seat is the run waiting longest, ...Node the node holding it, ...Kind
	// the condition, ...For how long since the first such failure in a row. Read
	// fleet-wide, as a satellite holding the seat evaluates no table.
	ExecutorResumesBlocked    int
	ExecutorResumeBlockedSeat string
	ExecutorResumeBlockedNode string
	ExecutorResumeBlockedKind string
	ExecutorResumeBlockedFor  time.Duration

	// ExecutorEndingsStuck is how many runs of seats, across the fleet, are over and
	// can't be closed (internal/sandbox's Coordinator.EndingsStuck). ...Seat is the
	// one failing longest, ...Node the node holding it, ...For how long it has
	// failed, ...Error why its last try did. Read fleet-wide, as the runs waiting
	// for an operator are.
	ExecutorEndingsStuck     int
	ExecutorEndingStuckSeat  string
	ExecutorEndingStuckNode  string
	ExecutorEndingStuckFor   time.Duration
	ExecutorEndingStuckError string

	// Models is each configured model entry's condition across the fleet, and
	// ModelsAt the instant it was gathered, which expiry and waiting are
	// measured against. A zero ModelsAt gathered none and leaves every model
	// alarm as it stands; a company with no model has the instant and no entry.
	//
	// Fleet-wide, as a limit met on one node and a refusal on another are both
	// the entry's: every data node reads the live leases' model rows and the
	// secret store's write instants.
	Models   []ModelCondition
	ModelsAt time.Time

	// MCPServers is each MCP server the active configuration runs, its condition
	// joined across the fleet's live nodes, and MCPServersAt the instant it was
	// gathered, both read as [Reading.Models] and ModelsAt are.
	// Fleet-wide, like [Reading.Models], so the alarm reads the same on every
	// node.
	MCPServers   []MCPServerCondition
	MCPServersAt time.Time

	// Nodes is each other node that should run and whose engine doesn't, and NodesAt the
	// instant they were gathered. A zero NodesAt could not tell of every one, and evaluates
	// no node alarm. Read from what the fleet's stores keep, so that it reads the same on
	// every data node.
	Nodes   []NodeCondition
	NodesAt time.Time

	// NodeRemovals is each node that somebody removed, or took back, and that waits for somebody, and
	// NodeRemovalsAt the instant they were gathered. A zero one could not tell, and evaluates no alarm of them. Read
	// from the fleet's record of its removals, so that it too reads the same on every data node.
	NodeRemovals   []NodeRemovalCondition
	NodeRemovalsAt time.Time
}

// FeedDeadLetter is one dead letter as the alarm reads it: a record a log's wake
// feed dead-lettered ([Reading.FeedDeadLetters]), or a delivery the inbound
// group never handled ([Reading.InboundDeadLetters]).
type FeedDeadLetter struct {
	// Age is how long ago the dead-letter stream kept it.
	Age time.Duration

	// ExpiresIn is how long until retention (`stream.event_retention_hours`)
	// lets it go, its wake with it: zero or less once due.
	ExpiresIn time.Duration
}

// FleetSettingWaits is a setting of the whole fleet that not every stream has yet: Want is what it asks for in a
// sentence's words, For how long no more streams have come to have it, and Waits why, where that is known.
type FleetSettingWaits struct {
	Path, Want    string
	Streams, Done int
	For           time.Duration
	Waits         string
	// Files is whether it says where the company's files are to be, which no stream has: Want is the store, and For how long they haven't
	// come any nearer to it.
	Files bool
}

// FleetSettingNotSet is one that a node's own file gives, nobody has set for the fleet, and the streams don't have:
// With of its Streams have Has. Set is how `crewlet fleet set` takes what the file gives.
type FleetSettingNotSet struct {
	Path, File, Has string
	With, Streams   int
	Set             string
	// Files is whether it says where the company's files are: File is the store that the node's file names, and Has the one that they are in.
	Files bool
}

// FeedOutage is one change feed that holds no consumer.
type FeedOutage struct {
	// Source is the estate the feed reads: `work`, `page` or `chat`.
	Source string

	// For is how long it has held none: since its consumer failed, or since it
	// began, for a feed that never opened one.
	For time.Duration

	// Failures counts the failed attempts in that time and Cause is what the
	// latest said. Zero and empty before the first open answers.
	Failures int
	Cause    string
}

// ModelCondition is one model entry's condition, gathered across the fleet.
type ModelCondition struct {
	// Key is the entry's key, and Variable the variable its credential is read
	// from ("" where it reads none).
	Key, Variable string

	// ExpiresAt is when its credential expires, zero when unknown: a key, an
	// environment value, a login, or a harness that declares no lifetime.
	ExpiresAt time.Time

	// RefusedAt is the latest auth failure on any live node when no older
	// than the latest answer on any node, both by age on the node status
	// bucket's clock (internal/engine's modelConditions), zero otherwise: the
	// writer's instant, shown only, never judged. RefusedOn is the node that
	// met it, and RefusedSaid what the harness said.
	RefusedAt              time.Time
	RefusedOn, RefusedSaid string

	// NoSignInOn is each live node nothing signs the entry in on where an agent
	// or a helper (Ask Crewlet, the Advisor, a check of email) would run it there,
	// sorted. A node nobody runs it on is no alarm.
	NoSignInOn []string

	// Unserved is what keeps agents that use it from every node, nil where nothing of it does.
	Unserved *ModelUnserved

	// SittingOut is the window with the most left across live nodes, nil if
	// none, and WaitingSince when the longest wait began; zero when none
	// waits. Each is RESTATED ON THE GATHERING NODE'S CLOCK from what the
	// node status bucket's clock leaves of it (internal/engine's
	// modelConditions), after [Reading.ModelsAt]: a reading is judged only
	// where it was gathered, so a window ends late and a wait counts short
	// against ModelsAt, never early.
	SittingOut   *coord.ModelSitOut
	WaitingSince time.Time
}

// MCPServerCondition is one MCP server's condition, joined from every live
// node's status record row for it ([coord.MCPServerStatus]).
//
// One per server the configuration runs: a server turned off (`enabled:
// false`) raises nothing, and one only a node on another revision still
// reports is that node's apply, which the control plane already names.
type MCPServerCondition struct {
	// Server is the server's name in `mcp_servers`.
	Server string

	// Started, Failed and Waiting are its instances summed over every node:
	// serving, not serving, and held back unstarted for a credential a
	// provisioning pass mints. The MCP answer decides a server's state from
	// these sums, so `mcp_server_failing` stands on a server the page calls
	// failing and `mcp_server_partial` on one it calls partial.
	Started, Failed, Waiting int

	// DownSince is the earliest instant a failed instance on any node stopped
	// serving or first failed to start, zero when none has, and Down the
	// instance it dates: an instance that keeps failing across retries keeps
	// one clock.
	DownSince time.Time
	Down      MCPInstanceNote

	// WaitingSince is the earliest instant an instance on any node was held back
	// for its credential, zero when none waits, and Wait that instance, its
	// Said the wait's own sentence (the variables, and the integration that
	// mints them).
	WaitingSince time.Time
	Wait         MCPInstanceNote

	// Refused are the tools an instance lists that are offered under no name,
	// each by the name it would be filed under, once across the fleet and sorted
	// (a node names at most [coord.MaxMCPToolNotes]); RefusedCount is how many
	// there are as the node counting the most counts them, never fewer than
	// Refused lists.
	Refused      []string
	RefusedCount int

	// SignIn is the server's OAuth sign-in, nil for a server not using OAuth.
	SignIn *MCPSignInCondition

	// Approvals is how many calls to the server's tools agents' runs hold for a
	// person's approval (ADR-0077), ApprovalSince when the longest-waiting was
	// held (zero with none), and Approval that call.
	Approvals     int
	ApprovalSince time.Time
	Approval      MCPApprovalNote

	// Changes is how many of the server's tools are held at Needs approval
	// because their definition changed since their level was decided, or the
	// server added them after its first listing (ADR-0078); Loosened how many
	// claim less risk than before; ChangeSince when the fleet first saw the
	// change seen first (zero where schemas are not stored); and Change that
	// change.
	Changes     int
	Loosened    int
	ChangeSince time.Time

	// ChangesUnread is a server whose tool changes the gathering node could not
	// judge (live listings or accepted levels unread, or no live node lists the
	// server): not the same fact as no change.
	ChangesUnread bool
	Change        MCPChangeNote
}

// MCPChangeNote is the one change to a server's tools its condition names: the
// tool, by the server's own name for it, whether it was added or changed, and
// whether it now claims less risk.
type MCPChangeNote struct {
	Tool, Kind string
	Loosened   bool
}

// MCPApprovalNote is the one held call a server's condition names: the seat
// whose run made it, and the tool as the run called it.
type MCPApprovalNote struct {
	Seat, Tool string
}

// MCPSignInCondition is an MCP server's OAuth sign-in, as the fleet's record
// of its grant holds it ([coord.OAuthGrant]): never a token.
type MCPSignInCondition struct {
	// Unread is that the record could not be read, nor ever was: the rest is then no answer.
	Unread bool

	// Held is whether anybody holds a grant for the server.
	Held bool
	// Failure is its vendor's words for the renewal it refused for good,
	// bounded and redacted, and FailedAt when; "" while the grant renews.
	Failure  string
	FailedAt time.Time
	// Expiry is when the grant runs out where its vendor said, zero where
	// it did not.
	Expiry time.Time
}

// downUnread reports whether s is down somewhere, and nobody could read whether that is for its sign-in.
func (s MCPServerCondition) downUnread() bool {
	return s.Failed > 0 && s.SignIn != nil && s.SignIn.Unread
}

// needsSignIn reports whether s is a server nobody is signed in to, whose vendor
// refused to renew its grant, or whose every instance is held back for a
// sign-in (a grant made for an address the server is no longer at): what
// `mcp_oauth_needs_sign_in` stands on, and the failing and partial kinds leave
// to it.
func (s MCPServerCondition) needsSignIn() bool {
	return s.SignIn != nil && (!s.SignIn.Held || s.SignIn.Failure != "" || s.heldForSignIn())
}

// heldForSignIn reports whether no instance of s serves and the one down
// longest is held back for a sign-in, in the nodes' own class.
func (s MCPServerCondition) heldForSignIn() bool {
	return s.Started == 0 && s.Failed > 0 && s.Down.Class == MCPNeedsSignInClass
}

// MCPNeedsSignInClass is the failure class a node reports an instance held
// back for a sign-in under (internal/mcp's FailNeedsSignIn), spelled here as
// the outage grace is, and held to the client's by a test.
const MCPNeedsSignInClass = "needs_sign_in"

// MCPInstanceNote is the one instance a server's condition names: the node it
// is on, its seat's handle ("" for a shared server's), its failure class ("" for
// a wait, or a failure no class fits) and what was said, as the heartbeat
// carries it (redacted, and bounded to [coord.MaxMCPErrorBytes]).
type MCPInstanceNote struct {
	Node, Seat, Class, Said string
}

// Alarm is one condition currently true on this node.
//
// Tagged like every struct in [Report]: it is reached through
// `GET /worklet/retention`, so its field names are a wire contract. Untagged,
// `crewlet retention status` survived only because Go's decoder matches field
// names case-insensitively; every other reader (the dashboard, `jq`) is case
// sensitive and read the alarm as absent.
type Alarm struct {
	// Kind is which alarm.
	Kind Kind `json:"kind"`

	// Title and Person are the kind's static words for a company owner: what is
	// wrong, then what it affects and what to do. Detail and Remedy stay the
	// operator's.
	Title  string `json:"title"`
	Person string `json:"person"`

	// Detail says what was measured, in the operator's units: "this node is
	// 4m12s behind", not "apply_lag". For a per-log condition it is the most
	// pressing log's measurement; each [Alarm.Domains] entry carries its own.
	Detail string `json:"detail"`

	// Remedy is what to do about it, carried on the alarm so every surface
	// renders the same one.
	Remedy string `json:"remedy"`

	// Domains is every log this alarm stands on, for a condition of a log
	// rather than the node ([PerLogKinds]). Empty for a node-wide one.
	//
	// One alarm per kind, its logs in it: one alarm per log told the health
	// count four while the gauge said one. Where no trim term holds them, one
	// entry names every log it was measured on. The log lines stay per log: the
	// [Tracker] forms one instance per (kind, log), so a log joining or leaving
	// writes its own `alarm_raised` or `alarm_cleared`.
	Domains []AlarmDomain `json:"domains,omitempty"`

	// Entries is everything this alarm stands on, for a condition about one thing
	// of the company's ([PerEntryKinds]), Domains' analogue: one alarm per kind,
	// leading with the longest-standing entry's detail, and one pair of log lines
	// per entry. Empty for every other kind.
	Entries []AlarmEntry `json:"entries,omitempty"`
}

// AlarmEntry is one thing an alarm stands on, by what its kind is about ([About]).
type AlarmEntry struct {
	// Key is what it is called: a model entry's key in `providers.llm`, an MCP
	// server's name in `mcp_servers`, a node's id.
	Key string `json:"key"`

	// Detail is this entry's own measurement.
	Detail string `json:"detail"`

	// Since is when the condition began for this entry: the report that opened
	// a sit-out, the first park, the refusal, the instant an expiry came within
	// the threshold, an MCP instance went down or was held back, or a node was
	// last heard from or first failed to start. Zero where the condition has no
	// instant of its own.
	Since time.Time `json:"since,omitzero"`

	// Seat is the agent seat, by handle, whose instance the measurement names:
	// an agent's instance of an MCP server that is down or waiting. A shared
	// server's instance and an entry of any other kind name none. A remedy aimed
	// at one agent's instance acts on it.
	Seat string `json:"seat,omitempty"`
}

// AlarmDomain is one measurement an alarm stands on, and the logs it was
// taken on.
type AlarmDomain struct {
	// Domains is the logs' registered names, in the report's order, never
	// empty. One log wherever Term is set: a held trim's entry carries that
	// log's own instant and count. Otherwise every log measured identically is
	// carried once, naming them all, and each surface renders what it is given:
	// a missing backup was printed once per log under a headline that already
	// said it.
	Domains []string `json:"domains"`

	// Detail is these logs' measurement, in the operator's units; under
	// [KindBackupAge] followed by the held trim's where Term is set, since that
	// log raises no [KindTrimBlocked] to say it.
	Detail string `json:"detail"`

	// Term is the trim term holding this log, where the alarm is about its trim
	// and that runs ([TrimStuck]):
	// under [KindTrimBlocked], and under [KindBackupAge] for a log the backup
	// term holds, which raises no [KindTrimBlocked]. It is the term's own name,
	// which `crewlet retention status` prints and the retention guide is
	// indexed by.
	Term TermName `json:"term,omitempty"`

	// Since is when this log's trim stopped advancing, wherever Term is set: an
	// instant, so a reader renders the age against its own clock.
	Since time.Time `json:"since,omitzero"`
}

// rule is one row of the table.
type rule struct {
	kind Kind
	// fires reports whether the condition holds, and with what detail. A
	// closure, as half the conditions compare two fields of the reading.
	fires func(Reading) (string, bool)
	// stays, where set, keeps a node-wide alarm that is up ([Reading.Up])
	// standing: a wider condition than fires, so a reading hovering at the
	// raise threshold does not flap.
	stays func(Reading) (string, bool)
	// unread, where set, reports that this node hasn't asked yet what a node-wide condition is
	// judged by, so an alarm that is up stands ([Unjudged]).
	unread func(Reading) bool
	// from is the sources it is judged by, where one of them may not answer, beside those of each's
	// family: unread, the rule neither raises nor clears ([rule.silent]).
	from []Source
	// partly is the sources that answer for a part of it: with one unread the rule is judged by the rest,
	// which can raise it and not end it ([rule.lacks]). A per-entry rule says which entries that leaves
	// ([eachOf.unless]).
	partly []Source
	// remedy is what an operator does about it.
	remedy string
	// onNode, where set, ends an alarm's remedy with figures of the node it
	// fires on. [AlarmReference] and [Describe], which speak of no node, print
	// remedy alone, so remedy names each figure in words.
	onNode func(Reading) string
	// title and person are what a company owner reads ([Alarm.Title],
	// [Alarm.Person]), declared on the row so no kind ships without them.
	title, person string
	// perLog marks a condition of one log rather than the node, evaluated once
	// per log from that log's inputs and listed under the kind's one alarm
	// ([Alarm.Domains]), its log lines written per log by the [Tracker]. Held
	// against what the report raises per log by a test in both directions: a
	// flag nothing checked would be the second opinion the table prevents.
	perLog bool
	// ofStream marks one of those judged by what the log's stream says: unread, it says
	// nothing, and what stood on that log stands ([ReportInputs.unheard]).
	ofStream bool
	// each marks a condition about one of a [family], evaluated once for each of
	// them and listed under the kind's one alarm ([Alarm.Entries]). fires is
	// unused.
	each entryRule

	// halts marks a condition under which work stands still until a person ends
	// it: nothing the engine does will, so it is settled as it is raised.
	halts bool

	// known marks a condition the row itself says everything of: the one step that
	// ends it, which only a person takes, or that nothing need be done. A notice
	// says it, and the Advisor finds nothing to look into ([Known]).
	known bool

	// environment marks a state of the machine or of the fleet's shared parts (a
	// volume, a pool, a clock, a feed, an applier): while it stands on a node, what
	// fails there looks like the engine's own fault and is put down to it.
	environment bool

	// explains is the names of the lines at error this condition is made of, or
	// logs for as long as it stands, on whichever node logs them ([Explains]).
	explains []string

	// local marks a node-wide condition judged from what a node measures of
	// itself alone (its own store, recorder and objective meter), which a
	// node running no state log judges on its own table too ([LocalKinds],
	// [EvaluateLocal]): the node it describes is the node that measured it,
	// so no other node can raise it for that node.
	local bool
}

// about is what the rule is judged once for each of, "" for one about the node
// or its logs.
func (rule rule) about() About {
	if rule.each == nil {
		return ""
	}
	return rule.each.about()
}

// table is every alarm this engine can raise, in the order they are reported.
var table = []rule{
	{
		kind:        KindApplyLag,
		environment: true,
		title:       "A server is falling behind",
		person: "A server is behind on the company's recent changes, so it takes on no new agents. " +
			"Check it if it does not catch up.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("this node is %s behind the log", spoken(r.ApplyLag)),
				r.ApplyLag > StallGrace
		},
		// A log that couldn't be asked how far it goes may be the one furthest behind.
		partly: []Source{SourceLogStreams},
		remedy: "Check this node's applier: `crewlet retention status` names the " +
			"domain and its position. A node that is behind keeps the seats it " +
			"holds and claims no new ones. Only if its position stops moving for " +
			"the stall grace, or it holds a record it cannot decode past the " +
			"deferral grace, is its copy wrong rather than behind: that log's copy " +
			"then goes out of service, and its operations go to the other data " +
			"nodes until the copy recovers; the node's seats stay.",
	},
	{
		// Per log, and at once: nothing the node does on its own ends a halt
		// ([Runner.Halted]), and a failure being retried ([Runner.Retrying]) has
		// taken the copy out of service already. It takes such a log out of
		// [KindApplyLag] and of [KindReadRefusals], so one stop is one alarm.
		kind:        KindLogStopped,
		halts:       true,
		environment: true,
		title:       "A server stopped applying changes",
		person: "A server can no longer take in some of the company's changes, so it stopped answering for them. " +
			"Follow the steps in its details.",
		perLog: true,
		fires: func(r Reading) (string, bool) {
			if r.Stopped == nil {
				return "", false
			}
			return r.Stopped.said(), true
		},
		remedy: "Do what each log's line says. Upgrading the node ends the stop only " +
			"where the line says a newer build wrote the record. Until it ends, this " +
			"node's copy of that log is out of service: the log's operations go to the " +
			"other data nodes, or are refused where there is none, while every other " +
			"log's copy keeps serving and the node keeps its seats. `crewlet retention " +
			"status` on this node gives the applier's own words for it.",
	},
	{
		// Per log, on every node that refuses over it: the one whose rows the log
		// lost may be the only data node there is. After the stall's grace, since a
		// stream member that has not caught up reads the same after an election.
		kind:        KindLogTruncated,
		halts:       true,
		environment: true,
		title:       "The message broker is missing recent changes",
		person: "No data was deleted, but the message broker is missing changes a server still has. " +
			"Some changes are refused until somebody picks which to keep.",
		perLog: true,
		fires: func(r Reading) (string, bool) {
			if r.Rewound == nil {
				return "", false
			}
			return r.Rewound.said(), r.Rewound.For > StallGrace
		},
		remedy: "First start every data node, and evict one that is gone for good: one " +
			"that has not reported since the restore is not counted, and if it holds " +
			"what no other node does, it waits for a decision when it is back. Then choose ONE node for the whole restore and run every " +
			"line's command on it before anything else writes to the logs. A log that " +
			"`log_stopped` names over the same restore counts too: re-anchor it on the " +
			"same node. Every other data node then replaces its whole database with that " +
			"node's, but waits while its rows hold what another log lost, until the chosen " +
			"node re-anchors that log too. Two nodes that each re-anchor a log can adopt " +
			"from neither. `crewlet retention status` shows which node is ahead on which " +
			"log. Where a line names another node, the chosen one has nothing to re-anchor " +
			"if its own rows end within that log and `log_stopped` does not name that log " +
			"there: stop the other node, " + MoveAside + " and start it " +
			"again, which gives up what only its rows hold. " + AsksOnce + ". Otherwise the command refuses there, and `-force` gives up what only " +
			"the other node holds. Only the usage days are re-anchored on each data " +
			"node, as their line says. To give up a node's newer rows, while " +
			"another data node still serves the log, stop it, " + MoveAside +
			" and start it again, or evict it with `crewlet retention evict`. Where none " +
			"does, bring the rows and the broker back from one backup with `crewlet " +
			"restore`. See docs/guides/retention.md, \"Re-anchoring a recreated or " +
			"restored log\".",
	},
	{
		kind:  KindReadRefusals,
		title: "A server is refusing reads",
		person: "A server refuses reads for a reason other than catching up, so some pages fail to load. " +
			"Its details say the reason.",
		perLog: true,
		fires: func(r Reading) (string, bool) {
			return r.Refused.said(), r.Refused.Span() > coord.ReconcileInterval
		},
		remedy: "Look up the code the last read was refused with in " +
			"docs/guides/consistency.md, \"The refusals\", which says what each needs. " +
			"This clears when a read of that log at that level is served again, or an " +
			"hour after the last refused one: then nobody reads it any more, and " +
			"nothing says that the cause is gone.",
	},
	{
		kind:  KindBarrierSlow,
		title: "Reads are slow on a server",
		person: "Reads that need the latest changes wait too long on a server, so pages load slowly. " +
			"Check the message broker and the server's storage.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("the read barrier's p95 is past %s, a quarter of the "+
					"read budget: up to %s", spoken(ReadBudget/4), spoken(r.BarrierP95)),
				r.BarrierP95 > ReadBudget/4
		},
		remedy: "The barrier is an append and a wait: check the broker's own " +
			"latency and this node's apply drain before looking anywhere else.",
	},
	{
		kind:  KindLogHeadroom,
		title: "A data log is almost full",
		person: "A data log is close to its size limit, and once full it refuses new changes. " +
			"Raise its limit or unblock its cleanup.",
		perLog:   true,
		ofStream: true,
		fires: func(r Reading) (string, bool) {
			if r.HeadroomFraction == nil {
				return "", false
			}
			return fmt.Sprintf("%.0f%% of the log's byte ceiling for "+
					"ordinary writes is left%s", *r.HeadroomFraction*100, r.ceilingField()),
				*r.HeadroomFraction < HeadroomAlarmFraction
		},
		remedy: "Give the log a larger ceiling with `crewlet fleet set` and the setting " +
			"that its line names, while the company works, such as `crewlet fleet set " +
			"stream.tracker_log_max_bytes=32GiB`. Or find out why the trim is not " +
			"advancing (`crewlet retention status` names the term holding it). " +
			"A full log refuses writes; it does not drop records. On a log " +
			"that claims identity the top of the ceiling is kept for gate " +
			"records, so if the term is a node that is gone for good, removing " +
			"it (`crewlet fleet remove`) still unpins the trim.",
	},
	{
		// The forward-looking half of the headroom alarm, with a different
		// remedy: the trim never removes a record younger than `min_age`, so a
		// log whose ceiling is smaller than `min_age` of its writing fills with
		// every term satisfied. Only the ceiling or the window can fix that.
		// No threshold of its own (ADR-0015): it fires where the window no longer
		// fits in the ceiling.
		kind:  KindLogCeilingShort,
		title: "A data log will fill up",
		person: "At its current rate a data log fills before its cleanup may remove anything, " +
			"and then refuses new changes. " +
			"Raise its size limit.",
		perLog:   true,
		ofStream: true,
		fires: func(r Reading) (string, bool) {
			if r.LogBytesPerDay == nil || r.LogMaxBytes == 0 || r.ReplayWindow <= 0 {
				return "", false
			}
			short, is := CeilingShort(*r.LogBytesPerDay, r.LogMaxBytes, r.ReplayWindow)
			return short + r.ceilingField(), is
		},
		remedy: "Give the log a larger ceiling with `crewlet fleet set` and the setting " +
			"that its line names, while the company works, to at least the window's worth at " +
			"this rate, or shorten `stream.tracker_retention.min_age` if the " +
			"deployment does not need that window. Unblocking the trim cannot " +
			"help: it never removes a record younger than min_age.",
	},
	{
		// One threshold: the newest backup passing backup_max_age (a second clause
		// on how long the first had held made a 24-hour policy alarm at 48).
		// Two states, as no backup at all is not an old one: both fire, the detail
		// says which, and no age is fabricated for the first. A LOG YOUNGER THAN
		// THE POLICY is owed none yet: raised at once, every new company opened on
		// an alarm its schedule clears within the hour, and a real one reads alike.
		kind:  KindBackupAge,
		from:  []Source{SourceBackups},
		title: "No recent backup",
		person: "Without a recent verified backup, " +
			"data logs are not cleaned up and grow until they refuse changes. " +
			"Take one now, then see why none ran.",
		fires: func(r Reading) (string, bool) {
			if r.BackupMaxAge <= 0 {
				return "", false
			}
			// Worded for one log or many: carried once after all their names.
			if r.BackupEarlier {
				return fmt.Sprintf("no verified backup has been recorded since the log was "+
					"re-anchored, and the policy asks for one every %s", spoken(r.BackupMaxAge)), true
			}
			if r.BackupAge == nil {
				if r.LogAge != nil && *r.LogAge <= r.BackupMaxAge {
					return "", false
				}
				return fmt.Sprintf("no verified backup has been "+
					"recorded, and the policy asks for one every %s",
					spoken(r.BackupMaxAge)), true
			}
			return fmt.Sprintf("the newest verified backup is %s "+
					"old, and the policy asks for %s", spoken(*r.BackupAge),
					spoken(r.BackupMaxAge)),
				*r.BackupAge > r.BackupMaxAge
		},
		remedy: "Run `crewlet backup` against any node, whatever its roles; for a log " +
			"re-anchored since, against one that stands at the log's present " +
			"generation. Then find why none ran: a data node backs itself up unless " +
			"`backup.enabled` is false, and its log says why it did not " +
			"(`backup_schedule_skipped`, `backup_schedule_failed`), most often a " +
			"disk without the room. Under `backup_floor: " +
			"operator`, acknowledge each named log's off-host copy with " +
			"`crewlet retention ack -stream <its stream> -position <n> " +
			"-taken-at <t>`, n being the sequence the copy reaches and t the " +
			"instant the copy was taken. The trim does not advance " +
			"a log past a backup older than the policy, and does not " +
			"advance it at all until there is one.",
		perLog: true,
	},
	{
		// A blocked trim is ordinary until it has cost something (every fresh
		// deployment has one). Fires at the replay window plus one tick
		// (ADR-0015): `min_age` is what every sanctioned block is held under, the
		// tick the block's resolution (`blocked_since` moves only with the trim);
		// and only while the log holds a record past the window. The term is a
		// field ([AlarmDomain.Term]), not in the sentence: one alarm carries logs
		// held by different terms. A trim that does not run, or removes nothing,
		// is judged first and at once whatever the log holds: its row is old news.
		kind:  KindTrimBlocked,
		from:  []Source{SourceFloors},
		title: "Log cleanup is stuck",
		person: "A data log's cleanup has stalled, so the log keeps growing toward its size limit. " +
			"Fix what is holding it.",
		perLog:   true,
		ofStream: true,
		fires: func(r Reading) (string, bool) {
			if detail, stuck := r.TrimStuck.said(); stuck {
				return detail, true
			}
			if r.TrimBlockedBy == "" || r.ReplayWindow <= 0 || r.TrimPastWindow == 0 {
				return "", false
			}
			return fmt.Sprintf("the trim has not advanced for %s, and the log is "+
					"keeping up to %d record(s) older than its %s replay window",
					spoken(r.TrimBlockedFor), r.TrimPastWindow, spoken(r.ReplayWindow)),
				r.TrimBlockedFor > r.ReplayWindow+TrimInterval
		},
		remedy: "Where a line says that the trim has not run, or removed nothing, " +
			"do what its reason asks for: bring the copy it names back into service, " +
			"or look at the node it names. One data node whose copies all serve is " +
			"enough to run the trim for every log. Otherwise the " +
			"term holding each log names what to fix, and `crewlet " +
			"retention status` prints it with what it has and what it wants. " +
			"Until it is fixed the log grows toward its ceiling by a day of " +
			"records every day.",
	},
	{
		// Per log: every log's copy is judged on its own (ADR-0079), see
		// [Reading.DeferredAge].
		kind:  KindDeferredOld,
		title: "A server cannot read new changes",
		person: "A server runs an older version that cannot read changes other servers write, " +
			"so it stopped serving the affected logs. " +
			"Upgrade that server.",
		perLog: true,
		fires: func(r Reading) (string, bool) {
			what := "the oldest record on this log that this node cannot apply"
			if r.DeferredRecord != "" {
				what += " (" + r.DeferredRecord + ")"
			}
			return fmt.Sprintf("%s has been held for %s, past the %s deferral grace, "+
					"at which this node's copy of this log goes out of service", what,
					spoken(r.DeferredAge), spoken(DeferralGrace)),
				r.DeferredAge > DeferralGrace
		},
		remedy: "This node is running a build that cannot decode records its peers " +
			"are writing. Upgrade it. Its copy of each log named has already gone " +
			"out of service, and what the estate routes to that log is answered " +
			"by the other data nodes; every other log's copy keeps serving here. " +
			"On the identity log, what this node answers from its own rows is " +
			"not routed: the sign-ins, sessions and tokens of anybody the held " +
			"record may be about, and every directory decision, answer 503 here " +
			"until the node can read the record.",
	},
	{
		// Per log: a read refuses on that log's floor, and a floor ahead of this
		// node is one log's re-anchor.
		kind:        KindFloorUnknown,
		environment: true,
		title:       "A server cannot serve a data log",
		person: "A server cannot read a data log's cleanup point, so it refuses reads of that log. " +
			"If it lasts, check the message broker.",
		perLog: true,
		fires: func(r Reading) (string, bool) {
			detail := fmt.Sprintf("this log's trim floor has been unreadable here "+
				"for %s", spoken(r.FloorUnknownFor))
			if r.FloorUnknownCause != "" {
				detail += ": " + r.FloorUnknownCause
			}
			return detail, r.FloorUnknownFor > FloorCacheStale
		},
		remedy: "Read the cause. An unreachable coordination store clears when " +
			"coordination does, and every log on this node says so at once. A " +
			"damaged row is written anew by the next run of the trim, which a " +
			"data node with the `workers` role takes: if it stays, look at that " +
			"node's `retention_trim_failed` line. A floor published at a later " +
			"generation than this node's means that log was re-anchored and this " +
			"node was not (see re-anchoring in docs/guides/retention.md). Every " +
			"read of a named log on this node, and its every write at an " +
			"expectation of zero, is refused until its floor can be read. A log " +
			"whose floor has gone unread for less than four heartbeats is not " +
			"named: its reads are still served from the floor it last read, " +
			"though its writes at an expectation of zero are already refused. See " +
			"docs/guides/retention.md, \"An unreadable trim floor\".",
	},
	{
		kind:  KindSearchSlow,
		title: "Search is slow",
		person: "Search is slower than its target because the " +
			"content has outgrown what one server can scan. " +
			"Add a data server to share the work.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("interactive search is past its %s target at p95: up to %s",
					spoken(InteractiveSearchTarget), spoken(r.SearchP95)),
				r.SearchP95 > InteractiveSearchTarget
		},
		remedy: "The corpus has outgrown what one node's share can scan in " +
			"the budget. Adding a data node divides the buckets again, with " +
			"no configuration and no rebuild; a node without `data` takes " +
			"no range. See docs/guides/search.md.",
	},
	{
		kind:  KindSearchScoped,
		title: "Search covered only part of the content",
		person: "Some searches skipped part of the content because a server did not answer, " +
			"so results may be incomplete. " +
			"Check that server if it lasts.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%.0f%% of searches were answered over part of the "+
				"corpus", r.SearchScopedFraction*100), r.SearchScopedFraction > 0
		},
		remedy: "A node did not cover its bucket range, so part of the corpus " +
			"went unscanned: it was unreachable; or its own lexical index has " +
			"not finished its first lap, which is what a node that joined a " +
			"few minutes ago looks like and clears itself; or its copy of what " +
			"the search reads is out of service (its `estate_copy_not_served` " +
			"line names the domain and the fault), which does NOT clear itself: " +
			"it lasts until that copy recovers or the node adopts a snapshot. " +
			"Either reply costs only the search that hears it (the asking node " +
			"gives that node's range, its own included, to the others for " +
			"half a minute), so a " +
			"fraction that stays up is a node that keeps answering so. The " +
			"answers were complete for what was searched and silent about what " +
			"was not; the log line names who was absent.",
	},
	{
		// The fleet read budget is the threshold, borrowed (ADR-0015): the
		// detail names the value the reading carries ([Reading.HistoryReadBudget]).
		// Process-wide, not per log: the reads are of each data node's own event
		// log, which is no state log.
		kind:  KindHistoryPartial,
		title: "History is missing some entries",
		person: "Some history views missed a server's entries because it answered too slowly. " +
			"Check that server's storage and network.",
		fires: func(r Reading) (string, bool) {
			budget := "the fleet read budget"
			if r.HistoryReadBudget > 0 {
				budget = "the " + spoken(r.HistoryReadBudget) + " fleet read budget"
			}
			return fmt.Sprintf("%.0f%% of fleet history reads were answered without "+
					"every data node, because one did not answer inside %s",
					r.HistoryPartialFraction*100, budget),
				r.HistoryPartialFraction > 0
		},
		remedy: "Turn-level history lives only on the data node that published " +
			"it or keeps it in custody, so a partial answer is missing that node's " +
			"rows, and every answer names the node in its `coverage`. A node that " +
			"has left the fleet is gone with its detail, and the aggregates survive " +
			"it in the usage domain; a live node that keeps missing the budget is " +
			"slow on its own store or its route, and its own `pool_starved` and " +
			"`apply_lag` alarms say which.",
	},
	{
		kind:  KindRecordsGated,
		title: "Some changes were dropped",
		person: "Some changes were dropped and cannot be recovered. " +
			"Check today's server logs to see which server wrote them.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d record(s) were dropped by an apply gate in the "+
				"last day", r.RecordsGated), r.RecordsGated > 0
		},
		// Fields by their keys on the line: the writer is under `writer`, and a
		// remedy calling it "the operator" sent readers looking for a field no
		// line carries. TestTheRecordsGatedRemedyNamesWhatItsLineCarries holds
		// every field named here to the line the applier writes.
		remedy: "A gated record is recoverable by nothing. Each drop's " +
			"`statelog_record_gated` log line names the `gate` that dropped it, " +
			"the record's `position` and `kind`, and the `writer` (the node " +
			"that wrote it); this is worth reading today.",
	},
	{
		// Its own kind, not a gated record's: a gate drops a good record because of
		// what happened around it, and this one was never good, so what to do about
		// it is a defect of this build to report rather than an order of events.
		kind:  KindRecordsMalformed,
		title: "Some records could not be kept",
		person: "Some records could not be kept, so parts of agents' history are missing. " +
			"Please report this fault with today's server logs.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d malformed record(s) were found or refused in the last day",
				r.RecordsMalformed), r.RecordsMalformed > 0
		},
		remedy: "A malformed record is recoverable by nothing, and no retry changes " +
			"it. Each `statelog_record_malformed` log line names the `position`, the " +
			"`operation`, the `writer` (the node that wrote it) and, under `why`, what " +
			"is wrong with it; an end the executor log refused before it was written " +
			"is an `executor_turn_end_refused` line instead. It is a defect of the " +
			"build that wrote it: report it with those lines.",
	},
	{
		// A record this build's translator fails on, counted on the node that met
		// it. Every feed consumer sets `MaxDeliver: -1` (a spent delivery budget
		// would drop a wake silently), so the feed bounds the record: handed back
		// with a backoff from two to thirty seconds, then at an hour old kept as
		// a dead letter (`feed_dead_lettered`, internal/changefeed's
		// DeadLetterAge). This names the build that cannot read it while a peer
		// that can still has the chance.
		kind:  KindFeedUnreadable,
		title: "A server cannot read some changes",
		person: "A server cannot read some change records, " +
			"so the agents they should wake are woken late or not at all. " +
			"Upgrade that server.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d change record(s) could not be translated in the "+
				"last day", r.FeedUnreadable), r.FeedUnreadable > 0
		},
		remedy: "A record no build on this node can read. It is handed back for a " +
			"node that can, with a backoff, and dead-lettered once it is an hour old " +
			"(`feed_dead_lettered`): its wake waits until then and is lost if nothing " +
			"ever reads it. Upgrade the node past it; each attempt's " +
			"`changefeed_untranslatable` log line names the record and the error.",
	},
	{
		// A wake no node could derive, kept rather than lost: a record its feed
		// handed back for an hour (a roll that outlasted it, a key no node holds,
		// an untranslatable record), kept in CREWLET_DLQ, sealed, until a node
		// able to read it replays it, an operator discards it, or retention lets
		// it go. Raised from the first entry, per log (each feed has its own
		// subject); the expiring count is taken every beat.
		kind:   KindFeedDeadLettered,
		partly: []Source{SourceDeadLetters}, // One feed's that were read are told whatever the others' are.
		title:  "Some agents were never woken",
		person: "Some changes no server could read have not woken their agents, and will expire unread. " +
			"Upgrade a server or restore the missing encryption key.",
		perLog: true,
		fires: func(r Reading) (string, bool) {
			if len(r.FeedDeadLetters) == 0 {
				return "", false
			}
			return feedDeadLetterDetail(r.FeedDeadLetters), true
		},
		remedy: "Each entry is a wake nobody has had; `crewlet feeds dead-letters` " +
			"lists them by id, each with its record and why no node read it. Bring a " +
			"node that can read the records up — the build they need, or the key: a node " +
			"without it names in its warning `fleet_key_shut` what its `secrets.keys` " +
			"needs — and the first node " +
			"whose feed starts able to read an entry derives its wake, once, and drops " +
			"the entry. A record no build reads needs a build that fixes it. An entry no " +
			"node will ever read, such as one under a key that the fleet lost, " +
			"is given up with `crewlet feeds discard <id> -confirm <id>`, its wake lost for good " +
			"(`crewlet.tracker.feed.dead_letter_discarded`). An entry nothing replays " +
			"or discards expires after `stream.event_retention_hours` and its wake is " +
			"lost (`crewlet.tracker.feed.dead_letter_expired`). Each record's " +
			"`changefeed_record_dead_lettered` log line names the record and why, " +
			"logged by the data node that counted it: whichever node took the " +
			"record's dead-letter claim, whichever of its keeps stored the entry.",
	},
	{
		// A wake the inbound group never handled, kept rather than lost: a newer
		// record's wake the older nodes of a roll passed round until its 25
		// deliveries were spent, or one a node that shed or stopped handed back,
		// kept until a node that reads it replays it (internal/notify) or
		// retention lets it go. Raised from the first entry, node-wide (one group
		// for the fleet). A running node of the reading build delivers within a
		// beat or two; otherwise it waits for one to start, which a roll paused
		// for good never brings.
		kind:   KindInboundDeadLettered,
		partly: []Source{SourceDeadLetters}, // As above.
		title:  "Messages to agents wait for an upgrade",
		person: "Some messages from connected apps wait for a server on the newer version, " +
			"and are lost if none delivers them. " +
			"Finish the upgrade.",
		fires: func(r Reading) (string, bool) {
			if len(r.InboundDeadLetters) == 0 {
				return "", false
			}
			return deadLetterDetail(r.InboundDeadLetters, func(held, soon int) string {
				return fmt.Sprintf("the notification service's inbound group holds %d "+
					"delivery(ies) no node handled, wakes waiting for a node that reads "+
					"them, %d of them expiring within a day", held, soon)
			}), true
		},
		remedy: "Each entry is a wake nobody has had, which every node that reads it " +
			"delivers, once, dropping the entry — one already running within a few " +
			"seconds of the keep. An entry that stays is one no running node reads: " +
			"finish the roll, or start a node of the newer build if the roll is " +
			"paused, and it is delivered. Each replay that handles entries logs " +
			"`inbound_dead_letters_replayed`, and a line for each, named for what " +
			"became of it; one kept for a reason that may clear is tried again within " +
			"a minute. An entry no node delivers expires after " +
			"`stream.event_retention_hours` and its wake is lost " +
			"(`crewlet.notify.inbound.dead_letter_expired`). Each was logged as " +
			"`dead_lettered` when its budget was spent, naming the return that spent it.",
	},
	{
		// A node with no consumer at all, beside `feed_unreadable`'s stuck one.
		// At the stall grace (ADR-0015), to which the feed's schedule is held
		// ([FeedReopenCeiling]), so a feed down past it has a broker or consumer
		// still refusing.
		kind:        KindFeedStopped,
		environment: true,
		title:       "A server stopped following changes",
		person: "A server's change feed stopped, so agents may be woken late, though nothing is lost. " +
			"Check the message broker.",
		fires: func(r Reading) (string, bool) {
			var parts []string
			for _, f := range r.FeedsDown {
				if f.For > StallGrace {
					parts = append(parts, feedOutageDetail(f))
				}
			}
			return strings.Join(parts, "; "), len(parts) > 0
		},
		remedy: "Nothing is lost: the feed opens its group again on its own, at " +
			"most every " + spoken(FeedReopenCeiling) + ", and is handed every " +
			"record the group has not acknowledged, so the wakes it owes are late " +
			"rather than dropped, and any other data node consuming the group " +
			"delivers them meanwhile. Read the cause. A timeout, a missed heartbeat or no " +
			"responders is the broker, and the alarm clears at the first attempt " +
			"after the broker answers again: check the broker, or the members of " +
			"an external cluster. A refusal that names the consumer or the stream " +
			"is the broker answering and saying no, and each attempt's " +
			"`changefeed_open_failed` line carries it.",
	},
	{
		kind:        KindVolumeLow,
		environment: true,
		local:       true,
		title:       "A disk is low on space",
		person: "A disk holding company data may be too full for backups and restores, " +
			"which then fail partway. " +
			"Add space to that disk.",
		fires: volumeLow(VolumeHeadroomFactor),
		stays: volumeLow(VolumeClearFactor),
		remedy: "Add space to the volume the alarm names. Where it could not be " +
			"measured, fix what stops it being read. A backup, a vacuum and a peer's " +
			"join all need the room, and each fails partway through without it; a " +
			"backup's or a snapshot's copy also needs room there for the write-ahead " +
			"log it holds back while it runs, which the alarm counts. The alarm " +
			"clears once the volume has room for the copy and a quarter of the " +
			"store besides, which its detail states in bytes.",
	},
	{
		kind:        KindWALLarge,
		partly:      []Source{SourceStoreFile},
		environment: true,
		local:       true,
		title:       "A database file has grown large",
		person: "A database file has grown large because a backup or reader holds it open, " +
			"and could fill the disk. " +
			"Make room on the disk.",
		fires: func(r Reading) (string, bool) {
			detail := fmt.Sprintf("the write-ahead log is %s", BytesSaid(r.WALBytes))
			if r.WALFile != "" {
				detail = fmt.Sprintf("the write-ahead log beside %s is %s", r.WALFile,
					BytesSaid(r.WALBytes))
			}
			if r.WALCopy != "" {
				detail += fmt.Sprintf(", held there for %s by a copy to %s, which "+
					"folds it back in when it ends", spoken(r.WALCopyFor), r.WALCopy)
			}
			return detail, r.WALBytes > WALAlarmBytes
		},
		remedy: "A checkpoint is not happening past what something still reads. When " +
			"the alarm names a copy — a backup's or a donor snapshot's — the copy holds " +
			"the log back for its whole run, so it grows by what the node writes " +
			"meanwhile, and the first checkpoint after the copy ends folds it back in " +
			"and clears the alarm: make room for it, or take the copy at a quieter hour. " +
			"When it names none, a reader is holding a snapshot open, and the log has " +
			"no other symptom until the volume fills.",
	},
	{
		kind:        KindPoolStarved,
		environment: true,
		local:       true,
		title:       "A server's database is overloaded",
		person: "Requests on a server wait for a database connection, so everything there is slower. " +
			"Allow more connections, or find what holds them.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("a database connection takes past %s at p95 to acquire: up to %s",
				spoken(PoolWaitAlarm), spoken(r.PoolWaitP95)), r.PoolWaitP95 > PoolWaitAlarm
		},
		remedy: "Raise `store.max_open_conns`, or find the caller holding one. " +
			"Every read on this node is queuing before it starts.",
	},
	{
		// Says a sizing input has stopped being true: the ceiling, trim cadence
		// and joining transfer were derived from a read rate, and at twice it
		// they describe a different company. Per log, each sized for its own
		// census ([Alarm.Domains]).
		kind:  KindCensusDrift,
		title: "A data log is busier than planned",
		person: "A data log handles more than twice the reads it was sized for, " +
			"so its size limit may be too small. " +
			"Resize that log.",
		perLog:   true,
		ofStream: true,
		fires: func(r Reading) (string, bool) {
			// A declared zero fires on the first barrier: such a log was sized
			// with no barrier bytes, so any is a reader nobody counted.
			return fmt.Sprintf("%d linearizable reads a day against the %d this "+
					"log was sized for%s", r.LinearizableReads,
					r.LinearizableReadsExpected, r.ceilingField()),
				float64(r.LinearizableReads) > CensusDriftFactor*float64(r.LinearizableReadsExpected)
		},
		remedy: "Each read past the census is a barrier record on the named log, " +
			"so re-derive that log's own ceiling — the field its line names — " +
			"adding what its barriers take at the real rate to whatever else the " +
			"field is sized from, and the trim's cadence " +
			"(`stream.tracker_retention`). See " +
			"docs/getting-started/configuration.md. A code log's git census is a " +
			"share of the ceiling its stream holds, so it moves with " +
			"`stream.code_log_max_bytes` alone. `crewlet fleet set` changes either, while " +
			"the company works.",
	},
	{
		kind:     KindObjectsMissing,
		explains: []string{"artifacts_serve_content_damaged"},
		title:    "Some files cannot be read",
		person: "Some company files are missing or damaged in file storage, so they cannot be opened. " +
			"Restore them from a backup or upload them again.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d file(s) are missing from the object store, damaged "+
				"in it, or not answered for by it", r.ObjectsMissing), r.ObjectsMissing > 0
		},
		remedy: "The backend lost or changed bytes it had acknowledged, or will not " +
			"serve them: check its own health (the NATS bucket OBJ_crewlet_files on " +
			"the data nodes, or the S3 bucket). On NATS another member may still hold " +
			"those files whole, and they read again once it leads the stream: move the " +
			"lead with `nats stream cluster step-down OBJ_crewlet_files` (see " +
			"docs/concepts/object-store.md). Otherwise restore them from a backup, or " +
			"upload them again (see docs/guides/backup.md). `crewlet objects " +
			"status` names them, and what was found of each.",
	},
	{
		kind:  KindObjectStoreShared,
		title: "Another company uses your file storage",
		person: "Another Crewlet company, or a copy of this one, keeps its files in the same place. " +
			"Give one of them a place of its own.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("another company's collector works in this company's object store, and was last there at %s",
				r.ObjectsBeside.UTC().Format(time.RFC3339)), !r.ObjectsBeside.IsZero()
		},
		remedy: "Meanwhile neither deletes anything there, since a file that one of them doesn't know may be the other's, and " +
			"what nothing uses any more is kept. Find out which company it is: one whose `store.objects.s3` names the same " +
			"bucket and prefix, or one that was started from a copy of this one's disks. Have one of the two keep its files in a " +
			"bucket or a prefix of its own, with `crewlet fleet set`, which moves them there while it works. Delete nothing from " +
			"the old place by hand: thirty days after that one was last there, the other removes what it left (see " +
			"docs/concepts/object-store.md).",
	},
	{
		kind:  KindFilesLeftBehind,
		title: "Old copies of moved files can't be deleted",
		person: "Your files were moved, but their old copies still take up space on your servers. " +
			"Clear what keeps them from being deleted.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("what the company's files left in the broker's own bucket (%s) is still there, %s past its time: %s",
				BytesSaid(r.FilesLeftBytes), spoken(r.FilesLeftFor), r.FilesLeftWaits), r.FilesLeftFor >= FilesLeftAlarmAfter
		},
		remedy: "No file waits for it, and Crewlet deletes it by itself within an hour of nothing keeping it there. Where " +
			"the alarm names what isn't the company's, take that out of the bucket, such as with `nats object rm " +
			"crewlet_files <name>`. Where only a newer build can read what is there, upgrade the servers. `crewlet fleet " +
			"settings` shows how much is left and what keeps it. See docs/concepts/object-store.md, Moving the files to a " +
			"bucket.",
	},
	{
		kind:  KindObjectsBucketNearCeiling,
		title: "File storage is almost full",
		person: "Uploads will be refused once file storage is full. " +
			"Raise its size, or move the files to a larger store.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("the nats object bucket holds %s of its %s reservation",
					BytesSaid(r.ObjectsBucketBytes), BytesSaid(r.ObjectsBucketMaxBytes)),
				r.ObjectsBucketMaxBytes > 0 && float64(r.ObjectsBucketMaxBytes-r.ObjectsBucketBytes) <
					ObjectsHeadroomAlarmFraction*float64(r.ObjectsBucketMaxBytes)
		},
		// The setting comes first, as the full bucket's own refusal says
		// (natsobj.FullRemedy).
		remedy: "Once the bucket is full every upload is refused. Give it more room with " +
			"`crewlet fleet set store.objects.nats_max_bytes=<size>`, while the company works: " +
			"`-check` says beforehand whether the broker has it. Or move the files to an S3-compatible bucket, likewise with " +
			"`crewlet fleet set store.objects.backend=s3 …` (see docs/concepts/object-store.md), or let the collector " +
			"remove the files nothing names any more (Settings, File storage, shows what it holds).",
	},
	{
		kind:  KindEmailSpaceNearLimit,
		title: "Space for emails is almost full",
		person: "Once it is full, whoever writes to an agent has to try again later. " +
			"Give file storage more room.",
		fires: func(r Reading) (string, bool) {
			detail, full := "", false
			for i, s := range r.EmailSpace {
				of := "the files of agents' emails take %s of the %s they may"
				if i > 0 {
					of = ", those of " + s.Whose + " %s of %s"
				}
				detail += fmt.Sprintf(of, BytesSaid(s.Bytes), BytesSaid(s.MaxBytes))
				full = full || s.MaxBytes > 0 && float64(s.Bytes) >= EmailSpaceAlarmFraction*float64(s.MaxBytes)
			}
			detail += "; the largest takes " + BytesSaid(r.EmailSpaceLargestBytes)
			if r.EmailSpaceLargestOf != "" {
				detail += " and is an email of " + r.EmailSpaceLargestOf
			}
			return detail, full
		},
		remedy: "Once the room is full every new email is answered with \"try again later\", and an agent " +
			"cannot save an answer. Where outsiders have used up their part of it, or writers no agent has " +
			"answered yet theirs, that is so for them alone. The room is a fifth of the file " +
			"store. Give that more with `crewlet fleet set store.objects.nats_max_bytes=<size>`, while the " +
			"company works, or have whatever runs the engine raise the company's `max_storage_bytes` " +
			"where that is less. On an S3-compatible " +
			"bucket without that limit the room is 10 GiB, and a limit sets it (see docs/concepts/email.md). " +
			"Nothing is deleted to make room: an email goes a year after it came, and one that reached " +
			"nobody after 37 days. `crewlet email list -largest` shows which emails take the most, and " +
			"`crewlet email erase` gives room back at once.",
	},
	{
		// NOT WHERE THE LOCK IS OPEN: that shuts the door too, and says more.
		kind:  KindEmailNotTaken,
		title: "Emails to your agents don't arrive",
		person: "People who write to your agents get no answer for now, because their emails don't arrive. " +
			"Do what the details say.",
		fires: func(r Reading) (string, bool) {
			if r.EmailShutFor > EmailNotTakenAlarm {
				return fmt.Sprintf("emails to the agents have not come in for %s, though email is on. %s",
					spoken(r.EmailShutFor), r.EmailShutWhy), r.EmailLockOpen == ""
			}
			return fmt.Sprintf("this mail server has turned %d connection(s) away for %s, since nobody can tell whose they are. %s",
				r.EmailHidden, spoken(r.EmailHiddenFor), r.EmailHiddenWhy), r.EmailHiddenFor > EmailNotTakenAlarm
		},
		remedy: "An email that your servers didn't take isn't lost yet: other mail servers keep it and come again, for a " +
			"day or more, before they tell its writer that it didn't arrive. Where the mail server's name leads to a " +
			"server that isn't yours, that one decides what becomes of it. `crewlet email status` says what each " +
			"test of each server found and what to do about it. Where it is hidden who connects nobody can tell who " +
			"sent an email, so none is taken: have the load balancer or the router hand connections on with " +
			"the address they came from. One that can't do that has to say it in the PROXY protocol, and " +
			"its address has to stand in the server's `mail.trusted_proxies`: turn on whichever of the two " +
			"is missing (see docs/concepts/email.md).",
	},
	{
		// What got past is the kernel's fault or somebody's who changed this machine, and
		// the trial goes on asking whether it still does.
		kind:  KindEmailLockOpen,
		halts: true,
		title: "Emails can't be opened safely on a server",
		person: "A server can't lock in the program that opens emails, so it takes none. " +
			"Upgrade its Linux, or let another server take them.",
		fires: func(r Reading) (string, bool) {
			return "this server takes and opens no email, since a process that does so got past its lock: " + r.EmailLockOpen,
				r.EmailLockOpen != ""
		},
		remedy: "Each email is opened in a process that can reach no file, no other program and nobody on the " +
			"network, and each such process tries first whether that is so. Here one got through, before it " +
			"had an email. Upgrade this server's Linux, or take the role `mail` from it and give it to " +
			"another one. It tries again every minute, and takes email again once the lock holds. The walls " +
			"are Linux's own (Landlock and seccomp), so something that this machine's kernel or its provider " +
			"changed is the first place to look (see docs/concepts/email.md).",
	},
	{
		kind:  KindEmailNotSent,
		title: "Agents' emails are held up",
		person: "Emails to and from your agents are waiting, so people get no answer. " +
			"Clear what the details name as being in the way.",
		fires: func(r Reading) (string, bool) {
			if r.EmailHeldBack != "" {
				return "this mail server sends none of the agents' emails. " + r.EmailHeldBack, true
			}
			step, why := "to be sent", r.EmailLateWhy
			switch r.EmailLateStep {
			case "agents":
				step = "to be handed to their agents"
			case "checks":
				step = "for the check that lets them leave"
			}
			if why == "" {
				why = "None of them failed here, so there is more to do than this server gets done."
			}
			return fmt.Sprintf("%d email(s) of the company wait %s, the first of them for %s. %s",
				r.EmailLateCount, step, spoken(r.EmailLateFor), why), r.EmailLateFor > EmailLateAlarm
		},
		remedy: "Nothing is lost meanwhile: what waits goes on by itself once what is named is mended. An " +
			"answer that a check has let leave is kept however long that takes, and after more than a day " +
			"it is checked once more before it goes. Whoever has none a day after they wrote, or one that " +
			"nobody can read, gets a fixed sentence. A server whose address or DNS " +
			"entries don't fit sends nothing. Nor does one that no DNS server answers, unless it sends " +
			"through a relay. The company's other mail servers go on: `crewlet email status` says what each " +
			"test found and what to do. A checking model that can't be asked holds up every email that an " +
			"agent wrote: `crewlet llm doctor` tries it, and `email.checks.model` names another one. For " +
			"anything else the log has `email_worker_failing` (see docs/concepts/email.md).",
	},
	{
		// ONE IS ENOUGH: nobody at a system reads a refusal, so whoever runs the company is the
		// only one who can hear that its email did not get through.
		kind:  KindEmailSystemStopped,
		title: "An email of a listed system was stopped",
		person: "It looked like an attack or broke a rule, so its agent never saw it. " +
			"Read it, and do its job if it is real.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d email(s) of systems or sites that the company listed were stopped in the last "+
				"%s, the newest of %q", r.EmailSystemsStopped, spoken(EmailSystemStoppedWindow),
				r.EmailSystemStopped), r.EmailSystemsStopped > 0
		},
		remedy: "`crewlet email list -state held` shows the email with the reason, and `crewlet email show` opens " +
			"it, with its files. A stopped one starts no job, and whoever sent it was told that it had " +
			"arrived, so it doesn't come again. If it is real, do the job yourself, and where a rule stopped " +
			"it have the next ones sent so that they keep it. One of a system's own may carry words of a " +
			"stranger, as a ticket does, and give an order in them: then nothing has to change. If a system " +
			"never sent it, somebody knows its address: another `name` in `email.systems` gives the system " +
			"another one, which you enter there. A site's address changes with nothing, so take the site out " +
			"of `email.signups` then. The alarm ends by itself a day after the email came (see " +
			"docs/concepts/email.md).",
	},
	{
		// A day old, either bound at four fifths (a seat's own is what one seat
		// whose memory is not applied meets, the company's what many do), or a
		// record nobody reads, which no drain ends.
		kind:     KindHarnessMemoryHeldUp,
		from:     []Source{SourceHarness},
		unread:   func(r Reading) bool { return r.HarnessMemoryUnasked },
		explains: []string{"harness_memory_unread"},
		title:    "Saved agent memory is waiting",
		person: "Memory your agents saved has not been stored yet, and some may be lost. Check that every " +
			"server runs the same version.",
		fires: func(r Reading) (string, bool) {
			if r.HarnessMemoryUnread > 0 {
				return fmt.Sprintf("%d record(s) of harness memory waiting to be applied cannot be read, the "+
					"first of seat %s", r.HarnessMemoryUnread, r.HarnessMemoryUnreadSeat), true
			}
			missing := ""
			if r.HarnessMemoryMissingKey != "" {
				missing = fmt.Sprintf(". Some of it is sealed under key %q, which no node says it holds",
					r.HarnessMemoryMissingKey)
			}
			return fmt.Sprintf("%d job(s)' harness memory waits to be applied, the oldest for %s: %s of the "+
					"company's %s, and seat %s uses %.0f%% of its own bound%s",
					r.HarnessMemoryWaits, spoken(r.HarnessMemoryOldest), BytesSaid(r.HarnessMemoryBytes),
					BytesSaid(r.HarnessMemoryMaxBytes), r.HarnessMemorySeat, 100*r.HarnessMemorySeatUsed, missing),
				r.HarnessMemoryOldest >= HarnessMemoryAlarmAge ||
					r.HarnessMemorySeatUsed >= HarnessMemoryAlarmFraction || r.HarnessMemoryMaxBytes > 0 &&
					float64(r.HarnessMemoryBytes) >= HarnessMemoryAlarmFraction*float64(r.HarnessMemoryMaxBytes)
		},
		remedy: "The `harness_memory_still_waits` and `harness_memory_passed_over` lines name each seat and " +
			"why. An upgrade left unfinished: finish it, since nothing is applied while a node reads " +
			"records older than these. A key it is sealed under that no node holds, which this alarm " +
			"names: the nodes' warning `fleet_key_shut` says what their `secrets.keys` need. An executor log that refuses " +
			"writes has an alarm of its own. What waits is applied within a quarter of an hour once it can " +
			"be. Until then what its seat learns next waits behind it, except behind what is over a day old " +
			"and no live node was found able to open for an hour: past the seat's or the company's bound a " +
			"newer run's memory is refused and named on that run. What still waits after 29 days is dropped, and so is, where a " +
			"newer run's memory needs its room, what no live node can open. The seat's Memory page names " +
			"its files, or only counts them where no node could open it. A record that cannot be read is " +
			"removed by itself a day after it was taken, and until then no unused file is deleted from the " +
			"object store. " +
			"With no data node running nothing raises this alarm, since a data node's reading does.",
	},
	{
		// One alarm for every burning objective, the detail naming each: a burn
		// is one cause (this node failing what it promised) whichever objective
		// shows it first.
		kind:  KindObjectiveBurn,
		local: true,
		title: "Service quality is slipping",
		person: "A service target is failing fast enough to use up its monthly error allowance early. " +
			"Find what is failing now.",
		fires: func(r Reading) (string, bool) {
			if len(r.ObjectiveBurns) == 0 {
				return "", false
			}
			parts := make([]string, 0, len(r.ObjectiveBurns))
			for _, b := range r.ObjectiveBurns {
				parts = append(parts, fmt.Sprintf("%s is spending its error budget %.1f "+
					"times as fast as its objective allows over the last %s and %.1f "+
					"times over the last %s (the %s pair fires at %g)", b.Objective,
					b.LongRate, spoken(b.Window.Long), b.ShortRate, spoken(b.Window.Short),
					b.Window.Pace, b.Window.Factor))
			}
			return strings.Join(parts, "; "), true
		},
		remedy: "Find the failing events where the objective is measured " +
			"(docs/reference/service-objectives.md names each one's source and its own " +
			"instrument), starting from `crewlet.objectives.events` by `objective` and " +
			"`outcome`. A fast burn spends a fiftieth of the month's error budget every " +
			"hour and needs attention now; a slow burn spends a twentieth every six hours. " +
			"The alarm clears within minutes of the fault ending, once the short window " +
			"is healthy again.",
	},
	{
		// The threshold is the assumption itself (ADR-0015), handed in with the
		// measure: objstore.AssumedClockSkew is what every rule its doc lists was
		// sized against. At the bound is still inside it.
		//
		// Two clocks, each named: this node's and the register-leading broker
		// member's, each against the fleet's (the median of the data nodes'), and
		// the detail says which stands past the bound, as that machine's clock is
		// the one to fix; measured against the member alone, a node read the
		// member's drift as its own.
		kind:        KindClockSkew,
		from:        []Source{SourceFleetClock},
		environment: true,
		local:       true,
		title:       "A server clock is wrong",
		person: "A server's clock is far off the others', so cleanup may delete files in use " +
			"and timed decisions go wrong. Turn on time sync there.",
		fires: func(r Reading) (string, bool) {
			if r.ClockSkewBound <= 0 {
				return "", false
			}
			// Two clauses, not a list: each has its own verb and the second reads
			// the first's fleet as "it", joined by ", and"; words.And would run
			// them together without the comma.
			fleet := fleetClock(r.ClockSkewNodes, r.ClockSkewApart)
			var off string
			if magnitude(r.ClockSkew) > r.ClockSkewBound {
				off = fmt.Sprintf("this node's clock runs %s %s %s",
					spoken(r.ClockSkew), clockSide(r.ClockSkew), fleet)
				fleet = "it"
			}
			if magnitude(r.BrokerClockSkew) > r.ClockSkewBound {
				broker := fmt.Sprintf("the clock of the broker member leading the "+
					"position register runs %s %s %s", spoken(r.BrokerClockSkew),
					clockSide(r.BrokerClockSkew), fleet)
				if off == "" {
					off = broker
				} else {
					off = fmt.Sprintf("%s, and %s", off, broker)
				}
			}
			if off == "" {
				return "", false
			}
			return fmt.Sprintf("%s, past the %s every rule that judges one machine's "+
				"instant by another machine's clock assumes", off,
				spoken(r.ClockSkewBound)), true
		},
		remedy: "Run an NTP client (chrony, systemd-timesyncd) on the machine whose clock " +
			"the alarm names. Where it names this node's clock, that is this node. Where it " +
			"names the clock of the broker member leading the position register, every data " +
			"node raises it alike and the clock to fix is that member's alone: on an embedded " +
			"broker one of the data nodes — the one also raising this alarm about its own " +
			"clock — and on an external NATS cluster the server leading the register's " +
			"stream, which `nats stream info KV_crewlet_statelog_positions` names. With two " +
			"data nodes their median is the midpoint, which neither clock outvotes: both are " +
			"named once they stand more than twice the bound apart, and either may be the one " +
			"that moved. Every rule that judges an instant one machine stamped by another " +
			"machine's clock rests on every node and that member keeping within the bound of " +
			"the fleet's clock, and so on any two machines keeping within twice it; " +
			"docs/guides/deployment.md (\"Every machine's clock\") lists each with what a " +
			"clock past the bound does, the object collector deleting an object a write still " +
			"names and Gitlet's code-retention duty sweeping a retired pack a clone is still " +
			"reading among them. The measure is the coordination store's position register, " +
			"read on every heartbeat: each data node's row carries the instant the node stamped on it and the " +
			"instant the broker stored it, so each says how far that node's clock stands from " +
			"the member's, and the median of them is the fleet's clock, off by no more than a " +
			"heartbeat's own work between the two instants. A node without the `data` role writes " +
			"a clock row of its own in the same register every heartbeat and is measured against " +
			"that median, which its row never joins, so it raises this alarm about its own clock " +
			"and leaves the member's to the data nodes. See docs/guides/deployment.md.",
	},
	{
		// Not local: a node without the data role holds no copy.
		kind:        KindStreamCopyShort,
		environment: true,
		title:       "A server's copy of company data is incomplete",
		person: "A server lost part of its copy of the company's shared data. Another has it: " +
			"restart no other server unless a notice asks you to.",
		fires: func(r Reading) (string, bool) {
			lacks := fmt.Sprintf("%s lacks %d that %s holds", r.ShortCopyStream, r.ShortCopyMissing, r.ShortCopyMember)
			if r.ShortCopyMember == "" {
				lacks = r.ShortCopyStream + " lost files while this node was stopped"
			}
			says := fmt.Sprintf("this node's broker holds fewer messages of %d stream(s) than another member's: "+
				"%s, for %s", r.ShortCopies, lacks, spoken(r.ShortCopyFor))
			if len(r.ShortCopyWhole) > 0 {
				says += "; held whole by " + words.And(r.ShortCopyWhole)
			} else if len(r.ShortCopyAlike) > 1 {
				says += "; the copies of " + words.And(r.ShortCopyAlike) + " are alike, and count as whole once none is short any more"
			}
			if r.ShortCopyRefill != "" {
				says += "; " + r.ShortCopyRefill
			}
			if r.ShortCopyHalt != "" {
				// First, since nothing else is as urgent.
				says = "stream " + r.ShortCopyStream + " takes no writes" + r.ShortCopyHalt + "; " + says
			}
			return says, r.ShortCopies > 0
		},
		remedy: "Stop, restart or upgrade no other member until this alarm is gone, with three exceptions: start one " +
			"that is stopped, restart one that raises stream_writes_stopped, once its volume is well, " +
			"and where two members have short copies restart the one that both alarms name. " +
			"Leave alone above all one that holds the stream whole, which the alarm names: a " +
			"whole copy that was away, however briefly, can come back as short as this node's, and nothing is left " +
			"to refill it from. Where such a one has to be restarted, or is stopped, and no other holds the stream " +
			"whole, what only it holds can be lost as soon as it starts. To be able to read it afterwards, " +
			"copy its stream.store_dir before it starts; the copy can't be put back. " +
			"A file of this node's stream store went missing or could not be read, so " +
			"look at the volume under stream.store_dir and at the node's log around its last start. The node " +
			"refills the copy from the stream's leader by itself (stream_copy_set_aside, then " +
			"stream_copy_refilled), once every other member is whole and has been up for two minutes and the volume " +
			"has room for the stream a second time; where the alarm says why it has not, act on that. The old blocks " +
			"stay for three days at least, where `crewlet retention status` on this node says. While it is " +
			"being refilled the stream stops if another member of it does. Until then the node gives up the " +
			"leads it holds on the stream while a fuller copy is up (stream_lead_handed_over); with that member " +
			"down it can lead, and what it lacks then reads as never written. The alarm clears once this copy, " +
			"or the new one, has been compared and holds as much again. See " +
			"docs/guides/deployment.md, A member whose copy is short.",
	},
	{
		// Not local, as the row above. HALTS: the broker refuses the writes until it
		// starts again, whatever becomes of the disk.
		kind:        KindStreamWritesStopped,
		halts:       true,
		environment: true,
		title:       "A server can no longer save company data",
		person: "A server's disk failed it, and it stopped saving some of the company's shared data. " +
			"Check the disk, then restart that server.",
		fires: func(r Reading) (string, bool) { return r.stoppedWritesSaid(), r.StoppedWrites > 0 },
		remedy: "Look at the volume under stream.store_dir: whether it is full, read-only or failing. The node's log " +
			"has the broker's own error, on the broker_writes_stopped line and the lines before it. Once the " +
			"volume is well, restart the node. The broker refuses the writes until then, even with the disk " +
			"repaired. What is written already can still be read, from the stream's leader on another node, or from " +
			"this broker where it keeps the only copy. One that no longer writes its list of streams switches all of " +
			"them off by itself where the others can spare it, and restarting its node is no less urgent: of three " +
			"members the next one that fails stops the fleet. Where it can't, do first what the alarm says keeps it; " +
			"with two such nodes, restart either one first. A refused write gets no answer, so what depends on it ends " +
			"at its deadline and names the wait, not the disk. Where a stream has several copies, restart one " +
			"node at a time and keep the others running: a second copy that stops ends the stream's writes for " +
			"everybody. Until then the node gives up the reading it leads on such a stream to one that still " +
			"writes it (consumer_leads_handed_over), and no other copy is measured by this one. " +
			"Restart it even while another node raises stream_copy_short, a refill under way included, " +
			"which may be waiting for just that; but where that alarm says to restart the node that raises it, " +
			"do that first, and where it says to copy this node's stream.store_dir first, copy it while the " +
			"node runs. Where the alarm says that its own copies are the last whole ones, or may be, start no other " +
			"node before its stream.store_dir is copied: its start can cost what the copies there hold. " +
			"Run `crewlet fleet restart` for this node, " +
			"which is refused and knows how the others stand: it says whether to start another node first, to wait, " +
			"or to copy this node's stream.store_dir and force it. One that goes back to its old " +
			"settings by itself copies nothing: have it keep the new ones before then. " +
			"See docs/guides/deployment.md, A stream that is no longer written.",
	},
	{
		// Judged against the line the node kept at its start and the harnesses
		// of the company it runs now, so an apply placing a heavier harness
		// raises it and one removing it clears it.
		kind:  KindBoxLineShort,
		local: true,
		title: "A server cannot continue its agents' largest conversations",
		person: "An agent's conversation past a size this server's memory holds starts over " +
			"instead of continuing. Give the server more memory.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%s resumes a session at up to %s of memory, past the %s this node has for "+
					"its boxes' runs: a session of more than %s of text starts fresh, and %s more resumes "+
					"every one", r.BoxLineHarness, BytesSaid(r.BoxLineMost), BytesSaid(r.BoxLine),
					BytesSaid(r.BoxLineResumes), BytesSaid(r.BoxLineMost-r.BoxLine)),
				r.BoxLineHarness != "" && r.BoxLineMost > r.BoxLine
		},
		remedy: "A run starts only where the node has the memory it may need, and one whose session would " +
			"hold more than the node has for all its boxes is never started with it: it starts a session " +
			"of its own, counted as `node_memory` on crewlet.executor.session.not_continued. Give the " +
			"node the memory the alarm names, raising node.boxes.max_memory_mib where that sets less than " +
			"it has, and restart it, as the figure is taken at the start; or run that harness's seats in " +
			"kubernetes boxes, which are on machines of their own. See docs/guides/deployment.md, How " +
			"many runs a node takes.",
	},
	{
		kind:  KindBoxRoomHeld,
		local: true,
		title: "Agents wait for room on a server",
		person: "Agents on this server wait to start because other agents' runs fill it. Give it more " +
			"memory or processors, or add another server.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d run(s) wait for room on this node, %s's for %s, past %s%s",
					r.BoxRoomHeld, r.BoxRoomHeldSeat, spoken(r.BoxRoomHeldFor), spoken(BoxRoomHeldAlarm),
					roomLacked(r.BoxRoomLacksMemory, r.BoxRoomLacksCPU)),
				r.BoxRoomHeld > 0 && r.BoxRoomHeldFor > BoxRoomHeldAlarm
		},
		remedy: "Each run in a box on the node's machine holds the memory it may need, and the processors " +
			"its agent's runs use on average, while its job is at work; a finished run holds none, " +
			"whatever its box is kept for. A message whose run has no room waits on its agent's inbox, " +
			"and what else the machine is busy with counts against it. Give the node more memory or " +
			"processors, raising node.boxes where that sets less than it has, and restart it; or add a " +
			"node that runs seats. The wait is crewlet.executor.box_room.wait, and sandbox_turn_waits_for_room " +
			"and sandbox_launch_waits_for_room log what each run needs, what is held and the room there " +
			"is. See docs/concepts/code-sandbox.md, A message waits for room on its node.",
	},
	{
		kind:  KindBoxQuotaHeld,
		local: true,
		title: "Agents wait for room in the Kubernetes quota",
		person: "Agents wait to start because other agents' runs fill the company's Kubernetes quota. " +
			"Raise the quota, or let fewer agents run at once.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d of this node's agents wait for room in the quota of their boxes' namespace, "+
					"%s for %s, past %s%s", r.BoxQuotaHeld, r.BoxQuotaHeldSeat, spoken(r.BoxQuotaHeldFor),
					spoken(BoxRoomHeldAlarm), firstShort(r.BoxQuotaLacks)),
				r.BoxQuotaHeld > 0 && r.BoxQuotaHeldFor > BoxRoomHeldAlarm
		},
		remedy: "The quota of the boxes' namespace holds every box of the company, whichever node made it, from " +
			"the pod's creation until it is deleted. A message whose run's box has no room in it waits on its " +
			"agent's inbox. Raise the quota (boxPods.quota on a company crewlet-operator runs), or lower " +
			"sandbox.max_concurrent_runs on the agents that run the most at once. The wait is " +
			"crewlet.executor.box_room.wait at place quota, and sandbox_turn_waits_for_quota logs what the quota " +
			"is short of. See docs/concepts/code-sandbox.md, A message waits for room in the boxes' quota.",
	},
	{
		kind:  KindRunHoldTurnedAway,
		local: true,
		title: "An agent's run cannot reach its server",
		person: "An agent's run is kept open for unfinished work, but no server takes its reports. " +
			"Check that the agent's server is running.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d run(s) held open have had every report turned away for a whole check interval, "+
					"%s's none taken for %s", r.HoldsTurnedAway, r.HoldsTurnedAwaySeat, spoken(r.HoldsTurnedAwayFor)),
				r.HoldsTurnedAway > 0
		},
		remedy: "The run's box asks the node holding its seat what to do next, and was answered 502 or 503 each time: " +
			"no node holds the seat, the one that does cannot be reached from the node the box calls, or the " +
			"coordination store takes no write. Read the mcp_bridge_no_holder, mcp_bridge_holder_lost and " +
			"run_hold_unanswered lines for the run, which say which, and see that a node holds the seat. After " +
			"three check intervals the run is ended and its turn resumed with what it did. See " +
			"docs/concepts/code-sandbox.md, Who decides when a run ends.",
	},
	{
		kind:  KindSealedBoxWaits,
		local: true,
		title: "An agent's last work cannot be reached",
		person: "An agent's last work cannot be stored or read back, so its messages may wait. " +
			"Check that the file storage answers and every node runs.",
		fires: func(r Reading) (string, bool) {
			var said []string
			if r.SealedBoxWaits > 0 && r.SealedBoxFor > SealedBoxAlarm {
				said = append(said, fmt.Sprintf("%d conversation(s) of this node's agents wait for their box, "+
					"%s's for %s, past %s; what was found last: %s", r.SealedBoxWaits, r.SealedBoxSeat,
					spoken(r.SealedBoxFor), spoken(SealedBoxAlarm), r.SealedBoxWhy))
			}
			if r.SealsPutOff > 0 && r.SealsPutOffFor > SealedBoxAlarm {
				said = append(said, fmt.Sprintf("%d box(es) of this node wait to be sealed to make room, the "+
					"oldest %s's, for %s, past %s; what failed last: %s", r.SealsPutOff, r.SealsPutOffSeat,
					spoken(r.SealsPutOffFor), spoken(SealedBoxAlarm), r.SealsPutOffWhy))
			}
			return strings.Join(said, "; "), len(said) > 0
		},
		remedy: "The box holds what the agent left uncommitted, so its conversation waits for it rather than start " +
			"without, and a box that cannot be sealed stays on the node's disk until less than 5 GiB is free, or " +
			"past a kept_boxes_max_bytes you set, where the oldest are deleted. The detail says what did not answer: " +
			"the object store holding the box (its endpoint, its credentials, the network between), the executor log or the coordination store, a registry a setup " +
			"step downloads from, a node a rolling upgrade has yet to reach, or the node that keeps the box or has yet " +
			"to keep it. A node that went silent is waited for until host_grace_seconds are over, which the detail " +
			"counts down. Where that node runs and doesn't answer, check the network between the two and restart it; where its engine doesn't " +
			"start, its log says why. Stopped (`crewlet fleet stop`), or removed (`crewlet fleet remove`), it is " +
			"waited for no longer and the turn starts in a new box. The node looks again every five " +
			"minutes at most, spending no delivery, and the turn runs once all of it answers. The " +
			"wait ends once the box is almost seven days old. See docs/concepts/code-sandbox.md, A restore that fails " +
			"keeps the sealed box.",
	},
	{
		// AT THE FIRST SIGN-IN WITH NOTHING TO ASK WITH, hours before it ends: every
		// later one is the same.
		kind:  KindIssuerUnconfirmed,
		title: "Single sign-on isn't confirming who is signed in",
		person: "People signed in through single sign-on will lose access, because the sign-in service doesn't " +
			"confirm them. Check that it runs and still knows Crewlet.",
		fires: func(r Reading) (string, bool) {
			var said []string
			unkept := ""
			if r.IssuerUnkept > 0 {
				unkept = fmt.Sprintf("; the coordination store takes no write of %d answer(s) of the issuer's, "+
					"and nobody else is asked about until it does", r.IssuerUnkept)
			}
			if r.IssuerWaiting > 0 {
				said = append(said, fmt.Sprintf("no node has got through the sign-ins for over an hour, and %d "+
					"went unconfirmed as long, so their sessions will be answered 503%s", r.IssuerWaiting, unkept))
				unkept = ""
			}
			if r.IssuerUnanswered > 0 {
				one := fmt.Sprintf("the issuer hasn't confirmed %d of %d sign-in(s) for over an hour",
					r.IssuerUnanswered, r.IssuerSignIns)
				if r.IssuerRefusal != "" {
					one += "; it last refused with " + r.IssuerRefusal
				}
				said = append(said, one+unkept)
			}
			if r.IssuerUnasked > 0 {
				way := "set `api.auth.oidc.offline_access: true` if the issuer gives one only then"
				if r.IssuerOffline {
					way = "`api.auth.oidc.offline_access` is on, so let the issuer give this client one"
				}
				said = append(said, fmt.Sprintf("%d of %d sign-in(s) can't be asked about, since the issuer gave "+
					"no refresh token, it could not be kept or they are another issuer's: %s", r.IssuerUnasked, r.IssuerSignIns, way))
			}
			return strings.Join(said, "; "), len(said) > 0
		},
		remedy: "Each session opened through the issuer ends an hour and `sign_in.issuer_grace_seconds` after its " +
			"last confirmation, and the person signs in again. Read the issuer_check_unanswered lines on this " +
			"node: silence is the issuer or the network to it, and a refusal is this client's registration " +
			"there (`api.auth.oidc.client_id`, the refresh token grant, no client secret). Answers the store " +
			"doesn't take end nobody's session for about a day, then everybody signs in again: read the " +
			"issuer_check_answers_unkept lines. Where no refresh token " +
			"comes, look for api_issuer_check_not_filed lines. Where no node asks, one that writes, serves the " +
			"API with `api.auth.oidc` set and holds sound identity data has to run, and the coordination store has " +
			"to take its writes: look for issuer_check_step_failed and issuer_pass_unread lines. Until then an " +
			"administrator signs in with a password. See docs/concepts/identity-and-access.md, The " +
			"issuer is asked again every hour.",
	},
	{
		kind:  KindAlarmsUnjudged,
		local: true,
		title: "Some alarms can't be judged",
		person: "A server can't read what some alarms are judged by, so a new problem may not be told. " +
			"Follow the steps in its details.",
		fires: func(r Reading) (string, bool) {
			longest, which := r.unjudgedFor()
			return fmt.Sprintf("this node has had no answer for %s: %s", spoken(longest), strings.Join(which, ", ")),
				len(which) > 0
		},
		remedy: "`crewlet retention status` names, under \"not read\", each alarm that is judged by what didn't answer. Meanwhile " +
			"such an alarm stands as it stood, or is judged on what was last said, and a new condition may not be raised. " +
			"Log evictions are read from this node's own copies of the logs: where `log_stopped` or another alarm stands about one " +
			"of them, see to that one first, and this one clears once the copy reads again. The code checks, the code refs, the " +
			"agents' spend and the store's files are this node's own databases and disk, and its log says why each couldn't be read. " +
			"Everything else is read from the broker: look at its health and at how long its answers take. " +
			"It clears with the first heartbeat that reads them.",
	},
	{
		// Either kind: a cut figure counts against the cap short too.
		kind:   KindSpendUnread,
		from:   []Source{SourceSpend},
		local:  true,
		title:  "Some agent spend could not be read",
		person: types.SpendUnreadWords + " Check spend.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d launch(es) in the last %s spent tokens Crewlet could not read whole, "+
					"counted short against their seats' caps: %d unknown, %d cut (the newest: %s's%s, %s ago%s)",
					r.SpendUnread, spoken(SpendUnreadWindow), r.SpendUnreadUnknown,
					r.SpendUnread-r.SpendUnreadUnknown, r.SpendUnreadSeat, prefixed(" on ", r.SpendUnreadHarness),
					spoken(r.SpendUnreadAgo), prefixed(": ", r.SpendUnreadWhy)),
				r.SpendUnread > 0
		},
		remedy: "Each such launch's record says why in spend_gap_why, and the node logged it as " +
			"sandbox_spend_gap. Read the run's transcript and its harness's own usage to see " +
			"what it spent, and raise the seat's cap or pause it if it ran past. Two causes are usual. " +
			"\"" + string(types.SpendWhyRequestLost) + "\" is a model request whose connection dropped or timed out, " +
			"which the vendor may have billed: on many runs, look at the box's network and the vendor's status. " +
			"Otherwise it is a harness release this build does not read, its usage or its lost requests (\"" +
			string(types.SpendWhyLostUnread) + "\"): the alarm names the release the newest ran on. " +
			"Run a release this build reads, or take the Crewlet build that measured that one. " +
			"\"" + string(types.SpendWhyJobKilled) + "\" is a run the engine had to kill with its script, so even the " +
			"requests it finished may be uncounted: its node logged the kill as sandbox_job_killed. " +
			"An unknown launch (spend_gap unknown) counted nothing against the cap; a " +
			"cut one counted what was read, a lower bound, and draws as \"at least\" its figure. Both " +
			"are counted on crewlet.executor.spend.gaps by kind. A launch whose finished requests were " +
			"read, short only because a person or a limit stopped it or a message reached it as the model answered, " +
			"raises nothing here. The alarm clears " + spoken(SpendUnreadWindow) +
			" after the newest such launch. See docs/guides/budgets-and-spend.md, Spend Crewlet could " +
			"not read.",
	},
	{
		// Past the budget, not at it: the readings fit to the budget, so at it
		// the node holds what it sized.
		kind:  KindReadingCountsOver,
		local: true,
		title: "Counting capped runs outgrows a server's memory",
		person: "Counting the steps of agents with large turn caps holds more memory than this " +
			"server set aside. Give it more, or lower the caps.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("the counts of %d capped run(s) hold %s, past the %s budget of this node's "+
					"readings of its runs", r.ReadingCounts, BytesSaid(r.ReadingCountsHeld),
					BytesSaid(r.ReadingBudget)),
				r.ReadingBudget > 0 && r.ReadingCountsHeld > r.ReadingBudget
		},
		remedy: "A capped run's count is never let go while it runs: past the budget, the node " +
			"lets go of its runs' readings and keeps each capped run's count alone, which is charged about " +
			"76 bytes a step it counted on a base of about 68 KB, bounded by the run's cap. Give the node " +
			"more memory (the readings' budget is sized with its memory lines) and restart it, or lower " +
			"the turn caps of the seats it runs (role.sandbox.max_turns, " +
			"providers.sandbox.default_max_turns). Each crossing is counted on " +
			"crewlet.executor.readings.counts_over_budget and logged as " +
			"sandbox_reading_counts_over_budget. See docs/concepts/code-sandbox.md, What ends a run.",
	},
	{
		// Local: the node that brings the settings about is the only one that knows, whatever its roles are.
		kind:  KindFleetSettingWaits,
		local: true,
		title: "A setting isn't in force on all servers",
		person: "A setting that all servers share isn't in force everywhere yet, usually because a server is " +
			"away or full. The company works on.",
		fires: func(r Reading) (string, bool) {
			var said []string
			for _, s := range r.FleetSettingsWaiting {
				if s.For >= FleetSettingAlarmAfter {
					text := fmt.Sprintf("%d of %d streams have the %s that %s asks for, and no more of them for %s", s.Done, s.Streams,
						s.Want, s.Path, spoken(s.For))
					switch {
					case s.Files:
						text = fmt.Sprintf("the company's files are to be in %s, and for %s they haven't come any nearer", s.Want, spoken(s.For))
					case s.Streams == 1:
						text = fmt.Sprintf("%s asks for %s, and for %s its stream hasn't come to it", s.Path, s.Want, spoken(s.For))
					}
					said = append(said, text+prefixed(": ", s.Waits))
				}
			}
			return strings.Join(said, "; "), len(said) > 0
		},
		remedy: "Crewlet goes on trying by itself, and the streams work with what they have. Where the alarm names " +
			"a server that is away, start it, or take it out of the fleet for good. Where it names one that has too " +
			"little room, give the volume under that server's stream.store_dir more, or raise its " +
			"stream.store_max_bytes. Where the broker has fewer servers than each stream is to have copies, add one, " +
			"or have as many copies as there are servers, such as `crewlet fleet set stream.replicas=2`. Where it is the " +
			"company's files that wait, a server that can't use their store says why, and nothing goes there before " +
			"all of them can; a file that no store gives back whole is to be restored, uploaded again or deleted. To " +
			"take a change back, set what was there before. `crewlet fleet settings` shows how far each setting " +
			"has come. See docs/guides/node-settings.md, Settings of the whole fleet.",
	},
	{
		kind:  KindFleetKeyWaits,
		title: "An encryption key can't be renewed",
		person: "Crewlet can't renew its encryption keys, since a server lacks a key or doesn't answer. " +
			"Check the servers that the alarm names.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("the renewal of the fleet's own keys has waited for %s: %s", spoken(r.KeyWaitsFor), r.KeyWaits),
				r.KeyWaitsFor >= FleetKeyAlarmAfter
		},
		remedy: "Nothing is lost meanwhile: everything goes on under the key in use. A node that needs a key has none of that " +
			"name in its `secrets.keys`, or another one than the other nodes have under that name: give it theirs, and restart it. " +
			"One that hasn't said that it has the new key doesn't get through to the fleet's store: its own log says why, and " +
			"it is no longer waited for once it is stopped. The renewal goes on by itself then. See " +
			"docs/concepts/secret-store.md, Renewing the fleet's own keys.",
	},
	{
		// Local: it is the node's own file. KNOWN: one command ends it, and only a person can say that it is to.
		kind:  KindFleetSettingNotSet,
		local: true,
		known: true,
		title: "A server's file sets what all servers share",
		person: "A server's settings file asks for something that all servers share, so it does nothing. Set it " +
			"for all of them, or take it out.",
		fires: func(r Reading) (string, bool) {
			said := make([]string, len(r.FleetSettingsNotSet))
			for i, s := range r.FleetSettingsNotSet {
				have, whom := fmt.Sprintf("%d of the fleet's %d streams have", s.With, s.Streams), "all of them"
				if s.Streams == 1 {
					have, whom = "its stream has", "the whole fleet"
				}
				said[i] = fmt.Sprintf("this node's settings file asks for %s with %s, and %s %s: `crewlet fleet set %s` sets it "+
					"for %s", s.File, s.Path, have, s.Has, s.Set, whom)
				if s.Files {
					said[i] = fmt.Sprintf("this node's settings file names %s for the company's files, and they are in %s: `crewlet fleet "+
						"set %s` moves them there", s.File, s.Has, s.Set)
				}
			}
			return strings.Join(said, "; "), len(said) > 0
		},
		remedy: "What a node's file gives here is what a stream is made with, and counts for none that is there. " +
			"Run the command that the alarm names, and the fleet brings every stream to it while the company " +
			"works; or take the setting out of the file, where the streams are to stay as they are. Where it is " +
			"the store of the company's files, keep its two credentials under the names in the command first, or " +
			"under others that you name there (`crewlet secrets set`). See docs/guides/node-settings.md, Settings of " +
			"the whole fleet.",
	},
	{
		// The threshold is the node's own budget, measured: the number that
		// decides whether a bitmap is written (one past what is left is killed by
		// the kernel every duty cycle). Silent at the budget, where a bitmap is
		// written.
		kind:  KindCodeMaintenanceRefused,
		title: "Repositories are served more slowly",
		person: "A server lacks the memory to index some repositories, " +
			"so clones are slower but still correct. " +
			"Give that server more memory.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d repository(ies) on this node are served without a bitmap: "+
					"the largest's needs about %s, and the node can give its background "+
					"work %s", r.CodeMaintenanceRefused,
					BytesSaid(r.CodeMaintenanceLargest), BytesSaid(r.CodeMaintenanceBudget)),
				r.CodeMaintenanceLargest > r.CodeMaintenanceBudget
		},
		remedy: "Each repository is still served and still indexed: the cache " +
			"writes its multi-pack-index without the bitmap, so lookups stay " +
			"fast, but a clone counts objects by walking the history rather " +
			"than reading the bitmap: slower, never wrong. A bitmap is charged " +
			"at 600 bytes an object of the repository, and 240 more for room " +
			"beside it for a clone of the repository; each " +
			"`code_cache_maintenance_refused` line names a repository, the step " +
			"refused and its charge (a step `index` or `graph` refused as well " +
			"is a repository served from its packs' own indexes; a step " +
			"`publish` is a repository this node maintains whose next published " +
			"layer it cannot write, at 600 bytes an object of the repository, " +
			"which falls to this node because no Gitlet node advertises a budget " +
			"that holds it — give one Gitlet node that memory, and it becomes the " +
			"repository's maintainer: docs/guides/deployment.md, Sizing Gitlet " +
			"nodes). The budget is " +
			"the node's memory (its cgroup's limit where one is set, read again " +
			"every ten seconds) less what it keeps for its git lanes, the " +
			"store, the broker and the engine, on the `code_cache_opened` line. " +
			"Give the node more memory; a container resized in place is held to " +
			"its new limit within ten seconds, without a restart. Or, where " +
			"gitlet.max_transfers is set, give it fewer transfers. What the node " +
			"keeps is fixed when it boots: first the Go runtime's share for the " +
			"executor's pools it runs, its object store's buffers and the answers " +
			"in flight, the store's page cache and its read lane, and on a node " +
			"whose boxes run harnesses on its host the line it keeps for them, at " +
			"least one run, which takes what Gitlet's cores leave " +
			"(docs/guides/deployment.md, The boxes' line), then of the memory they " +
			"leave a share for every transfer its git lane admits, whatever it " +
			"serves, and one for each core its memory backs, less what keeps the " +
			"background work its floor (one compaction of a repository of 100 000 " +
			"objects). An unset gitlet.max_transfers is sized to that memory. A node that " +
			"cannot keep the floor beside its lines and its transfers is refused " +
			"at boot, a gitlet.max_transfers set by hand past the most that keep " +
			"it naming that most, so a budget short of the floor is a memory " +
			"lowered after the node booted: the serving share gives way first, and " +
			"the budget falls short of the floor once the memory is less than the " +
			"node's lines, its transfers' shares and the floor, and to " +
			"nothing once it is less than the lines and the transfers. The node " +
			"then logs `code_cache_memory_short` once, naming the " +
			"`memory_needed` that holds its floor. It clears when the node is " +
			"given that memory back, in place or at a boot; a restart over the " +
			"lowered memory sizes an unset gitlet.max_transfers to it, and refuses " +
			"one set by hand that it no longer holds. See " +
			"docs/concepts/gitlet.md.",
		onNode: func(r Reading) string { return r.NodeMemory.said() },
	},
	{
		// The threshold is the push decide's (ADR-0015): the most live packs a
		// repository may hold, past which a pack-carrying push is refused
		// compaction_behind. The compactor counts repositories it already judged
		// (no Gitlet import here), so the rule fires at any. Raised by the
		// repository's maintainer, the one node that can act on it and whose
		// receiver refuses most such pushes before a committer sees them; held
		// from every pass's listing, so it stands as long as pushes are refused.
		kind:     KindCodeCompactionBehind,
		explains: []string{"code_compaction_invalid", "code_compaction_rejected"},
		title:    "Pushes to a repository are refused",
		person: "A repository's storage upkeep has fallen behind, " +
			"so pushes to it are refused until it catches up. " +
			"Check the server's log for the cause.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d repository(ies) this node maintains hold the most live packs a "+
					"repository may — the most, %s, holds %d — so every push carrying a pack "+
					"into them is refused compaction_behind until a compaction of theirs lands",
					r.CodeCompactionBehind, r.CodeCompactionBehindRepo, r.CodeCompactionBehindLargest),
				r.CodeCompactionBehind > 0
		},
		remedy: "Every push carrying objects adds a pack, and the repository's " +
			"maintainer merges them on a minute's poll; pushes that carry " +
			"nothing — deletions, refs moved onto commits the repository holds — " +
			"still land meanwhile. Read this node's log for the repository. " +
			"`code_cache_compaction_refused` says the build's memory charge, on " +
			"the line beside the budget, is past what this node can give its " +
			"background work: give it more memory, or fewer git transfers, as " +
			"for a refused bitmap. `code_compaction_refused` names a committer's " +
			"refusal, a repository deleted, or an object store with no room " +
			"(`store_full`: make the room the line names, and the compaction is " +
			"tried again once the store has it). `code_compaction_failed` names " +
			"the build, an upload or the committer's answer that failed, each " +
			"tried again at the next poll. With none of those and the count " +
			"still standing, the repository takes pushes faster than one node " +
			"merges them: `crewlet.code.compact.duration` beside the pushes' " +
			"rate says by how much. See docs/concepts/gitlet.md.",
	},
	{
		// The threshold is the committer's own bounds (ADR-0015): a repository's
		// queue (count, bytes, how long a proposal may wait) and the node's bytes
		// across every repository, at which it already refused each proposal
		// counted; the rule fires at any count. Only a backlog is counted, as it
		// alone says this committer turns proposals away: an arrival with its
		// attempt spent is upstream, and one that lost every compare-and-set round
		// is a second committer in a handoff; both are counted by
		// crewlet.code.commit.busy and logged, never alarmed. Raised by the node
		// that decides the repository's pushes.
		kind:  KindCodeCommitBusy,
		title: "Pushes are being turned away",
		person: "A server cannot keep up with pushes, so some were turned away and retried. " +
			"Spread pushes over more repositories, or add data servers.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d proposal(s) were refused busy in the last %s because this node's "+
					"committer could not hold them or reach them in time — %d for %s alone, %d at the "+
					"node's whole bound across its repositories, %d after waiting in the queue until their "+
					"asker could wait no longer — each deciding nothing, and sent again by whoever made it; "+
					"read code_commit_busy in this node's log",
					r.CodeCommitBusy, spoken(TrimInterval), r.CodeCommitBusyOfRepo, r.CodeCommitBusyRepo,
					r.CodeCommitBusyNode, r.CodeCommitBusyWaited),
				r.CodeCommitBusy > 0
		},
		remedy: "Nothing of a refused proposal landed, and nothing is lost: a git " +
			"client runs the push again, a compaction is planned again at its " +
			"node's next pass and a change's write is sent again, each paying " +
			"another round trip, and a person meeting `busy` pushes again " +
			"themselves. A repository's queue fills when it takes pushes faster " +
			"than one committer commits them (docs/concepts/scaling.md measures " +
			"the rate), so spread the pushes over repositories: each has a queue " +
			"and a chain of records of its own, and repositories rank different " +
			"data nodes first. A proposal that waited in the queue until its " +
			"asker could wait no longer is the same backlog drained too slowly " +
			"for the queue to fill: the committer's batches take longer than the " +
			"pushes keep arriving — the code log slow to append " +
			"(`crewlet.statelog.publish.duration` on the `code` domain), or a " +
			"repository's protection rules costly to decide — so the same " +
			"remedies hold, and `crewlet.code.commit.batch.size` beside the busy " +
			"counter says how full the batches ran. The node's whole bound is " +
			"one node committing for too many busy repositories at once: each " +
			"repository's committer is the first live data node in its " +
			"rendezvous order, so more data nodes spread them. A seat pushing in " +
			"a loop is held to `code.limits.pushes_per_seat_day` a day. Each " +
			"`code_commit_busy` line in this node's log names a repository and a " +
			"minute, with how many proposals were refused at its own queue " +
			"(`queue`), at the node's bound (`node`), after waiting in the queue " +
			"until their asker could wait no longer (`waited`), too late for " +
			"their asker when they arrived (`late`) and after every " +
			"compare-and-set round (`contended`); the last two raise no alarm, " +
			"and the `reason` attribute of `crewlet.code.commit.busy` counts all " +
			"five. See docs/concepts/gitlet.md.",
	},
	{
		// The threshold is each queued check's own timeout (ADR-0015), how long
		// its author expects it to take; one table threshold would fire on every
		// long check's ordinary queue and never on a one-minute lint stuck for an
		// hour. The reader judges each attempt, so the rule fires at any count.
		// Raised by every data node from its rows, never a runner: a fleet with no
		// live Gitlet node runs no check and still raises it.
		kind:  KindCodeChecksBacklog,
		title: "Checks are waiting to run",
		person: "Checks have waited past their time limit for a runner, so changes wait to merge. " +
			"Add Gitlet servers or allow more checks at once.",
		fires: func(r Reading) (string, bool) {
			count := fmt.Sprintf("%d", r.CodeChecksBacklog)
			if r.CodeChecksBacklogMore {
				// Past the reading's bound the count is the bound: say "more".
				count = "more than " + count
			}
			return fmt.Sprintf("%s queued check attempt(s) have waited for a runner longer than their "+
					"own timeout — the longest of those counted, %s, for %s",
					count, r.CodeChecksBacklogCheck, spoken(r.CodeChecksBacklogOldest)),
				r.CodeChecksBacklog > 0
		},
		from: []Source{SourceCodeChecks},
		remedy: "A queued attempt waits for a Gitlet node that runs checks to " +
			"claim it, so the backlog is no Gitlet node claiming: the fleet's Gitlet " +
			"nodes gone, stopped or failing their checks' boxes, none setting " +
			"CREWLET_BOX_GIT_URL (`code_checks_not_run`), or none able to make a " +
			"box in the cell the company's checks run in (`code_checks_cell_unconfigured`); " +
			"or every Gitlet node's check boxes busy, `gitlet.max_checks` of them a " +
			"node (`crewlet.code.checks.running` pinned there), or the cell they run in " +
			"with no room for another box (`code_checks_cell_full`). Read the Gitlet nodes' " +
			"logs and `crewlet.code.checks.claims`: claims refused `claimed` are " +
			"nodes racing for the same attempts, which is no backlog. Against the " +
			"rate attempts end (`crewlet.code.checks.finished`) the queue's " +
			"wait is capacity: more Gitlet nodes, or a higher `gitlet.max_checks` " +
			"on those there are. Nothing is lost while it waits: a change whose required " +
			"check waits cannot merge until it runs, and an attempt cancelled " +
			"meanwhile — its head moved on — leaves the queue. See " +
			"docs/concepts/gitlet.md.",
	},
	{
		// The threshold is the queue's own capacity (ADR-0015, M5-D28), judged by
		// the home's queue worker, so the rule fires at any count; a rate of its
		// own would fire on every deep queue's ordinary day and never on a
		// depth-one queue with hour-long checks. Raised by the home Gitlet node,
		// which builds and times its trains.
		kind:  KindCodeMergeRateOver,
		title: "A merge queue is falling behind",
		person: "A merge queue is asked to land more changes than it can, so waits keep growing. " +
			"Speed up its checks or batch more changes.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d merge queue(s) this node is home to were asked to land more changes in "+
					"the last %s than they can land in it — the furthest, %s, %d enqueue(s) against %d at "+
					"its mean round of %s — so their waiting entries grow for as long as the asking lasts",
					r.CodeMergeRateOver, spoken(r.CodeMergeRateWindow), r.CodeMergeRateOverTarget,
					r.CodeMergeRateOverAsked, r.CodeMergeRateOverCapacity, spoken(r.CodeMergeRateOverRound)),
				r.CodeMergeRateOver > 0
		},
		remedy: "A merge queue lands at most depth × batch changes a " +
			"round, a round as long as its candidates' slowest required " +
			"check takes, so a branch asked faster than that falls further " +
			"behind every round: each change waits a round longer for every " +
			"round's worth ahead of it, and once 1 024 changes wait the " +
			"queue refuses the next enqueue `queue_full`. Raise the rule's `landing.depth` (at " +
			"most 8) or `landing.batch` (at most 8) to land more a round, " +
			"make the required checks faster — `crewlet.code.checks.duration` " +
			"says how long each takes — or require fewer of them on this " +
			"branch, and spread the work over more branches or " +
			"repositories, each of which has a queue of its own. Nothing is " +
			"lost meanwhile: every waiting entry lands in its turn or is " +
			"ejected naming why. `crewlet validate` gives the same judgment " +
			"from the configured figures at the longest a check may run. " +
			"See docs/concepts/gitlet.md.",
	},
	{
		// The threshold is two other decisions' (ADR-0015): the most live refs a
		// repository may hold (a create is refused repo_refs) and the ref
		// lifecycle's window (a seat's idle branch is then deleted). Live refs
		// plus those set within the window reaching the bound means refs come fast
		// enough to reach it, and nothing set within it is the lifecycle's to
		// delete. Every data node's reader judges each repository, so the rule
		// fires at any count, before the first create is refused.
		kind:  KindCodeRefsNearLimit,
		from:  []Source{SourceCodeRefs},
		title: "A repository is near its branch limit",
		person: "A repository creates branches and tags so fast it will reach its limit, " +
			"and then new ones are refused. " +
			"Delete branches it no longer needs.",
		fires: func(r Reading) (string, bool) {
			window := spokenDays(r.CodeRefsWindow)
			return fmt.Sprintf("%d repository(ies) set refs so fast that they reach the %d-ref bound within "+
					"%s unless refs are deleted (the most: %s, %d live and %d set in the last %s); a create "+
					"at the bound is refused repo_refs",
					r.CodeRefsNearLimit, r.CodeRefsLimit, window, r.CodeRefsNearLimitRepo,
					r.CodeRefsNearLimitLive, r.CodeRefsNearLimitRecent, window),
				r.CodeRefsNearLimit > 0
		},
		remedy: "Delete what the repository no longer needs — branches (`git " +
			"push origin --delete <branch>`, or a seat's `" + toolname.CodeDeleteBranch + "`) " +
			"and tags. A seat's idle branches are deleted by themselves 14 days " +
			"after their last push (the ref lifecycle), so a repository at " +
			"this point is one whose refs are set faster than they go idle, or " +
			"whose refs are persons' branches and tags, which never expire. A " +
			"seat outside the repository's owners is held to half the bound, " +
			"and is refused repo_refs there whatever this alarm says. A " +
			"repository that needs more than 100 000 live refs is past what " +
			"Gitlet serves: split it. Evaluated from this node's copy every " +
			"quarter hour; a node that cannot read it logs " +
			"`code_refs_near_limit_unread`. See docs/concepts/gitlet.md, " +
			"\"The ref lifecycle\".",
	},
	{
		kind:  KindLLMCredentialExpiring,
		known: true,
		title: "A model sign-in expires soon",
		person: "A model's sign-in expires within a month, and agents using it then stop. " +
			"Renew it before it expires.",
		each: models.each(func(m ModelCondition, now time.Time) (AlarmEntry, bool) {
			left := m.ExpiresAt.Sub(now)
			return AlarmEntry{Detail: expiryDetail(m, left), Since: m.ExpiresAt.Add(-CredentialNoticeDays * day)},
				!m.ExpiresAt.IsZero() && left <= CredentialNoticeDays*day && left > CredentialWarningDays*day
		}),
		remedy: modelRemedy("Rotate the credential before it expires: " + words.ModelsPage + " › the " +
			"entry › Rotate tests the new value before it replaces the old one, and the " +
			"models that read it switch to it at once."),
	},
	{
		kind:  KindLLMCredentialExpiresSoon,
		known: true,
		title: "A model sign-in expires this week",
		person: "A model's sign-in expires within days, and agents using it then stop. " +
			"Renew it now.",
		each: models.each(func(m ModelCondition, now time.Time) (AlarmEntry, bool) {
			left := m.ExpiresAt.Sub(now)
			return AlarmEntry{Detail: expiryDetail(m, left), Since: m.ExpiresAt.Add(-CredentialWarningDays * day)},
				!m.ExpiresAt.IsZero() && left <= CredentialWarningDays*day && left > 0
		}),
		remedy: modelRemedy("Rotate the credential now: " + words.ModelsPage + " › the entry › " +
			"Rotate. Once it expires every seat on the model is refused."),
	},
	{
		kind:  KindLLMSignInRefused,
		title: "A model cannot sign in",
		person: "A model's sign-in is refused, expired or missing, " +
			"so agents using it stop unless they have a fallback model. " +
			"Give it a working sign-in.",
		each: models.each(func(m ModelCondition, now time.Time) (AlarmEntry, bool) {
			switch {
			case !m.RefusedAt.IsZero():
				detail := fmt.Sprintf("%s's sign-in was refused on %q at %s", m.Key, m.RefusedOn,
					m.RefusedAt.UTC().Format(time.RFC3339))
				if m.RefusedSaid != "" {
					detail += ": " + m.RefusedSaid
				}
				return AlarmEntry{Detail: detail, Since: m.RefusedAt}, true
			case !m.ExpiresAt.IsZero() && !now.Before(m.ExpiresAt):
				return AlarmEntry{Detail: fmt.Sprintf("%s's %s expired on %s", m.Key, credentialName(m),
					m.ExpiresAt.UTC().Format("2 Jan 2006")), Since: m.ExpiresAt}, true
			case len(m.NoSignInOn) > 0:
				return AlarmEntry{Detail: fmt.Sprintf("nothing signs %s in on %s, where an agent, "+
					"Ask Crewlet, the Advisor or a check of email runs on it", m.Key,
					words.AndMore(m.NoSignInOn, signInNodesNamed))}, true
			}
			return AlarmEntry{}, false
		}),
		remedy: modelRemedy("Give the model a credential that signs in: " + words.ModelsPage + " › " +
			"the entry › Rotate for a token or a key, or sign the harness in on each node " +
			"the alarm names (`crewlet llm login <key>`) for a host login. Every call on it is refused " +
			"until then, and its seats fall back to the next entry in their chain if " +
			"they have one."),
	},
	{
		kind:  KindLLMLimit,
		known: true,
		title: "A model reached its usage limit",
		person: "A model hit its plan's usage limit, so its agents use their fallback until it resets. " +
			"No action is needed unless this is unexpected.",
		each: models.each(func(m ModelCondition, now time.Time) (AlarmEntry, bool) {
			out := m.SittingOut
			if out == nil || !now.Before(out.Until) {
				return AlarmEntry{}, false
			}
			waiting := !m.WaitingSince.IsZero() && now.Sub(m.WaitingSince) >= LimitWaitingGrace
			return AlarmEntry{Detail: limitDetail(m.Key, out), Since: out.Since}, !waiting
		}),
		remedy: modelRemedy("Nothing, if the plan's limit is expected: the engine reads the " +
			"plan's status on its own and brings the model back when the plan resets or is " +
			"raised, and its seats fall back meanwhile. To check now, " + words.ModelsPage +
			" › the entry › Retry reads the plan (or asks the vendor once where the plan " +
			"cannot be read), and Clear stops every node sitting it out."),
	},
	{
		kind:  KindLLMLimitWaiting,
		title: "Agents are waiting on a usage limit",
		person: "Agents with no fallback model are stopped until a model's usage limit resets. " +
			"Add a fallback model or raise the plan.",
		each: models.each(func(m ModelCondition, now time.Time) (AlarmEntry, bool) {
			if m.WaitingSince.IsZero() {
				return AlarmEntry{}, false
			}
			waited := now.Sub(m.WaitingSince)
			detail := fmt.Sprintf("a seat has waited %s parked on %s's limit, with no "+
				"entry in its chain to fall back to", spoken(waited), m.Key)
			if m.SittingOut != nil {
				detail += "; " + limitDetail(m.Key, m.SittingOut)
			}
			return AlarmEntry{Detail: detail, Since: m.WaitingSince}, waited >= LimitWaitingGrace
		}),
		remedy: modelRemedy("Seats are not working. Add a fallback entry to their chain " +
			"(a model on another sign-in), raise the plan, or wait for the reset the " +
			"vendor named; " + words.ModelsPage + " › the entry › Retry reads the plan now."),
	},
	{
		kind:  KindLLMNoServer,
		title: "No server can run a model",
		person: "Agents wait: no server they may run on has all that their model needs. " +
			"Install what is missing on one, or give them another model.",
		each: models.each(func(m ModelCondition, now time.Time) (AlarmEntry, bool) {
			if m.Unserved == nil {
				return AlarmEntry{}, false
			}
			return AlarmEntry{Detail: m.Unserved.said(m.Key), Since: now.Add(-m.Unserved.For)}, true
		}).unless(func(m ModelCondition) bool { return m.Unserved.fresh() }),
		remedy: modelRemedy("Give one node that the alarm names what it is without: install the program " +
			"there, for the user the engine runs as, or Docker or Podman for a model that runs in " +
			"containers. The node sees it within a minute and takes the agents, with no restart. " +
			"Or have the model run elsewhere (its `run_in`), give the agents another model, or let " +
			"their placement reach a node that has it."),
	},
	{
		// A mirror not brought level for longer than its own refresh promise (the
		// interval its home brings it level at, plus an attempt's grace). The home
		// judges each mirror (no Gitlet import here), so the rule fires at any
		// count (ADR-0015); raised by the home that runs the mirror, no other node.
		kind:  KindCodeMirrorFailing,
		title: "A repository mirror is out of date",
		person: "A repository mirror has not synced within its refresh time, so the copy is out of date. " +
			"Check the mirror's address and credential.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d mirror(s) of repositories this node is home to have not been brought "+
					"level for longer than their refresh (the longest: %s, %s)",
					r.CodeMirrorFailing, r.CodeMirrorFailingRepo, spoken(r.CodeMirrorFailingFor)),
				r.CodeMirrorFailing > 0
		},
		remedy: "Read the node's `code_mirror_attempt_failed` lines for the " +
			"repository: each names the attempt (`sync` from a pull " +
			"mirror's source, `push` to a push mirror's target) and why it " +
			"failed. A host that " +
			"cannot be reached, or whose address is private while Tier A's " +
			"gitlet.import_allow_private is off, is the network's or the " +
			"configuration's to mend; a credential the other host refuses is " +
			"the variable the mirror's `credential` names, set with `crewlet " +
			"secrets set`; a ref the other host rejects is a protection or a " +
			"hook there refusing a force-push or a deletion the mirror needs; " +
			"a seat named by `as` that no longer reads the repository is " +
			"refused before any push: name another in the repository's " +
			"mirror_to — and a person's seat whose holder does not use " +
			"Gitlet (not given the gitlet permission, unable to act, or " +
			"nobody at all) is refused the same way until an administrator " +
			"gives them Gitlet or mirror_to names another seat. A mirror is " +
			"tried a minute after a failure, longer " +
			"after each one in a row, and at least once an interval, and the " +
			"alarm clears once it is brought level. A mirror with no such " +
			"line has waited behind the node's other attempts: a node runs " +
			"two at once and queues the rest, so one home to more mirrors " +
			"than two attempts at a time bring level within the interval " +
			"falls behind, and more Gitlet nodes spread the repositories' homes. " +
			"See docs/concepts/gitlet.md, " +
			"\"Mirrors and imports\".",
	},
	{
		// A copy no repair made whole: the cache judged each at its repair, so the
		// rule fires at any count (ADR-0015). The repository's own packs are in
		// the object store and every other Gitlet node has a copy of its own, so
		// this is the node's that holds the damaged one, and halts nothing. It
		// explains code_pack_checksum_mismatch: a pack damaged in the object store
		// too stops the repair, and each request the copy cannot serve logs it.
		kind:     KindCodeCopyDamaged,
		explains: []string{"code_pack_checksum_mismatch"},
		title:    "A server's copy of a repository is damaged",
		person: "A server's copy of a repository is damaged, so git may fail there. " +
			"Fix the cause in its details, then repair it in Gitlet's settings.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d repository copy(ies) on this node are damaged and not repaired: %s",
					r.CodeCopiesDamaged, r.CodeCopiesDamagedSaid),
				r.CodeCopiesDamaged > 0
		},
		remedy: "Nothing pushed is lost: the packs are in the object store, and a copy is only " +
			"what this node serves git from. What the copy cannot serve fails here, while " +
			"the other Gitlet nodes serve the repository from copies of their own. End what " +
			"stopped each repair first, which the line says: an object store this node could " +
			"not read (its health, and this node's way to it); a pack the store no longer " +
			"holds, or holds damaged, which no repair brings back, so restore it from a " +
			"backup (docs/guides/backup.md); too little memory to check the copy, so give " +
			"the node more. A copy that was built again and is still damaged points at this " +
			"node's own disk: its `code_cache_rebuild_refused` line names the repository and " +
			"what git met. Then press Repair damaged copies under Settings › Gitlet, or " +
			"repair one with `crewlet gitlet verify -repo <name> -repair` on " +
			"this node: left alone, a repair that failed is tried again only once git fails " +
			"in the copy again, and up to a day later. The alarm clears once a check has " +
			"seen the copy whole. See docs/guides/gitlet.md, \"Status and verify\".",
	},
	{
		// A seat's run whose finished job cannot be resumed until an operator
		// clears a condition: the give-up never ends it. The sandbox judged each
		// failure, so the rule fires at any count (ADR-0015). Read fleet-wide off
		// the heartbeat of the node holding the seat, which may evaluate no table.
		kind:     KindExecutorResumeBlocked,
		partly:   []Source{SourceStatuses}, // This node's own runs are in its memory.
		explains: []string{"sandbox_resume_failed"},
		halts:    true,
		title:    "An agent's finished work is stuck",
		person: "An agent's finished work waits, and the agent takes nothing new, until a server is fixed. " +
			"Fix that server's disk, file limit, keys or version.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d run(s) of seats finished their executor's job but cannot be resumed "+
					"until an operator clears a condition (the longest: %s's, held by %s, on %s, for %s)",
					r.ExecutorResumesBlocked, r.ExecutorResumeBlockedSeat, r.ExecutorResumeBlockedNode,
					r.ExecutorResumeBlockedKind, spoken(r.ExecutorResumeBlockedFor)),
				r.ExecutorResumesBlocked > 0
		},
		remedy: "Read the `sandbox_resume_failed` lines of the node holding the seat, which " +
			"the alarm's line names: each names the condition in its `error`. A disk that is full " +
			"(`disk_full`), mounted read-only (`disk_read_only`) or failing to " +
			"read or write (`disk_failed`) is the host's: make room on it, " +
			"remount it read-write or replace it. A process at its limit of " +
			"open files (`open_files_exhausted`) needs the limit raised. A node " +
			"without one of the fleet's keys (`fleet_keys_differ`) names in its warning " +
			"`fleet_key_shut` what its `secrets.keys` needs, and nodes running different builds " +
			"(`fleet_builds_differ`) need the upgrade finished. The run waits " +
			"rather than ends, so the review of its finished job is not thrown " +
			"away: the next attempt after the fix resumes it, and the alarm " +
			"clears. A turn with a wall-clock cap still ends at its cap.",
	},
	{
		// A seat's run that is over and whose ending fails at every try. The sandbox
		// counted how long, so the rule fires at any count (ADR-0015). BESIDE THE ALARM
		// THAT NAMES ITS CAUSE, where one does: whether a stopped stream or log is the
		// one that this run needs isn't known here. None that halts work, since a store
		// that answers again ends it without a person.
		kind:   KindExecutorEndingWaits,
		partly: []Source{SourceStatuses}, // As above.
		title:  "An agent's finished run can't be closed",
		person: "Each finished run that can't be closed takes up a slot of its agent or keeps messages waiting. " +
			"Follow the steps in its details.",
		fires: func(r Reading) (string, bool) {
			return fmt.Sprintf("%d finished run(s) can't be closed: each takes up a slot of its seat or holds up messages "+
					"(the longest: %s's, held by %s, for %s; its last try: %s)",
					r.ExecutorEndingsStuck, r.ExecutorEndingStuckSeat, r.ExecutorEndingStuckNode,
					spoken(r.ExecutorEndingStuckFor), r.ExecutorEndingStuckError),
				r.ExecutorEndingsStuck > 0
		},
		remedy: "Where any node raises `stream_writes_stopped` or `log_stopped`, follow that one first: it " +
			"is then the likely cause. Otherwise the line says why the last try failed. A store or a log that " +
			"doesn't answer, or takes no write, is what to see to. A record that a newer build wrote needs the " +
			"upgrade finished on the node holding the seat. Anything else is a defect of Crewlet's: report it " +
			"with the line. The node tries again every 30 seconds, and the alarm clears once the run is closed " +
			"or a try gets further. A message that waits is kept, and read then. A restart only tries again.",
	},
	{
		// No instance serving, past the restart schedule's ceiling: what the MCP
		// answer calls failing ([MCPServerCondition.Started]), measured from the
		// instance down longest, not the latest failure: a server whose last
		// serving instance just went down was already in an outage, and waiting
		// the grace again would clear `mcp_server_partial` and say nothing while
		// matters got worse. A server nobody is signed in to is
		// `mcp_oauth_needs_sign_in`'s: no restart ends that.
		kind:   KindMCPServerFailing,
		partly: []Source{SourceGrants},
		title:  "A tool server is down",
		person: "A tool server is not running, so no agent can use its tools. " +
			"Fix the error it reports, then try it again.",
		each: toolServers.each(func(s MCPServerCondition, now time.Time) (AlarmEntry, bool) {
			if s.needsSignIn() || s.Started > 0 || s.Failed == 0 || !heldPast(s.DownSince, now, MCPOutageGrace) {
				return AlarmEntry{}, false
			}
			return AlarmEntry{Detail: fmt.Sprintf("no instance of %s is serving, and one has been down "+
				"for %s%s", s.Server, spoken(now.Sub(s.DownSince)), noted(s.Down)),
				Since: s.DownSince, Seat: s.Down.Seat}, true
		}).unless(MCPServerCondition.downUnread),
		remedy: mcpRemedy("No agent is offered the server's tools until an instance serves. " +
			"Fix what the failure names (its address, its command, or the credentials it " +
			"reads); the engine keeps trying every five minutes, and Try again on the " +
			"alarm (`POST /mcp-servers/<name>/retry`) tries every instance now."),
	},
	{
		// Some instances serving and some not, past the same ceiling: a node's
		// environment, one agent's credentials or one child that keeps dying.
		kind:   KindMCPServerPartial,
		partly: []Source{SourceGrants},
		title:  "A tool server is down for some agents",
		person: "A tool server is not running everywhere, so some agents cannot use its tools. " +
			"Fix the error it reports, then try it again.",
		each: toolServers.each(func(s MCPServerCondition, now time.Time) (AlarmEntry, bool) {
			if s.needsSignIn() || s.Started == 0 || s.Failed == 0 || !heldPast(s.DownSince, now, MCPOutageGrace) {
				return AlarmEntry{}, false
			}
			verb := "are"
			if s.Failed == 1 {
				verb = "is"
			}
			return AlarmEntry{Detail: fmt.Sprintf("%d of %d instances of %s %s not serving, and one has "+
				"been down for %s%s", s.Failed, s.Started+s.Failed, s.Server, verb,
				spoken(now.Sub(s.DownSince)), noted(s.Down)), Since: s.DownSince, Seat: s.Down.Seat}, true
		}).unless(MCPServerCondition.downUnread),
		remedy: mcpRemedy("The agents and nodes whose instance serves are not affected. Fix " +
			"what the failure names, usually one node's environment or one agent's " +
			"credentials; Try again on the alarm (`POST /mcp-servers/<name>/retry`) tries " +
			"what is down now rather than on the five-minute schedule, and leaves the rest " +
			"serving."),
	},
	{
		// An instance held back past a provisioning pass for a credential that
		// pass mints. Not folded into the two above: a wait is no failure, but
		// one that outlived a whole pass is an integration not delivering.
		kind:  KindMCPServerWaitingLong,
		title: "A tool server waits for a credential",
		person: "An agent cannot use a tool server because its integration has not delivered a credential. " +
			"Open that integration to see why.",
		each: toolServers.each(func(s MCPServerCondition, now time.Time) (AlarmEntry, bool) {
			if s.Waiting == 0 || !heldPast(s.WaitingSince, now, MCPWaitingGrace) {
				return AlarmEntry{}, false
			}
			return AlarmEntry{Detail: fmt.Sprintf("an instance of %s has waited %s for a credential a "+
				"provisioning pass mints%s", s.Server, spoken(now.Sub(s.WaitingSince)), noted(s.Wait)),
				Since: s.WaitingSince, Seat: s.Wait.Seat}, true
		}),
		remedy: mcpRemedy("Open the integration that mints the agent's credential (" +
			words.IntegrationsPage + "): its last pass says what it is waiting for. The instance starts " +
			"once the credential is sealed and reaches its node; until then that agent is " +
			"offered none of the server's tools."),
	},
	{
		// Raised as soon as a node lists the tool: a name is refused by a rule,
		// so no wait would change it.
		kind:  KindMCPToolsRefused,
		known: true,
		title: "Some tools cannot be offered",
		person: "Some of a tool server's tools have names agents cannot use, so no agent sees them. " +
			"Shorten or change the server's tool prefix.",
		each: toolServers.each(func(s MCPServerCondition, _ time.Time) (AlarmEntry, bool) {
			if s.RefusedCount == 0 {
				return AlarmEntry{}, false
			}
			return AlarmEntry{Detail: refusedDetail(s)}, true
		}),
		remedy: mcpRemedy("The server's Tools tab says why each name is refused. A name too " +
			"long for the harnesses fits with a shorter `tool_prefix`, or none; a name a " +
			"built-in holds needs a prefix; a name with characters a model cannot read is " +
			"the server's own to change. No agent is offered those tools until then."),
	},
	{
		// An OAuth server nobody is signed in to, or whose vendor refused to renew
		// its grant (in the vendor's words). Raised at once: it is a person's
		// step and no wait ends it.
		kind:  KindMCPOAuthNeedsSignIn,
		from:  []Source{SourceGrants},
		known: true,
		title: "A tool server needs a sign-in",
		person: "A tool server's sign-in is missing or can no longer be renewed, " +
			"so no agent can use its tools. " +
			"Have an administrator sign in.",
		each: toolServers.each(func(s MCPServerCondition, _ time.Time) (AlarmEntry, bool) {
			if !s.needsSignIn() {
				return AlarmEntry{}, false
			}
			if s.SignIn.Failure != "" {
				return AlarmEntry{Detail: fmt.Sprintf("%s's sign-in can no longer be renewed: %s",
					s.Server, s.SignIn.Failure), Since: s.SignIn.FailedAt}, true
			}
			if s.SignIn.Held {
				return AlarmEntry{Detail: fmt.Sprintf("%s is held back for a sign-in%s", s.Server,
					noted(s.Down)), Since: s.DownSince}, true
			}
			return AlarmEntry{Detail: fmt.Sprintf("nobody has signed in to %s, so it is not started",
				s.Server)}, true
		}),
		remedy: mcpRemedy("Sign in on the server's page (`POST /mcp-servers/<name>/oauth`), as " +
			"an administrator who can approve the server's access at its vendor. The engine " +
			"renews the sign-in from then on."),
	},
	{
		// A grant running out within [MCPSignInNotice], where its vendor said
		// when: nothing renews the grant itself but a person signing in again.
		kind:  KindMCPOAuthExpiring,
		from:  []Source{SourceGrants},
		known: true,
		title: "A tool server sign-in runs out soon",
		person: "A tool server's sign-in is running out, and agents lose its tools when it does. " +
			"Sign in to it again.",
		each: toolServers.each(func(s MCPServerCondition, now time.Time) (AlarmEntry, bool) {
			if s.SignIn == nil || !s.SignIn.Held || s.SignIn.Failure != "" || s.SignIn.Expiry.IsZero() ||
				s.SignIn.Expiry.Sub(now) > MCPSignInNotice {
				return AlarmEntry{}, false
			}
			left := s.SignIn.Expiry.Sub(now)
			if left <= 0 {
				return AlarmEntry{Detail: fmt.Sprintf("%s's sign-in ran out at %s", s.Server,
					s.SignIn.Expiry.UTC().Format(time.RFC3339)), Since: s.SignIn.Expiry}, true
			}
			return AlarmEntry{Detail: fmt.Sprintf("%s's sign-in runs out in %s, at %s", s.Server,
				spoken(left), s.SignIn.Expiry.UTC().Format(time.RFC3339)),
				Since: s.SignIn.Expiry.Add(-MCPSignInNotice)}, true
		}),
		remedy: mcpRemedy("Sign in again on the server's page (`POST /mcp-servers/<name>/oauth`) " +
			"before then; a new sign-in replaces the grant, and the agents keep the server " +
			"throughout."),
	},
	{
		// A call waiting on a person past the grace: its run is parked and its
		// seat free, so nothing fails, but the work waits on somebody.
		kind:  KindMCPApprovalWaiting,
		from:  []Source{SourceRuns},
		known: true,
		title: "A tool call waits for approval",
		person: "An agent's work is paused until someone answers a tool call it asked to make. " +
			"Allow or deny it.",
		each: toolServers.each(func(s MCPServerCondition, now time.Time) (AlarmEntry, bool) {
			if s.Approvals == 0 || !heldPast(s.ApprovalSince, now, MCPApprovalGrace) {
				return AlarmEntry{}, false
			}
			detail := fmt.Sprintf("%s's run has waited %s for a person to approve a call to %s on %s",
				s.Approval.Seat, spoken(now.Sub(s.ApprovalSince)), s.Approval.Tool, s.Server)
			if s.Approvals > 1 {
				detail += fmt.Sprintf(", and %d calls to its tools wait in all", s.Approvals)
			}
			return AlarmEntry{Detail: detail, Since: s.ApprovalSince, Seat: s.Approval.Seat}, true
		}),
		remedy: mcpRemedy("Answer the call from the Inbox or the server's page " +
			"(`POST /mcp-approvals/<id>`, the ids in `GET /mcp-servers` `approvals`): Allow " +
			"once, Always allow (which sets the tool to run without asking, at a recent " +
			"step-up) or Deny. The run stays parked, its seat free, until somebody does."),
	},
	{
		// A tool held for a change, raised at once: a changed or added tool asks a
		// person before every call, which nobody is told otherwise until a call is
		// held. No span: a definition is changed or it is not.
		kind:  KindMCPToolsChanged,
		from:  []Source{SourceToolLists},
		known: true,
		title: "A tool changed and needs review",
		person: "A tool server changed or added tools, which now ask a person before every call. " +
			"Review the change, then accept or block it.",
		each: toolServers.each(func(s MCPServerCondition, _ time.Time) (AlarmEntry, bool) {
			if s.Changes == 0 {
				return AlarmEntry{}, false
			}
			what := "changed since its level was decided"
			if s.Change.Kind == "added" {
				what = "was added since the server's first listing"
			}
			detail := fmt.Sprintf("%s on %s %s, and asks a person before each call until somebody "+
				"accepts the change", s.Change.Tool, s.Server, what)
			if s.Changes > 1 {
				detail += fmt.Sprintf("; %d of its tools wait so in all", s.Changes)
			}
			switch {
			case s.Loosened == 1 && s.Change.Loosened:
				detail += "; it now claims to be less risky than before"
			case s.Loosened > 0:
				detail += fmt.Sprintf("; %d of them now claim to be less risky than before", s.Loosened)
			}
			return AlarmEntry{Detail: detail, Since: s.ChangeSince}, true
		}).unless(func(s MCPServerCondition) bool { return s.ChangesUnread }),
		remedy: mcpRemedy("Review each change on the server's page, the definition its level " +
			"was decided on beside the one listed now (`GET /mcp-servers/<name>` `changes`), " +
			"and accept it or keep the tool blocked (`POST /mcp-servers/<name>/changes`, at a " +
			"recent step-up). A change that claims less risk than before is the one to read " +
			"first. Until then each changed tool asks before every call."),
	},
	{
		kind:  KindNodeGone,
		title: "A server is gone",
		person: "The other servers carry on without it, with less room to spare. " +
			"Start it again, or remove it for good if it won't return.",
		each: nodes.each(func(n NodeCondition, _ time.Time) (AlarmEntry, bool) {
			return AlarmEntry{Detail: n.goneSaid(), Since: n.Heard}, n.gone()
		}).unless(NodeCondition.unheard),
		remedy: "Look at the node's machine: whether it is on and reaches the others, whether what " +
			"runs the engine there has given up on starting it, and what the engine's own log " +
			"there says last. Once it runs again it catches up by itself. If it isn't coming " +
			"back, have the others do without it for good with `crewlet fleet remove`: the message " +
			"broker counts it no more then, and every log lets go of what it keeps for the node.",
	},
	{
		kind:  KindNodeFailing,
		title: "A server can't start",
		person: "The other servers carry on without it, with less room to spare. " +
			"Read what keeps it from starting under Settings, and put that right.",
		each: nodes.each(func(n NodeCondition, _ time.Time) (AlarmEntry, bool) {
			said, since := n.failingSaid()
			return AlarmEntry{Detail: said, Since: since}, n.failing()
		}).unless(NodeCondition.unheard),
		remedy: "Settings › Nodes (`GET /fleet` `away`) says what its engine failed at last, and " +
			"the node's own log says the rest. A start that copies a large company's data from " +
			"another node logs `statelog_join_progress`: let it finish, and raise " +
			"`stream.tracker_retention.rejoin_window` if it takes that long. Once what is wrong " +
			"is put right, `crewlet fleet start` has the engine started at once instead of at " +
			"its next try.",
	},
	{
		kind:  KindNodeRemovalWaits,
		title: "A server can't leave or come back",
		person: "The company works on, but a server that was removed, or taken back, gets no further until somebody helps. " +
			"Its details say what to do.",
		each: removals.each(func(n NodeRemovalCondition, _ time.Time) (AlarmEntry, bool) {
			return AlarmEntry{Detail: n.said(), Since: n.Since}, n.waits()
		}),
		remedy: "Crewlet goes on by itself as soon as what the line names is there. A server that is away or " +
			"stopped: start it, or remove that one first. The server itself, where it is down and it alone may have " +
			"something: start it, so that the others can be given that. One that runs and asks about more than a log " +
			"holds: re-anchor that log on it, or stop it to go without that. A removal that nobody has taken on: put " +
			"right what it names there, or add a server if the company already has several or an external broker. " +
			"If the server that was removed is lost for good, `crewlet fleet remove " +
			"<node> -without-copies` says what was there alone, and goes on without that once `-confirm <node>` is " +
			"added. A role that no other server has: give one that role, or go on without it in the same way with " +
			"`-without-roles`. `crewlet fleet readmit <node>` takes the removal back, and `crewlet fleet removals` " +
			"shows how far each has come. See docs/guides/fleet.md, Removing a node.",
	},
}

// feedOutageDetail is one down feed in the alarm's sentence.
func feedOutageDetail(f FeedOutage) string {
	if f.Failures == 0 {
		return fmt.Sprintf("the %s change feed has held no consumer for %s, and "+
			"its first open has not answered", f.Source, spoken(f.For))
	}
	return fmt.Sprintf("the %s change feed has held no consumer for %s, after "+
		"%d failed attempt(s), the latest: %s", f.Source, spoken(f.For),
		f.Failures, f.Cause)
}

// feedDeadLetterNamed is how many of a log's dead letters the alarm's detail
// names one by one, the soonest to expire first. Five: the detail is one log
// line and one screen row, and the count beside them says how many more and how
// many expire within a day, which a thousand names would bury.
const feedDeadLetterNamed = 5

// feedDeadLetterDetail is feed_dead_lettered's measurement on one log: how many
// entries, how many expire within a day, and the soonest to expire, each by its
// age and the time it has left.
func feedDeadLetterDetail(letters []FeedDeadLetter) string {
	return deadLetterDetail(letters, func(held, soon int) string {
		return fmt.Sprintf("this log's wake feed holds %d dead letter(s), wakes no node could "+
			"derive within the hour their records were handed back, %d of them expiring "+
			"within a day", held, soon)
	})
}

// deadLetterDetail is a dead-letter alarm's measurement: what holds the
// entries, as holds says it given how many there are and how many expire
// within a day, and the soonest to expire, each by its age and the time it has
// left.
func deadLetterDetail(letters []FeedDeadLetter, holds func(held, soon int) string) string {
	letters = slices.Clone(letters)
	slices.SortStableFunc(letters, func(a, b FeedDeadLetter) int {
		return cmp.Compare(a.ExpiresIn, b.ExpiresIn)
	})
	soon := 0
	for _, l := range letters {
		if l.ExpiresIn <= day {
			soon++
		}
	}
	named := make([]string, 0, min(len(letters), feedDeadLetterNamed))
	for _, l := range letters[:cap(named)] {
		left := "due to expire now"
		if l.ExpiresIn > 0 {
			left = "expiring in " + spokenSpan(l.ExpiresIn)
		}
		named = append(named, fmt.Sprintf("one kept %s ago, %s", spokenSpan(l.Age), left))
	}
	detail := holds(len(letters), soon) + ": " + strings.Join(named, "; ")
	if more := len(letters) - len(named); more > 0 {
		detail += fmt.Sprintf("; and %d more", more)
	}
	return detail
}

// spokenSpan is a span that may run to days in days and hours — a dead letter
// thirty days from expiring reads "29d 23h", where spoken's "719h 0m" makes the
// reader divide — and any shorter one in spoken's form.
func spokenSpan(d time.Duration) string {
	if d < 2*day {
		return spoken(d)
	}
	hours := int64(d.Round(time.Hour) / time.Hour)
	if hours%24 == 0 {
		return fmt.Sprintf("%dd", hours/24)
	}
	return fmt.Sprintf("%dd %dh", hours/24, hours%24)
}

// roomLacked says what the first run in line needs past what is free on its
// node, "" where that is not told.
func roomLacked(memory, cpu int64) string {
	var lacks []words.Said
	if memory > 0 {
		lacks = append(lacks, words.Said(BytesSaid(memory)+" of memory"))
	}
	if cpu > 0 {
		unit := " cores"
		if cpu == 1000 {
			unit = " core"
		}
		cores := strconv.FormatFloat(math.Ceil(float64(cpu)/10)/100, 'f', -1, 64)
		lacks = append(lacks, words.Said(cores+unit))
	}
	if len(lacks) == 0 {
		return ""
	}
	return firstShort(words.And(lacks))
}

// firstShort ends a wait's sentence with what the first in line is short of, nothing
// where that is not told.
func firstShort(lacks string) string {
	if lacks == "" {
		return ""
	}
	return ": the first in line is short of " + lacks
}

// mcpRemedy is an MCP alarm's remedy, ending with where a person reads the
// server from.
func mcpRemedy(what string) string {
	return what + " The server's page under Settings › MCP & tools " +
		"(`GET /mcp-servers/<name>`) lists each instance with what it last said."
}

// heldPast reports whether a condition that began at since has held for at
// least grace by now. A zero since is a condition nobody dated, which no
// threshold measured in time can judge, so it is never past one.
func heldPast(since, now time.Time, grace time.Duration) bool {
	return !since.IsZero() && now.Sub(since) >= grace
}

// noted is the instance a server's condition names, as the alarm's sentence
// ends: whose it is, the node it is on, its failure class and what it said,
// each left out where the heartbeat carried none.
func noted(n MCPInstanceNote) string {
	var about []string
	if n.Seat != "" {
		about = append(about, n.Seat+"'s")
	}
	if n.Node != "" {
		about = append(about, "on "+n.Node)
	}
	if n.Class != "" {
		about = append(about, n.Class)
	}
	out := ""
	if len(about) > 0 {
		out = " (" + strings.Join(about, ", ") + ")"
	}
	if n.Said != "" {
		out += ": " + n.Said
	}
	return out
}

// refusedDetail names a server's tools that cannot be offered under their
// names, and how many more there are than the heartbeat lists.
func refusedDetail(s MCPServerCondition) string {
	named := make([]words.Said, 0, len(s.Refused)+1)
	for _, tool := range s.Refused {
		named = append(named, words.Said("`"+tool+"`"))
	}
	if more := s.RefusedCount - len(s.Refused); more > 0 {
		named = append(named, words.Said(fmt.Sprintf("%d more", more)))
	}
	detail := fmt.Sprintf("%d of %s's tools cannot be offered under their names", s.RefusedCount, s.Server)
	if s.RefusedCount == 1 {
		detail = fmt.Sprintf("1 of %s's tools cannot be offered under its name", s.Server)
	}
	if len(named) > 0 {
		detail += ": " + words.And(named)
	}
	return detail
}

// day is the unit the credential thresholds are written in.
const day = 24 * time.Hour

// modelRemedy is a model alarm's remedy, ending with the two places a person
// reads the entry from: the page and the doctor.
func modelRemedy(what string) string {
	return what + " " + words.ModelsPage + " names the entry, and `crewlet llm doctor <key>` " +
		"checks it end to end on a node."
}

// signInNodesNamed is how many of the nodes nothing signs a model in on the
// detail names one by one: it is one log line, and Settings › Models & Fleets
// shows the model's sign-in on every node.
const signInNodesNamed = 3

// credentialName is how a model alarm names an entry's credential: its
// variable, or "credential" where it reads none.
func credentialName(m ModelCondition) string {
	if m.Variable != "" {
		return m.Variable
	}
	return "credential"
}

// expiryDetail says when an entry's credential expires and how far away that
// is, in whole days rounded up, so seven days and an hour reads "8 days".
func expiryDetail(m ModelCondition, left time.Duration) string {
	days := int64((left + day - 1) / day)
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	return fmt.Sprintf("%s's %s expires on %s (%d %s)", m.Key, credentialName(m),
		m.ExpiresAt.UTC().Format("2 Jan 2006"), days, unit)
}

// limitDetail says which limit an entry sits out and until when.
func limitDetail(key string, out *coord.ModelSitOut) string {
	window := out.Window
	if window == "" || window == "unknown" {
		window = "plan"
	}
	detail := fmt.Sprintf("%s sits out its %s limit until %s", key, window,
		out.Until.UTC().Format(time.RFC3339))
	if !out.ResetsAt.IsZero() {
		detail += fmt.Sprintf(" (the vendor said it resets at %s)", out.ResetsAt.UTC().Format(time.RFC3339))
	}
	if out.Said != "" {
		detail += ": " + out.Said
	}
	return detail
}

// spokenDays is a window of whole days in days — the ref lifecycle's fourteen
// rather than spoken's "336h" — and any other in spoken's form.
func spokenDays(d time.Duration) string {
	if d <= 0 || d%day != 0 {
		return spoken(d)
	}
	if d == day {
		return "1 day"
	}
	return fmt.Sprintf("%d days", d/day)
}

// volumeLow judges the store's tightest volume against factor times its store
// plus the log a copy holds back there: the raise's factor, or the wider one a
// raised alarm stays up within ([VolumeClearFactor]).
func volumeLow(factor float64) func(Reading) (string, bool) {
	return func(r Reading) (string, bool) {
		if r.StoreVolumeUnmeasured != "" {
			return fmt.Sprintf("a store volume could not be measured (%s), so nothing "+
				"shows the next restore, vacuum or snapshot has room for a second "+
				"copy", r.StoreVolumeUnmeasured), true
		}
		detail := fmt.Sprintf("%s free on the volume holding %s against %s of store "+
			"there, and the next restore, vacuum or snapshot needs room for a "+
			"second copy", BytesSaid(r.FreeBytes), r.StoreVolume,
			BytesSaid(r.StoreBytes))
		if r.CopyHeldBytes > 0 {
			detail += fmt.Sprintf(" and for the %s of write-ahead log a copy holds "+
				"back there while it runs", BytesSaid(r.CopyHeldBytes))
		}
		clears := VolumeClearFactor*float64(r.StoreBytes) + float64(r.CopyHeldBytes)
		detail += fmt.Sprintf("; the alarm clears once %s is free", BytesSaid(int64(math.Ceil(clears))))
		return detail, r.StoreBytes > 0 && float64(r.FreeBytes) <
			factor*float64(r.StoreBytes)+float64(r.CopyHeldBytes)
	}
}

// Evaluate reports every alarm currently true, in the table's own order.
//
// Pure, over a reading gathered once: the same evaluation feeds the gauge, the
// log line and the screen, so they cannot disagree.
func Evaluate(r Reading) []Alarm {
	var out []Alarm
	for _, rule := range table {
		if rule.each != nil {
			if a, firing := rule.evaluateEntries(r); firing {
				out = append(out, a)
			}
			continue
		}
		if a, firing := rule.judge(r); firing {
			out = append(out, a)
		}
	}
	return out
}

// stoppedWritesSaid says what this node's broker no longer writes and what that means
// for the rest of the fleet.
func (r Reading) stoppedWritesSaid() string {
	var said string
	switch {
	case r.StoppedWritesAside:
		return "this node's broker could no longer write its list of streams, so it switched its streams off: the fleet " +
			"goes on without it, with one copy fewer, and this node runs on as a client of the others" + r.lastCopiesSaid()
	case r.StoppedWritesAll:
		said = "this node's broker switched all its streams off: it writes and reads none of them"
	case r.StoppedWritesStream == "":
		said = "this node's broker no longer writes its copy of the list of streams, and refuses nearly every request " +
			"about streams and consumers for the whole fleet: turns stand still on every node, and no short copy is refilled"
		if r.StoppedWritesKept != "" {
			said += ". It can't step aside: " + r.StoppedWritesKept
		}
	case r.StoppedWritesConsumer != "":
		said = fmt.Sprintf("this node's broker no longer writes its copy of where consumer %s of stream %s stands",
			r.StoppedWritesConsumer, r.StoppedWritesStream)
	default:
		switch r.StoppedWritesCopies {
		case 0:
			said = fmt.Sprintf("this node's broker no longer writes stream %s", r.StoppedWritesStream)
		case 1:
			said = fmt.Sprintf("this node's broker no longer writes stream %s, and no other member has a copy: "+
				"every write to it is refused", r.StoppedWritesStream)
		default:
			said = fmt.Sprintf("this node's broker no longer writes its copy of stream %s, one of %d: the stream "+
				"goes on while most copies are written", r.StoppedWritesStream, r.StoppedWritesCopies)
		}
	}
	if r.StoppedWrites > 1 && !r.StoppedWritesAll {
		said += fmt.Sprintf(", and %d more", r.StoppedWrites-1)
	}
	return said + "; it writes again only once this node is restarted, with its volume well" + r.lastCopiesSaid()
}

// lastCopiesSaid is what a restart of the node can cost, in sentences of its own, and nothing where it
// can't cost anything.
func (r Reading) lastCopiesSaid() string {
	n := r.StoppedWritesLast
	if n == 0 {
		return ""
	}
	one := func(one, more string) string {
		if n == 1 {
			return one
		}
		return more
	}
	is := one(" may be the last whole one", " may be the last whole ones")
	if r.StoppedWritesLastKnown {
		is = one(" is the last whole one", " are the last whole ones")
	}
	said := ". Its " + one("copy", "copies") + " of " + words.Count(n, "stream", "streams") + is +
		", so crewlet fleet restart refuses this node: what only it holds can be lost as soon as it starts"
	switch {
	case r.StoppedWritesStays:
		said += ". Nobody had it keep its changed settings, and it stays on them for that"
	case !r.StoppedWritesBackBy.IsZero():
		said += ". Nobody had it keep its changed settings, so it restarts by itself at " +
			r.StoppedWritesBackBy.UTC().Format(time.TimeOnly) + " UTC at the latest all the same"
	}
	return said
}

// EvaluateLocal reports every [LocalKinds] alarm currently true, in the
// table's own order: the table as a node running no state log evaluates it,
// over a reading holding only what that node measures of itself.
//
// ONLY THOSE RULES, never the whole table over a partial reading: a node
// without a state log cannot say anything of a log, and a rule whose inputs
// it leaves at zero is a rule it has not judged, not one it judged quiet.
func EvaluateLocal(r Reading) []Alarm {
	var out []Alarm
	for _, rule := range table {
		if !rule.local {
			continue
		}
		if a, firing := rule.judge(r); firing {
			out = append(out, a)
		}
	}
	return out
}

// judge is a node-wide rule over r: its stays condition while it is up
// ([Reading.Up]), else its fires condition.
func (rule rule) judge(r Reading) (Alarm, bool) {
	if rule.silent(r) {
		return Alarm{}, false
	}
	judge := rule.fires
	if rule.stays != nil && slices.Contains(r.Up, rule.kind) {
		judge = rule.stays
	}
	detail, firing := judge(r)
	if !firing {
		return Alarm{}, false
	}
	return rule.alarm(r, detail), true
}

// evaluateEntries is a per-entry rule over every row it judges: one alarm
// listing the entries it holds for, ordered by key, leading with the
// longest-standing entry's detail (the earliest Since, ties to the lower key).
func (rule rule) evaluateEntries(r Reading) (Alarm, bool) {
	if rule.silent(r) {
		return Alarm{}, false
	}
	entries := rule.each.holds(r)
	if len(entries) == 0 {
		return Alarm{}, false
	}
	slices.SortFunc(entries, func(a, b AlarmEntry) int { return strings.Compare(a.Key, b.Key) })
	lead := entries[0]
	for _, e := range entries[1:] {
		if e.Since.Before(lead.Since) {
			lead = e
		}
	}
	alarm := rule.alarm(r, lead.Detail)
	alarm.Entries = entries
	return alarm, true
}

// alarm is the rule's alarm over r with its detail, in the table's words.
func (rule rule) alarm(r Reading, detail string) Alarm {
	remedy := rule.remedy
	if rule.onNode != nil {
		remedy += prefixed(" ", rule.onNode(r))
	}
	return Alarm{Kind: rule.kind, Title: rule.title, Person: rule.person, Detail: detail, Remedy: remedy}
}

// AlarmRef names the instances of a kind an evaluation could not judge: of a
// per-entry one an entry's, or every entry's where Entry is empty; of a per-log
// one Domain's log's.
type AlarmRef struct {
	Kind   Kind
	Entry  string
	Domain string
}

// Unjudged is every instance r cannot judge, which [Tracker.Observe] keeps as it
// stands rather than clearing: a kind whose rows r did not gather at all, a row a
// rule cannot read ([MCPServerCondition.ChangesUnread]) or not judge yet
// ([NodeCondition.unheard]), and one whose source didn't answer ([rule.from]), or
// answered for a part of it alone ([rule.partly]). A source unread, at a boot or a
// stop too, is not a condition cleared, so a standing alarm is not raised again after it.
func Unjudged(r Reading) []AlarmRef {
	var out []AlarmRef
	for _, rule := range table {
		if rule.silent(r) {
			out = append(out, AlarmRef{Kind: rule.kind})
			continue
		}
		if rule.each == nil && rule.lacks(r) || rule.unread != nil && rule.unread(r) {
			out = append(out, AlarmRef{Kind: rule.kind})
		}
		if rule.each == nil {
			continue
		}
		for _, entry := range rule.each.unjudged(r) {
			out = append(out, AlarmRef{Kind: rule.kind, Entry: entry})
		}
	}
	return out
}

// Frac is a measured fraction, for the two Reading fields whose zero value is
// a real and alarming measurement rather than an absent one.
func Frac(v float64) *float64 { return &v }

// PerDay is a measured daily byte count, for [Reading.LogBytesPerDay], whose zero
// is a real, benign measurement.
func PerDay(v uint64) *uint64 { return &v }

// PerLogKinds is every alarm evaluated once per log rather than once per node,
// in table order: these list the logs they stand on ([Alarm.Domains]) and write
// a pair of log lines per log ([Tracker]), counting once on the health envelope
// and the gauge.
func PerLogKinds() []Kind {
	var out []Kind
	for _, rule := range table {
		if rule.perLog {
			out = append(out, rule.kind)
		}
	}
	return out
}

// LocalKinds is every alarm a node judges from its own measures alone, in
// table order: the kinds a node running no state log evaluates on its own
// table ([EvaluateLocal]), and every data node beside the rest.
func LocalKinds() []Kind {
	return kindsWhere(func(r rule) bool { return r.local })
}

// EnvironmentKinds is every alarm about a state of the machine or of the fleet's
// shared parts, in table order: what fails beside one may be its doing.
func EnvironmentKinds() []Kind {
	return kindsWhere(func(r rule) bool { return r.environment })
}

// Halts reports whether work stands still under kind until a person ends it.
func Halts(kind Kind) bool {
	return slices.Contains(kindsWhere(func(r rule) bool { return r.halts }), kind)
}

// Known reports whether kind's own words say all there is to know of it: the one step
// that ends it, a person's, or that nothing need be done.
func Known(kind Kind) bool {
	return slices.Contains(kindsWhere(func(r rule) bool { return r.known }), kind)
}

// Explains reports whether the line at error named event is put down to kind while it
// stands, and for [ExplainsFor] after: any line of the node it stands on (here) for an
// environment kind, and the lines a kind is made of wherever they are logged.
func Explains(kind Kind, event string, here bool) bool {
	return slices.Contains(kindsWhere(func(r rule) bool {
		return r.environment && here || slices.Contains(r.explains, event)
	}), kind)
}

// kindsWhere is the table's kinds whose rule holds, in table order.
func kindsWhere(holds func(rule) bool) []Kind {
	var out []Kind
	for _, rule := range table {
		if holds(rule) {
			out = append(out, rule.kind)
		}
	}
	return out
}

// Age is a measured age, for [Reading.BackupAge], whose zero is a real,
// reassuring measurement.
func Age(d time.Duration) *time.Duration { return &d }

// Kinds is every alarm this engine can raise, sorted. For the reference doc
// and for a surface that renders a row per kind.
func Kinds() []Kind {
	out := make([]Kind, 0, len(table))
	for _, rule := range table {
		out = append(out, rule.kind)
	}
	slices.Sort(out)
	return out
}

// PersonWords is kind's [Alarm.Title] and [Alarm.Person], and false for a kind
// this build does not raise: for a surface that names an alarm by its kind
// alone, such as a node's heartbeat marks.
func PersonWords(kind Kind) (title, person string, ok bool) {
	for _, rule := range table {
		if rule.kind == kind {
			return rule.title, rule.person, true
		}
	}
	return "", "", false
}

// Spoken is a duration as a person reads it ("45s", "2m 5s", "22h 33m"), for a
// sentence outside this package that states one. It is the dashboard's own
// spelling (`fmtDuration`, lib/format.ts), so a figure and the sentence beside
// it agree. Never a bare count of seconds.
func Spoken(d time.Duration) string { return spoken(d) }

// SpokenSpan is a span that may run to days in days and hours ("29d 23h") and
// any shorter one as [Spoken] says it: a dead letter's age and time left, so
// the alarm and `crewlet feeds dead-letters` say one entry alike.
func SpokenSpan(d time.Duration) string { return spokenSpan(d) }

// SpokenWait is a wait a person is told to sit out ("retry in about 22h 33m"):
// the largest two units, rounded up at every magnitude, so a reader who comes
// back when told is not refused again ([Spoken] rounds to nearest, which sends
// "4m" said of four and a half back early). The dashboard says a wait by the
// same rule (`fmtWait`, dashboard/src/lib/format.ts). Never under a second.
func SpokenWait(d time.Duration) string {
	secs := int64((d + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := (secs + 59) / 60
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	if hours := mins / 60; hours < 24 {
		if mins%60 == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh %dm", hours, mins%60)
	}
	hours := (mins + 59) / 60
	if hours%24 == 0 {
		return fmt.Sprintf("%dd", hours/24)
	}
	return fmt.Sprintf("%dd %dh", hours/24, hours%24)
}

// spoken is a duration as an operator reads it, not `time.Duration.String`
// ("85h58m0s", hundredths nobody measured to): the dashboard's convention
// (`fmtDuration`, lib/format.ts), two fields at most and none that is zero:
// "340ms", "1.2s", "2m", "1m 2s", "2h 3m", "24h".
func spoken(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	pair := func(a int64, au string, b int64, bu string) string {
		if b == 0 {
			return fmt.Sprintf("%d%s", a, au)
		}
		return fmt.Sprintf("%d%s %d%s", a, au, b, bu)
	}
	// Each magnitude rounds at its own grain and carries up: 999.6ms is "1s",
	// not "1000ms".
	if ms := d.Round(time.Millisecond).Milliseconds(); ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if tenths := d.Round(100 * time.Millisecond); tenths < 10*time.Second {
		// A tenth, where a tenth still means something.
		return strings.TrimSuffix(fmt.Sprintf("%.1f", tenths.Seconds()), ".0") + "s"
	}
	secs := int64(d.Round(time.Second) / time.Second)
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	if secs < 3600 {
		return pair(secs/60, "m", secs%60, "s")
	}
	mins := int64(d.Round(time.Minute) / time.Minute)
	return pair(mins/60, "h", mins%60, "m")
}

// magnitude is a signed duration's size, for a rule that fires on a clock
// ahead and a clock behind alike.
func magnitude(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// clockSide says which side of a reference clock a signed offset stands on, as
// a sentence reads it before the reference: positive is ahead.
func clockSide(d time.Duration) string {
	if d < 0 {
		return "behind"
	}
	return "ahead of"
}

// fleetClock names the fleet's clock a `clock_skew` measure stands against:
// the median of the data nodes' clocks the position register holds a recent
// row of, which with one node is that node's own, or, apart from them, the
// one data node's.
func fleetClock(nodes int, apart bool) string {
	if apart {
		if nodes == 1 {
			return "the fleet's clock (its one data node's)"
		}
		return fmt.Sprintf("the fleet's clock (the median of %d data nodes')", nodes)
	}
	if nodes <= 1 {
		return "the fleet's clock (this node's own: the register holds no other data " +
			"node's recent row)"
	}
	return fmt.Sprintf("the fleet's clock (the median of %d data nodes')", nodes)
}

// BytesSaid is a size in the units an operator's disk is sold in.
func BytesSaid(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for size := n / unit; size >= unit; size /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// ceilingField names the setting of the log's ceiling at the end of a detail, where the reading has it: the remedy is one
// sentence for every log, and that is what differs.
func (r Reading) ceilingField() string {
	if r.LogCeilingField == "" {
		return ""
	}
	return fmt.Sprintf("; its ceiling is `%s`", r.LogCeilingField)
}

// CeilingShort is why a log that takes in perDay bytes a day lacks the room for keeps of them in a ceiling of maxBytes, false
// where it has it.
func CeilingShort(perDay, maxBytes uint64, keeps time.Duration) (string, bool) {
	need := float64(perDay) * keeps.Hours() / 24
	if need <= float64(maxBytes) {
		return "", false
	}
	holds := time.Duration(float64(maxBytes) / float64(perDay) * float64(24*time.Hour))
	return fmt.Sprintf("at the %s a day this log took in over the last day, a ceiling of %s holds %s of records, and the "+
		"trim keeps %s", BytesSaid(int64(perDay)), BytesSaid(int64(maxBytes)), spoken(holds), spoken(keeps)), true
}

// prefixed is text after before, or nothing where text is empty.
func prefixed(before, text string) string {
	if text == "" {
		return ""
	}
	return before + text
}
