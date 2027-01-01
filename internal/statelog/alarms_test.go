package statelog_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// EVERY ALARM FIRES, and every alarm is silent on a healthy node.
//
// Both halves matter and the second is the one that gets lost. An alarm table
// is only useful if a firing row means something, and a condition that is
// true on a node with nothing wrong — the plan's own dashboard tint, lit on
// every row always because its threshold was one apply linger — teaches an
// operator to ignore the whole surface.
//
// So each kind is driven twice: once with the reading that must raise it, and
// once against the zero reading, which is a node that measured nothing and
// must alarm about nothing.
func TestEveryAlarmFiresOnItsConditionAndOnNothingElse(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kind    statelog.Kind
		reading statelog.Reading
		says    string
	}{
		"a node behind the log": {
			statelog.KindApplyLag,
			statelog.Reading{ApplyLag: 2 * time.Minute},
			"2m behind",
		},
		"a log this node stopped applying": {
			statelog.KindLogStopped,
			statelog.Reading{Stopped: &statelog.Halt{Cause: statelog.StopNewerBuild,
				At: statelog.Position{Stream: "CREWLET_TRACKER_LOG", Generation: 1, Seq: 42}}},
			"applies nothing past CREWLET_TRACKER_LOG@1:42",
		},
		"a log that ends below this node's rows": {
			statelog.KindLogTruncated,
			statelog.Reading{Rewound: &statelog.Rewind{Self: "node-a", Node: "node-a", Ahead: true,
				At:   statelog.Position{Stream: "CREWLET_TRACKER_LOG", Generation: 1, Seq: 120},
				Last: 90, For: 2 * time.Minute}},
			"CREWLET_TRACKER_LOG ends at 90 and this node, node-a, has rows up to 120",
		},
		"reads refused for something other than lag": {
			statelog.KindReadRefusals,
			statelog.Reading{Refused: statelog.RefusedRun{Level: statelog.ReadLinearizable,
				Code: statelog.RefuseStoreUnreadable, Count: 3, First: reportAt, Last: reportAt.Add(time.Minute)}},
			"3 `linearizable` reads of this log have been refused since",
		},
		"a barrier spending a quarter of the read budget": {
			statelog.KindBarrierSlow,
			statelog.Reading{BarrierP95: time.Second},
			"read barrier",
		},
		"a log near its ceiling": {
			statelog.KindLogHeadroom,
			statelog.Reading{HeadroomFraction: statelog.Frac(0.05), LogCeilingField: "stream.chat_log_max_bytes"},
			"5% of the log's byte ceiling for ordinary writes is left; its ceiling is `stream.chat_log_max_bytes`",
		},
		"a backup past the policy": {
			statelog.KindBackupAge,
			statelog.Reading{
				BackupAge:    statelog.Age(30 * time.Hour),
				BackupMaxAge: 24 * time.Hour,
			},
			"30h old",
		},
		"no backup at all": {
			statelog.KindBackupAge,
			statelog.Reading{BackupMaxAge: 24 * time.Hour},
			"no verified backup has been recorded",
		},
		// THE TERM IS NOT THE MEASUREMENT: it rides on the log the alarm
		// stands on (AlarmDomain.Term), and the sentence says how long and
		// what the block is keeping.
		"a trim blocked past its window, keeping what a working one removes": {
			statelog.KindTrimBlocked,
			statelog.Reading{
				TrimBlockedFor: 8 * 24 * time.Hour, TrimBlockedBy: "snapshot_floor",
				TrimPastWindow: 1200, ReplayWindow: 7 * 24 * time.Hour,
			},
			"has not advanced for 192h, and the log is keeping up to 1200 record(s)",
		},
		"a deferral past the grace": {
			statelog.KindDeferredOld,
			statelog.Reading{DeferredAge: 31 * time.Minute,
				DeferredRecord: "at CREWLET_TRACKER_LOG@1:42"},
			"(at CREWLET_TRACKER_LOG@1:42) has been held for 31m, past the 30m " +
				"deferral grace, at which this node's copy of this log goes out of service",
		},
		"a floor nobody can read": {
			statelog.KindFloorUnknown,
			statelog.Reading{FloorUnknownFor: 2 * time.Minute,
				FloorUnknownCause: "coordination unreachable"},
			"unreadable here for 2m: coordination unreachable",
		},
		"a slow search": {
			statelog.KindSearchSlow,
			statelog.Reading{SearchP95: 3 * time.Second},
			"interactive search",
		},
		"search over part of the corpus": {
			statelog.KindSearchScoped,
			statelog.Reading{SearchScopedFraction: 0.1},
			"part of the",
		},
		"fleet history missing a node": {
			statelog.KindHistoryPartial,
			statelog.Reading{HistoryPartialFraction: 0.25},
			"25% of fleet history reads",
		},
		"a gated record": {
			statelog.KindRecordsGated,
			statelog.Reading{RecordsGated: 1},
			"apply gate",
		},
		"a malformed record": {
			statelog.KindRecordsMalformed,
			statelog.Reading{RecordsMalformed: 1},
			"malformed record",
		},
		"a change record no build can read": {
			statelog.KindFeedUnreadable,
			statelog.Reading{FeedUnreadable: 3},
			"could not be translated",
		},
		"a delivery the inbound group never handled": {
			statelog.KindInboundDeadLettered,
			statelog.Reading{InboundDeadLetters: []statelog.FeedDeadLetter{
				{Age: time.Hour, ExpiresIn: 29*24*time.Hour + 23*time.Hour}}},
			"the notification service's inbound group holds 1 delivery(ies) no node handled",
		},
		"a change feed down past the stall grace": {
			statelog.KindFeedStopped,
			statelog.Reading{FeedsDown: []statelog.FeedOutage{{Source: "chat",
				For: 3 * time.Minute, Failures: 7,
				Cause: "changefeed: read the chat feed: nats: no heartbeat received"}}},
			"the chat change feed has held no consumer for 3m, after 7 failed " +
				"attempt(s), the latest: changefeed: read the chat feed: nats: no " +
				"heartbeat received",
		},
		"a volume with no room for a second copy": {
			statelog.KindVolumeLow,
			statelog.Reading{FreeBytes: 1 << 30, StoreBytes: 4 << 30, StoreVolume: "/var/lib/crewlet"},
			"1.0 GiB free on the volume holding /var/lib/crewlet",
		},
		"a store volume nobody can measure": {
			statelog.KindVolumeLow,
			statelog.Reading{StoreVolumeUnmeasured: "measure the free space on /mnt/estate: input/output error"},
			"/mnt/estate",
		},
		// ROOM FOR A SECOND COPY AND ITS TENTH — 5 GiB against 4.4 — IS NOT
		// ROOM when the copy holds back 2 GiB of log on the same volume.
		"a volume with room for a second copy and not for the log a copy holds back": {
			statelog.KindVolumeLow,
			statelog.Reading{FreeBytes: 5 << 30, StoreBytes: 4 << 30, CopyHeldBytes: 2 << 30,
				StoreVolume: "/var/lib/crewlet"},
			"and for the 2.0 GiB of write-ahead log a copy holds back there while it runs",
		},
		"a write-ahead log nothing is checkpointing": {
			statelog.KindWALLarge,
			statelog.Reading{WALBytes: 2 << 30},
			"write-ahead log is 2.0 GiB",
		},
		"a write-ahead log a copy is holding": {
			statelog.KindWALLarge,
			statelog.Reading{WALBytes: 2 << 30, WALFile: "crewlet-replicated.db",
				WALCopy: "/var/lib/crewlet/snapshots/snapshot.part.db", WALCopyFor: 7 * time.Minute},
			"the write-ahead log beside crewlet-replicated.db is 2.0 GiB, held there for 7m by a " +
				"copy to /var/lib/crewlet/snapshots/snapshot.part.db, which folds it back in when it ends",
		},
		"a harness whose largest resumed session the node has no room for": {
			statelog.KindBoxLineShort,
			statelog.Reading{BoxLineHarness: "claude-code", BoxLine: 2 << 30, BoxLineMost: 2737 << 20,
				BoxLineResumes: 180 << 20},
			"claude-code resumes a session at up to 2.7 GiB",
		},
		"a run waiting past the threshold for memory and processors": {
			statelog.KindBoxRoomHeld,
			statelog.Reading{BoxRoomHeld: 2, BoxRoomHeldSeat: "swe", BoxRoomHeldFor: 25 * time.Minute,
				BoxRoomLacksMemory: 3 << 29, BoxRoomLacksCPU: 251},
			"2 run(s) wait for room on this node, swe's for 25m, past 10m: the first in line is short of " +
				"1.5 GiB of memory and 0.26 cores",
		},
		"agents waiting past the threshold for the boxes' quota": {
			statelog.KindBoxQuotaHeld,
			statelog.Reading{BoxQuotaHeld: 2, BoxQuotaHeldSeat: "swe", BoxQuotaHeldFor: 25 * time.Minute,
				BoxQuotaLacks: "1 in pods and 0.5 in requests.cpu"},
			"past 10m: the first in line is short of 1 in pods and 0.5 in requests.cpu",
		},
		"a held run's reports turned away for a check interval": {
			statelog.KindRunHoldTurnedAway,
			statelog.Reading{HoldsTurnedAway: 2, HoldsTurnedAwaySeat: "swe", HoldsTurnedAwayFor: 150 * time.Minute},
			"2 run(s) held open have had every report turned away for a whole check interval, swe's none taken for",
		},
		"a conversation waiting past the threshold for its box": {
			statelog.KindSealedBoxWaits,
			statelog.Reading{SealedBoxWaits: 2, SealedBoxSeat: "swe", SealedBoxFor: 25 * time.Minute,
				SealedBoxWhy: "the object store gave none of the sealed box"},
			"2 conversation(s) of this node's agents wait for their box, swe's for 25m, past 10m; " +
				"what was found last: the object store gave none of the sealed box",
		},
		"kept boxes waiting past the threshold for their seal": {
			statelog.KindSealedBoxWaits,
			statelog.Reading{SealsPutOff: 3, SealsPutOffSeat: "swe", SealsPutOffFor: 25 * time.Minute,
				SealsPutOffWhy: "its home could not be stored"},
			"3 box(es) of this node wait to be sealed to make room, the oldest swe's, for 25m, past 10m; " +
				"what failed last: its home could not be stored",
		},
		"sign-ins the issuer refuses to confirm": {
			statelog.KindIssuerUnconfirmed,
			statelog.Reading{IssuerSignIns: 5, IssuerUnanswered: 2, IssuerRefusal: "invalid_client"},
			"the issuer hasn't confirmed 2 of 5 sign-in(s) for over an hour; it last refused with invalid_client",
		},
		"sign-ins no node asks the issuer about": {
			statelog.KindIssuerUnconfirmed,
			statelog.Reading{IssuerWaiting: 2},
			"no node has got through the sign-ins for over an hour, and 2 went unconfirmed as long, so their " +
				"sessions will be answered 503",
		},
		"sign-ins no node asks about while the store takes no write": {
			statelog.KindIssuerUnconfirmed,
			statelog.Reading{IssuerSignIns: 5, IssuerUnanswered: 4, IssuerWaiting: 5, IssuerUnkept: 1},
			"no node has got through the sign-ins for over an hour, and 5 went unconfirmed as long, so their " +
				"sessions will be answered 503; the coordination store takes no write of 1 answer(s) of the issuer's, and nobody else " +
				"is asked about until it does; the issuer hasn't confirmed 4 of 5 sign-in(s) for over an hour",
		},
		"answers of the issuer's that the store doesn't take": {
			statelog.KindIssuerUnconfirmed,
			statelog.Reading{IssuerSignIns: 5, IssuerUnanswered: 4, IssuerUnkept: 1},
			"the issuer hasn't confirmed 4 of 5 sign-in(s) for over an hour; the coordination store takes no " +
				"write of 1 answer(s) of the issuer's, and nobody else is asked about until it does",
		},
		"sign-ins the issuer gave no refresh token with": {
			statelog.KindIssuerUnconfirmed,
			statelog.Reading{IssuerSignIns: 3, IssuerUnasked: 3},
			"3 of 3 sign-in(s) can't be asked about, since the issuer gave no refresh token, it could not be " +
				"kept or they are another issuer's: set `api.auth.oidc.offline_access: true` if the issuer gives one only then",
		},
		"sign-ins with no refresh token though offline access is asked": {
			statelog.KindIssuerUnconfirmed,
			statelog.Reading{IssuerSignIns: 3, IssuerUnasked: 1, IssuerOffline: true},
			"another issuer's: `api.auth.oidc.offline_access` is on, so let the issuer give this client one",
		},
		"capped runs' counts past the readings' budget": {
			statelog.KindReadingCountsOver,
			statelog.Reading{ReadingCounts: 3, ReadingCountsHeld: 180 << 20, ReadingBudget: 100 << 20},
			"the counts of 3 capped run(s) hold 180.0 MiB, past the 100.0 MiB budget",
		},
		"a pool every reader queues on": {
			statelog.KindPoolStarved,
			statelog.Reading{PoolWaitP95: 200 * time.Millisecond},
			"to acquire",
		},
		"a read rate the sizing did not assume": {
			statelog.KindCensusDrift,
			statelog.Reading{LinearizableReads: 5000, LinearizableReadsExpected: 1000},
			"5000 linearizable reads a day against the 1000 this log was sized for",
		},
		"a barrier on a log whose domain declares no read": {
			// A DECLARED ZERO IS A CENSUS, and its first barrier is a
			// reader nobody counted in the log's ceiling.
			statelog.KindCensusDrift,
			statelog.Reading{LinearizableReads: 1},
			"1 linearizable reads a day against the 0 this log was sized for",
		},
		"files the object store lost, damaged or will not answer for": {
			statelog.KindObjectsMissing,
			statelog.Reading{ObjectsMissing: 2},
			"2 file(s) are missing from the object store, damaged in it, or not answered for by it",
		},
		"another company's collector in the object store": {
			statelog.KindObjectStoreShared,
			statelog.Reading{ObjectsBeside: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)},
			"another company's collector works in this company's object store, and was last there at 2026-09-01T12:00:00Z",
		},
		"what the files left behind and nobody can delete": {
			statelog.KindFilesLeftBehind,
			statelog.Reading{FilesLeftFor: 30 * time.Hour, FilesLeftBytes: 5 << 30, FilesLeftWaits: "only a newer build can read what 2 uploads left there"},
			"what the company's files left in the broker's own bucket (5.0 GiB) is still there, 30h past its time: only a newer build " +
				"can read what 2 uploads left there",
		},
		"repositories a Gitlet node's memory cannot index": {
			statelog.KindCodeMaintenanceRefused,
			statelog.Reading{CodeMaintenanceRefused: 2, CodeMaintenanceLargest: 19 << 30,
				CodeMaintenanceBudget: 1 << 30},
			"2 repository(ies) on this node are served without a bitmap: the largest's needs about " +
				"19.0 GiB, and the node can give its background work 1.0 GiB",
		},
		"repositories a maintainer has not compacted to under the pack bound": {
			statelog.KindCodeCompactionBehind,
			statelog.Reading{CodeCompactionBehind: 2, CodeCompactionBehindLargest: 2_051,
				CodeCompactionBehindRepo: "web"},
			"2 repository(ies) this node maintains hold the most live packs a repository may — the most, " +
				"web, holds 2051",
		},
		"proposals a committer could not hold or reach in time": {
			statelog.KindCodeCommitBusy,
			statelog.Reading{CodeCommitBusy: 4, CodeCommitBusyRepo: "web", CodeCommitBusyOfRepo: 3,
				CodeCommitBusyNode: 1, CodeCommitBusyWaited: 2},
			"4 proposal(s) were refused busy in the last 15m because this node's committer could not hold " +
				"them or reach them in time — 3 for web alone, 1 at the node's whole bound across its " +
				"repositories, 2 after waiting in the queue until their asker could wait no longer",
		},
		"queued checks past their own timeouts": {
			statelog.KindCodeChecksBacklog,
			statelog.Reading{CodeChecksBacklog: 2, CodeChecksBacklogOldest: 2 * time.Hour,
				CodeChecksBacklogCheck: "web@111111111111 for main: unit (attempt 1)"},
			"2 queued check attempt(s) have waited for a runner longer than their own timeout — the " +
				"longest of those counted, web@111111111111 for main: unit (attempt 1), for 2h",
		},
		"more queued checks past their own timeouts than a reading counts": {
			statelog.KindCodeChecksBacklog,
			statelog.Reading{CodeChecksBacklog: 1024, CodeChecksBacklogMore: true,
				CodeChecksBacklogOldest: 3 * time.Hour,
				CodeChecksBacklogCheck:  "web@111111111111 for main: lint (attempt 2)"},
			"more than 1024 queued check attempt(s) have waited for a runner longer than their own timeout — " +
				"the longest of those counted, web@111111111111 for main: lint (attempt 2), for 3h",
		},
		"merge queues asked past their own capacity": {
			statelog.KindCodeMergeRateOver,
			statelog.Reading{CodeMergeRateOver: 1, CodeMergeRateOverTarget: "main of web",
				CodeMergeRateOverAsked: 140, CodeMergeRateOverCapacity: 96,
				CodeMergeRateOverRound: 10 * time.Minute, CodeMergeRateWindow: time.Hour},
			"1 merge queue(s) this node is home to were asked to land more changes in the last 1h than they " +
				"can land in it — the furthest, main of web, 140 enqueue(s) against 96 at its mean round of 10m",
		},
		"repositories setting refs fast enough to reach the bound within the window": {
			statelog.KindCodeRefsNearLimit,
			statelog.Reading{CodeRefsNearLimit: 1, CodeRefsNearLimitRepo: "web", CodeRefsNearLimitLive: 60_000,
				CodeRefsNearLimitRecent: 45_000, CodeRefsLimit: 100_000, CodeRefsWindow: 14 * 24 * time.Hour},
			"1 repository(ies) set refs so fast that they reach the 100000-ref bound within 14 days unless refs " +
				"are deleted (the most: web, 60000 live and 45000 set in the last 14 days); a create at the " +
				"bound is refused repo_refs",
		},
		// ONE mirror fires it: the home judged it at the mirror's own
		// promise, so the rule fires at any count (ADR-0015).
		"a mirror not brought level within its refresh": {
			statelog.KindCodeMirrorFailing,
			statelog.Reading{CodeMirrorFailing: 1, CodeMirrorFailingRepo: "web",
				CodeMirrorFailingFor: 40 * time.Minute},
			"1 mirror(s) of repositories this node is home to have not been brought level for longer than " +
				"their refresh (the longest: web, 40m)",
		},
		// ONE copy fires it: the cache judged it at the repair that ended
		// nothing, so the rule fires at any count (ADR-0015).
		"a repository copy no repair made whole": {
			statelog.KindCodeCopyDamaged,
			statelog.Reading{CodeCopiesDamaged: 1,
				CodeCopiesDamagedSaid: "web (the object store could not be read; being repaired now)"},
			"1 repository copy(ies) on this node are damaged and not repaired: web (the object store could " +
				"not be read; being repaired now)",
		},
		// ONE run fires it: the sandbox judged its failure at the
		// classification the give-up reads, so the rule fires at any count.
		"a finished job's resume waiting for an operator": {
			statelog.KindExecutorResumeBlocked,
			statelog.Reading{ExecutorResumesBlocked: 1, ExecutorResumeBlockedSeat: "swe",
				ExecutorResumeBlockedNode: "sat-1", ExecutorResumeBlockedKind: "disk_full",
				ExecutorResumeBlockedFor: 40 * time.Minute},
			"1 run(s) of seats finished their executor's job but cannot be resumed until an operator " +
				"clears a condition (the longest: swe's, held by sat-1, on disk_full, for 40m)",
		},
		// ONE run fires it: the sandbox counted the ten minutes.
		"a run that is over and can't be closed": {
			statelog.KindExecutorEndingWaits,
			statelog.Reading{ExecutorEndingsStuck: 1, ExecutorEndingStuckSeat: "swe",
				ExecutorEndingStuckNode: "sat-1", ExecutorEndingStuckFor: 40 * time.Minute,
				ExecutorEndingStuckError: "the executors' log did not answer"},
			"1 run(s) of seats are over but can't be closed, so their seats take no message (the longest: " +
				"swe's, held by sat-1, for 40m; its last try: the executors' log did not answer)",
		},
		"a service objective burning its budget": {
			statelog.KindObjectiveBurn,
			statelog.Reading{ObjectiveBurns: burning(objectives.ArtifactReady, 90, 10)},
			"artifact_ready is spending its error budget 20.0 times as fast as its " +
				"objective allows over the last 1h and 20.0 times over the last 5m " +
				"(the fast pair fires at 14.4)",
		},
		"an object bucket near its reservation": {
			statelog.KindObjectsBucketNearCeiling,
			statelog.Reading{ObjectsBucketBytes: 9 << 30, ObjectsBucketMaxBytes: 10 << 30},
			"holds 9.0 GiB of its 10.0 GiB reservation",
		},
		"the files of emails near the room they have": {
			statelog.KindEmailSpaceNearLimit,
			statelog.Reading{EmailSpace: []statelog.EmailSpace{{Bytes: 9 << 28, MaxBytes: 10 << 28},
				{Whose: "outsiders", Bytes: 2 << 28, MaxBytes: 8 << 28}, {Whose: "new writers", Bytes: 1 << 28, MaxBytes: 5 << 28}},
				EmailSpaceLargestBytes: 24 << 20, EmailSpaceLargestOf: "swe"},
			"take 2.2 GiB of the 2.5 GiB they may, those of outsiders 512.0 MiB of 2.0 GiB, those of new writers " +
				"256.0 MiB of 1.2 GiB; the largest takes 24.0 MiB and is an email of swe",
		},
		"an email of a listed system that was stopped": {
			statelog.KindEmailSystemStopped,
			statelog.Reading{EmailSystemsStopped: 2, EmailSystemStopped: "Bills"},
			`2 email(s) of systems or sites that the company listed were stopped in the last 24h, the newest of "Bills"`,
		},
		"a company whose mail server says no to itself": {
			statelog.KindEmailNotTaken,
			statelog.Reading{EmailShutFor: 7 * time.Minute, EmailShutWhy: "Another program has port 25 on this server."},
			"emails to the agents have not come in for 7m, though email is on. Another program has port 25 on this server.",
		},
		"a mail server behind a load balancer": {
			statelog.KindEmailNotTaken,
			statelog.Reading{EmailHiddenFor: 40 * time.Minute, EmailHidden: 12, EmailHiddenWhy: "They came from an address inside a network."},
			"this mail server has turned 12 connection(s) away for 40m, since nobody can tell whose they are. They came from an address inside a network.",
		},
		"a wall that does not hold": {
			statelog.KindEmailLockOpen,
			statelog.Reading{EmailLockOpen: "it could read a file (Linux 6.1.0)"},
			"since a process that does so got past its lock: it could read a file (Linux 6.1.0)",
		},
		"a mail server whose address changed": {
			statelog.KindEmailNotSent,
			statelog.Reading{EmailHeldBack: "The SPF entry doesn't list 203.0.113.7."},
			"sends none of the agents' emails. The SPF entry doesn't list 203.0.113.7.",
		},
		"emails that wait for a model": {
			statelog.KindEmailNotSent,
			statelog.Reading{EmailLateStep: "checks", EmailLateCount: 3, EmailLateFor: 45 * time.Minute,
				EmailLateWhy: "The model is at its usage limit."},
			"3 email(s) of the company wait for the check that lets them leave, the first of them for 45m. " +
				"The model is at its usage limit.",
		},
		"harness memory that waits near its bound": {
			statelog.KindHarnessMemoryHeldUp,
			statelog.Reading{HarnessMemoryWaits: 27, HarnessMemoryBytes: 2 << 20, HarnessMemoryMaxBytes: 64 << 20,
				HarnessMemoryOldest: 3 * time.Hour, HarnessMemorySeat: "swe", HarnessMemorySeatUsed: 27.0 / 32},
			"27 job(s)' harness memory waits to be applied, the oldest for 3h",
		},
		"harness memory that waits under a key no node holds": {
			statelog.KindHarnessMemoryHeldUp,
			statelog.Reading{HarnessMemoryWaits: 1, HarnessMemoryOldest: 25 * time.Hour, HarnessMemorySeat: "swe",
				HarnessMemoryMissingKey: "k-2026"},
			`Some of it is sealed under key "k-2026", which no node says it holds`,
		},
		"harness memory that waits and does not read": {
			statelog.KindHarnessMemoryHeldUp,
			statelog.Reading{HarnessMemoryUnread: 2, HarnessMemoryUnreadSeat: "swe"},
			"2 record(s) of harness memory waiting to be applied cannot be read, the first of seat swe",
		},
		"a setting of the whole fleet that some streams don't come to have": {
			statelog.KindFleetSettingWaits,
			statelog.Reading{FleetSettingsWaiting: []statelog.FleetSettingWaits{
				{Path: "stream.event_retention_hours", Want: "48 hours of events", Streams: 4, Done: 3, For: time.Minute},
				{Path: "stream.replicas", Want: "3 copies", Streams: 48, Done: 12, For: 40 * time.Minute, Waits: "node-c is away"}}},
			"12 of 48 streams have the 3 copies that stream.replicas asks for, and no more of them for 40m: node-c is away",
		},
		"a setting of the whole fleet that its one stream doesn't come to": {
			statelog.KindFleetSettingWaits,
			statelog.Reading{FleetSettingsWaiting: []statelog.FleetSettingWaits{{Path: "stream.chat_log_max_bytes", Want: "8 GiB",
				Streams: 1, For: 40 * time.Minute, Waits: "the broker has no room"}}},
			"stream.chat_log_max_bytes asks for 8 GiB, and for 40m its stream hasn't come to it: the broker has no room",
		},
		"the company's files that come no nearer to where they are to be": {
			statelog.KindFleetSettingWaits,
			statelog.Reading{FleetSettingsWaiting: []statelog.FleetSettingWaits{{Path: "store.objects.backend", Want: "the bucket acme",
				Files: true, For: 40 * time.Minute, Waits: "node-c can't use s3:/acme/: no such bucket"}}},
			"the company's files are to be in the bucket acme, and for 40m they haven't come any nearer: node-c can't use s3:/acme/: " +
				"no such bucket",
		},
		"the next of the fleet's keys that a node can't open": {
			statelog.KindFleetKeyWaits,
			statelog.Reading{KeyWaitsFor: 40 * time.Minute, KeyWaits: `node-c needs the key called "k2" in its secrets.keys`},
			`the renewal of the fleet's own keys has waited for 40m: node-c needs the key called "k2" in its secrets.keys`,
		},
		"a file that names another store than the one the company's files are in": {
			statelog.KindFleetSettingNotSet,
			statelog.Reading{FleetSettingsNotSet: []statelog.FleetSettingNotSet{{Path: "store.objects.backend", File: "the bucket acme",
				Has: "the broker's own bucket", Files: true, Set: "store.objects.backend=s3 store.objects.s3.bucket=acme"}}},
			"names the bucket acme for the company's files, and they are in the broker's own bucket: `crewlet fleet set " +
				"store.objects.backend=s3 store.objects.s3.bucket=acme` moves them there",
		},
		"a file that asks for what the one stream doesn't have": {
			statelog.KindFleetSettingNotSet,
			statelog.Reading{FleetSettingsNotSet: []statelog.FleetSettingNotSet{{Path: "stream.chat_log_max_bytes", File: "8 GiB",
				Has: "4 GiB", With: 1, Streams: 1, Set: "stream.chat_log_max_bytes=8589934592"}}},
			"asks for 8 GiB with stream.chat_log_max_bytes, and its stream has 4 GiB: `crewlet fleet set " +
				"stream.chat_log_max_bytes=8589934592` sets it for the whole fleet",
		},
		"a file that asks for what nobody has set for the fleet": {
			statelog.KindFleetSettingNotSet,
			statelog.Reading{FleetSettingsNotSet: []statelog.FleetSettingNotSet{{Path: "stream.replicas", File: "3 copies",
				Has: "1 copy", With: 47, Streams: 48, Set: "stream.replicas=3"}}},
			"asks for 3 copies with stream.replicas, and 47 of the fleet's 48 streams have 1 copy: `crewlet fleet set " +
				"stream.replicas=3` sets it for all of them",
		},
		"streams whose copy here holds fewer messages than another member's": {
			statelog.KindStreamCopyShort,
			statelog.Reading{ShortCopies: 2, ShortCopyStream: "KV_crewlet_leases", ShortCopyMissing: 69,
				ShortCopyMember: "node-b", ShortCopyFor: 7 * time.Minute},
			"holds fewer messages of 2 stream(s) than another member's: KV_crewlet_leases lacks 69 " +
				"that node-b holds, for 7m",
		},
		"a short copy the node can't refill": {
			statelog.KindStreamCopyShort,
			statelog.Reading{ShortCopies: 1, ShortCopyStream: "KV_crewlet_leases", ShortCopyMissing: 69,
				ShortCopyMember: "node-b", ShortCopyWhole: []string{"node-b", "node-d"}, ShortCopyFor: 7 * time.Minute,
				ShortCopyRefill: "not refilled: member node-c is away"},
			`lacks 69 that node-b holds, for 7m; held whole by "node-b" and "node-d"; not refilled: member node-c is away`,
		},
		"a short copy after a power cut, where no other is proven": {
			statelog.KindStreamCopyShort,
			statelog.Reading{ShortCopies: 1, ShortCopyStream: "MAIL", ShortCopyMissing: 8,
				ShortCopyMember: "node-b", ShortCopyAlike: []string{"node-b", "node-c"}, ShortCopyFor: 7 * time.Minute,
				ShortCopyRefill: "not refilled: the volume has 100 MiB free, and a second copy beside the old one needs 1060"},
			`MAIL lacks 8 that node-b holds, for 7m; the copies of "node-b" and "node-c" are alike, and count as whole once ` +
				`none is short any more; not refilled: the volume has 100 MiB free`,
		},
		"a short copy whose stream takes no writes until a member is back": {
			statelog.KindStreamCopyShort,
			statelog.Reading{ShortCopies: 1, ShortCopyStream: "KV_crewlet_leases", ShortCopyMissing: 69,
				ShortCopyMember: "node-b", ShortCopyFor: 7 * time.Minute, ShortCopyHalt: ` while "node-c" can't be reached: start it`},
			`stream KV_crewlet_leases takes no writes while "node-c" can't be reached: start it; this node's broker holds fewer`,
		},
		"a stream of one copy this node's broker no longer writes": {
			statelog.KindStreamWritesStopped,
			statelog.Reading{StoppedWrites: 3, StoppedWritesStream: "KV_crewlet_leases", StoppedWritesCopies: 1},
			"no longer writes stream KV_crewlet_leases, and no other member has a copy: every write to it is " +
				"refused, and 2 more",
		},
		"a copy of a stream this node's broker no longer writes": {
			statelog.KindStreamWritesStopped,
			statelog.Reading{StoppedWrites: 1, StoppedWritesStream: "KV_crewlet_leases", StoppedWritesCopies: 3},
			"its copy of stream KV_crewlet_leases, one of 3: the stream goes on while most copies are written; " +
				"it writes again only once this node is restarted, with its volume well",
		},
		"what may be the last whole copy of a stream, which this node's broker no longer writes": {
			statelog.KindStreamWritesStopped,
			statelog.Reading{StoppedWrites: 1, StoppedWritesStream: "S", StoppedWritesCopies: 3, StoppedWritesLast: 1},
			"with its volume well. Its copy of 1 stream may be the last whole one, so crewlet fleet restart refuses this node: " +
				"what only it holds can be lost as soon as it starts",
		},
		"the last whole copies, on a node that would go back to its settings": {
			statelog.KindStreamWritesStopped,
			statelog.Reading{StoppedWrites: 2, StoppedWritesStream: "S", StoppedWritesCopies: 3, StoppedWritesLast: 2, StoppedWritesLastKnown: true,
				StoppedWritesStays: true, StoppedWritesBackBy: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)},
			"Its copies of 2 streams are the last whole ones, so crewlet fleet restart refuses this node: what only it holds can be lost " +
				"as soon as it starts. Nobody had it keep its changed settings, and it stays on them for that",
		},
		"what may be, on a node that goes back all the same": {
			statelog.KindStreamWritesStopped,
			statelog.Reading{StoppedWrites: 1, StoppedWritesAll: true, StoppedWritesLast: 2, StoppedWritesBackBy: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)},
			"Nobody had it keep its changed settings, so it restarts by itself at 12:00:00 UTC at the latest all the same",
		},
		"a consumer's position this node's broker no longer writes": {
			statelog.KindStreamWritesStopped,
			statelog.Reading{StoppedWrites: 1, StoppedWritesStream: "S", StoppedWritesConsumer: "c", StoppedWritesCopies: 3},
			"its copy of where consumer c of stream S stands",
		},
		"a broker whose list of streams is no longer written": {
			statelog.KindStreamWritesStopped, statelog.Reading{StoppedWrites: 1, StoppedWritesKept: `"node-c"'s broker gave no answer`},
			`its copy of the list of streams, and refuses nearly every request about streams and consumers for the whole fleet: ` +
				`turns stand still on every node, and no short copy is refilled. It can't step aside: "node-c"'s broker gave no answer`,
		},
		"a broker that stepped aside": {
			statelog.KindStreamWritesStopped, statelog.Reading{StoppedWrites: 1, StoppedWritesAll: true, StoppedWritesAside: true},
			"switched its streams off: the fleet goes on without it, with one copy fewer",
		},
		"a broker that switched its streams off": {
			statelog.KindStreamWritesStopped, statelog.Reading{StoppedWrites: 1, StoppedWritesAll: true},
			"switched all its streams off",
		},
		"a clock further from the fleet's than the deletions assume": {
			statelog.KindClockSkew,
			statelog.Reading{ClockSkew: time.Hour + time.Minute, ClockSkewNodes: 3,
				ClockSkewBound: time.Hour},
			"this node's clock runs 1h 1m ahead of the fleet's clock (the median of 3 data " +
				"nodes'), past the 1h",
		},
		"a ceiling smaller than the replay window at the measured rate": {
			statelog.KindLogCeilingShort,
			// 300 MiB a day for seven days is 2.05 GiB against a
			// 1 GiB ceiling: the log fills in under four days with
			// every trim term satisfied.
			statelog.Reading{
				LogBytesPerDay: statelog.PerDay(300 << 20), LogCeilingField: "stream.chat_log_max_bytes",
				LogMaxBytes: 1 << 30, ReplayWindow: 7 * 24 * time.Hour,
			},
			"a ceiling of 1.0 GiB holds 81h 55m of records, and the trim keeps 168h; its ceiling is " +
				"`stream.chat_log_max_bytes`",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := statelog.Evaluate(tc.reading)
			alarm, found := find(got, tc.kind)
			if !found {
				t.Fatalf("%s did not fire on its own condition; fired: %v",
					tc.kind, kindsOf(got))
			}
			if !strings.Contains(alarm.Detail, tc.says) {
				t.Errorf("detail = %q, want it to say %q — a name is not an "+
					"alarm, the measurement is", alarm.Detail, tc.says)
			}
			if alarm.Remedy == "" {
				t.Errorf("%s fires with no remedy: an operator is told something "+
					"is wrong and not what to do", tc.kind)
			}
			// AND NOTHING ELSE. One reading drives one condition, so a
			// second alarm here is a condition reading a field it does
			// not own or a threshold a zero value crosses.
			if len(got) != 1 {
				t.Errorf("one condition raised %v", kindsOf(got))
			}
		})
	}
}

// A LAUNCH SHORT OF PROCESSORS ALONE NAMES NOTHING ELSE, and one core as one: the table
// above holds that a detail says a thing, never where it ends.
//
// Mutations, each red: say "1 cores"; name the memory it is not short of.
func TestALaunchShortOfOneCoreSaysSo(t *testing.T) {
	t.Parallel()
	alarm, _ := find(statelog.Evaluate(statelog.Reading{BoxRoomHeld: 1, BoxRoomHeldSeat: "qa",
		BoxRoomHeldFor: time.Hour, BoxRoomLacksCPU: 1000}), statelog.KindBoxRoomHeld)
	if !strings.HasSuffix(alarm.Detail, "past 10m: the first in line is short of 1 core") {
		t.Errorf("detail = %q, want it to end with the one core the launch is short of", alarm.Detail)
	}
}

// A NODE WHOSE OWN BROKER OR EXECUTORS' LOG STOPPED RAISES THAT ALONE: every ending
// that fails there fails over it. What another node's endings wait for it still says.
//
// Mutation: drop either condition from the rule.
func TestARunThatCannotBeClosedIsNotRaisedBesideItsCause(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cause func(*statelog.Reading)
		want  bool
	}{
		"nothing else":              {func(*statelog.Reading) {}, true},
		"a stream takes no write":   {func(r *statelog.Reading) { r.StoppedWrites = 1 }, false},
		"the executors' log stands": {func(r *statelog.Reading) { r.ExecutorLogStopped = true }, false},
	} {
		r := statelog.Reading{ExecutorEndingsStuck: 2, ExecutorEndingStuckSeat: "swe",
			ExecutorEndingStuckNode: "n1", ExecutorEndingStuckFor: time.Hour}
		tc.cause(&r)
		if got := slices.Contains(kindsOf(statelog.Evaluate(r)), statelog.KindExecutorEndingWaits); got != tc.want {
			t.Errorf("%s: raised %v, want %v", name, got, tc.want)
		}
	}
}

// A HEALTHY NODE IS SILENT, and a node that measured NOTHING is a healthy
// node as far as this table is concerned.
//
// The zero reading is the shape a node with no search backend, no snapshot,
// no maintenance and no backup policy hands in — and every one of those is a
// real deployment rather than a fault. A condition that read a zero as "at
// the floor" would alarm on all of them permanently.
func TestAZeroReadingRaisesNothing(t *testing.T) {
	t.Parallel()
	if got := statelog.Evaluate(statelog.Reading{}); len(got) != 0 {
		t.Errorf("a node that measured nothing raised %v", kindsOf(got))
	}
	// AND A MEASURED ZERO IS THE OPPOSITE OF AN UNMEASURED ONE. This is
	// what the pointer is for: a full log and a node that has not looked
	// at its log are different facts, and a plain float64 gave them one
	// representation — the alarming one, on every node that measured
	// nothing.
	got := statelog.Evaluate(statelog.Reading{HeadroomFraction: statelog.Frac(0)})
	if len(got) != 1 || got[0].Kind != statelog.KindLogHeadroom {
		t.Errorf("a measured zero raised %v, want the headroom alarm", kindsOf(got))
	}
}

// EVERY PERCENTILE ALARM IS DECIDED AT A HISTOGRAM BOUNDARY.
//
// A histogram quantile is the upper boundary of the bucket it falls in
// ([metrics.Snapshot.Quantile]), so a percentile alarm is exact only where its
// budget is a boundary: a 500 ms budget over power-of-two boundaries fires for
// any p95 past 256 ms and says 512 ms. The budgets are FOUND, not listed: each duration field
// named for a percentile (…P95) is set alone and the largest duration raising
// nothing is bisected out, so a new or retuned alarm is held without a line here.
//
// Mutation: set a budget between two boundaries (PoolWaitAlarm to 150 ms), or
// take one out of the millisecond scale, and this fails.
func TestEveryPercentileAlarmIsDecidedAtABoundary(t *testing.T) {
	t.Parallel()
	bounds, ok := metrics.Bounds(metrics.UnitMilliseconds)
	if !ok {
		t.Fatalf("no histogram boundaries for %q, the unit every percentile here is read in",
			metrics.UnitMilliseconds)
	}
	reading := reflect.TypeFor[statelog.Reading]()
	var held []string
	for i := range reading.NumField() {
		field := reading.Field(i)
		if !strings.HasSuffix(field.Name, "P95") {
			continue
		}
		if field.Type != reflect.TypeFor[time.Duration]() {
			t.Errorf("Reading.%s is a %s, want a time.Duration read off a millisecond histogram", field.Name,
				field.Type)
			continue
		}
		raises := func(d time.Duration) bool {
			var r statelog.Reading
			reflect.ValueOf(&r).Elem().Field(i).SetInt(int64(d))
			return len(statelog.Evaluate(r)) > 0
		}
		quiet, loud := time.Duration(0), 24*time.Hour
		if raises(quiet) || !raises(loud) {
			t.Errorf("Reading.%s raises %v at zero and %v at %v: a percentile no alarm holds to a budget",
				field.Name, raises(quiet), raises(loud), loud)
			continue
		}
		for loud-quiet > 1 {
			if mid := quiet + (loud-quiet)/2; raises(mid) {
				loud = mid
			} else {
				quiet = mid
			}
		}
		budget := float64(quiet) / float64(time.Millisecond)
		if !slices.Contains(bounds, budget) {
			t.Errorf("Reading.%s's alarm fires past %v, which is no boundary of the %s histograms it is read "+
				"from (%v): it fires at the boundary above, for a percentile up to that much under its budget",
				field.Name, quiet, metrics.UnitMilliseconds, bounds)
		}
		held = append(held, field.Name)
	}
	if len(held) == 0 {
		t.Fatal("no percentile field in statelog.Reading: the gate's subject moved")
	}
	t.Logf("held %v to the %s boundaries", held, metrics.UnitMilliseconds)
}

// A NODE THAT HAS NEVER MEASURED ITS RATE DOES NOT ALARM — and that is the
// pointer, not a zero.
//
// `log_ceiling_short` compares a log's ceiling against `min_age` of its own
// measured intake. A node that has not measured (trim not ticked, log younger
// than the measured day, or compacted with no meaningful rate) means "no
// idea", and the rule must stay silent on all of them.
//
// The zero is the other half, and why the field is a pointer: a log that took
// in NOTHING yesterday is a measurement and must survive as a value, not
// collapse into "not measured".
func TestANodeThatHasNeverMeasuredItsRateDoesNotAlarm(t *testing.T) {
	t.Parallel()
	const ceiling = 1 << 30
	window := 7 * 24 * time.Hour

	never := statelog.Reading{LogMaxBytes: ceiling, ReplayWindow: window}
	if got := statelog.Evaluate(never); len(got) != 0 {
		t.Errorf("a node that has never measured its rate raised %v", kindsOf(got))
	}

	// A MEASURED ZERO IS A VALUE, and it is silent because a log that
	// takes in nothing holds any window — not because it was mistaken for
	// the absent one.
	idle := statelog.Reading{
		LogBytesPerDay: statelog.PerDay(0), LogMaxBytes: ceiling, ReplayWindow: window,
	}
	if got := statelog.Evaluate(idle); len(got) != 0 {
		t.Errorf("a log that took in nothing raised %v", kindsOf(got))
	}

	// THE CONTROL: the same ceiling and window with a MEASURED rate the
	// ceiling cannot hold does fire, so the silences above are the pointer
	// working and not a rule that can never fire.
	short := statelog.Reading{
		LogBytesPerDay: statelog.PerDay(ceiling / 3), LogMaxBytes: ceiling,
		ReplayWindow: window,
	}
	if _, fired := find(statelog.Evaluate(short), statelog.KindLogCeilingShort); !fired {
		t.Error("a third of the ceiling a day against a seven-day window did " +
			"not fire, so the silences above prove nothing")
	}

	// AND AT EXACTLY THE CEILING it is silent: the window fits, just, and
	// the headroom alarm is what speaks for a log that full. A second
	// threshold here would be a second opinion (ADR-0015).
	exact := statelog.Reading{
		LogBytesPerDay: statelog.PerDay(ceiling / 8), LogMaxBytes: ceiling,
		ReplayWindow: 8 * 24 * time.Hour,
	}
	if got := statelog.Evaluate(exact); len(got) != 0 {
		t.Errorf("a window that exactly fits raised %v", kindsOf(got))
	}

	// AN UNKNOWN CEILING IS NOT A SMALL ONE, for the headroom alarm's
	// reason: a measured rate against a ceiling nobody could read says
	// nothing about whether the window fits.
	unread := statelog.Reading{
		LogBytesPerDay: statelog.PerDay(ceiling), ReplayWindow: window,
	}
	if got := statelog.Evaluate(unread); len(got) != 0 {
		t.Errorf("a measured rate against an unread ceiling raised %v", kindsOf(got))
	}
}

// A BLOCKED TRIM ALARMS ONLY ONCE IT HAS KEPT SOMETHING A WORKING TRIM WOULD
// HAVE REMOVED, and not while every young fleet's trim is blocked.
//
// The form this replaced fired on the block itself. Every fresh deployment is
// blocked — on its first backup, on its first snapshot donors, on a log nobody
// has written to — so `trim_blocked` rose within one heartbeat of boot and held
// for days, and `crewlet retention status` exited non-zero on a fleet with
// nothing wrong. The rule now borrows its threshold from `min_age` (ADR-0015),
// the window the configuration already holds every sanctioned block under,
// plus the one tick a block's clearing takes to be seen; and it measures the
// other half, whether the log holds anything past that window at all.
func TestABlockedTrimAlarmsOnlyOnceItHasKeptARecordPastTheWindow(t *testing.T) {
	t.Parallel()
	window := 7 * 24 * time.Hour
	threshold := window + statelog.TrimInterval
	for name, tc := range map[string]struct {
		reading statelog.Reading
		want    bool
	}{
		// THE YOUNG-FLEET CONTROL: blocked since boot on its first
		// backup, for longer than the window by the clock — and holding
		// nothing past the window, because nothing in its log is that
		// old yet.
		"a young fleet blocked on its first backup": {statelog.Reading{
			TrimBlockedBy: "backup_floor", TrimBlockedFor: threshold + time.Hour,
			ReplayWindow: window}, false},
		// A LOG NOBODY WRITES TO is blocked for the life of the
		// deployment — every node sits at position zero — and keeps
		// nothing at all.
		"an empty log blocked for a quarter": {statelog.Reading{
			TrimBlockedBy: "applied", TrimBlockedFor: 90 * 24 * time.Hour,
			ReplayWindow: window}, false},
		// A SANCTIONED BLOCK ON A MATURE LOG: a joiner inside its rejoin
		// window keeps records past the window, and has not been doing
		// it for a window's worth.
		"a mature log blocked for a day": {statelog.Reading{
			TrimBlockedBy: "applied", TrimBlockedFor: 24 * time.Hour,
			TrimPastWindow: 5000, ReplayWindow: window}, false},
		"exactly the window and a tick": {statelog.Reading{
			TrimBlockedBy: "snapshot_floor", TrimBlockedFor: threshold,
			TrimPastWindow: 5000, ReplayWindow: window}, false},
		"a second past it": {statelog.Reading{
			TrimBlockedBy: "snapshot_floor", TrimBlockedFor: threshold + time.Second,
			TrimPastWindow: 5000, ReplayWindow: window}, true},
		// NO WINDOW, NO THRESHOLD: a reading with no replay window has
		// nothing to borrow, and a rule with nothing to borrow is silent
		// rather than firing at a tick.
		"no replay window": {statelog.Reading{
			TrimBlockedBy: "snapshot_floor", TrimBlockedFor: threshold + time.Hour,
			TrimPastWindow: 5000}, false},
		// AND A TRIM THAT IS NOT BLOCKED keeps records past the window
		// all the time — the age term binds last — without alarming.
		"not blocked": {statelog.Reading{
			TrimBlockedFor: threshold + time.Hour, TrimPastWindow: 5000,
			ReplayWindow: window}, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, fired := find(statelog.Evaluate(tc.reading), statelog.KindTrimBlocked)
			if fired != tc.want {
				t.Errorf("fired = %v, want %v", fired, tc.want)
			}
		})
	}
}

// THE CODE MAINTENANCE ALARM FIRES PAST THE NODE'S OWN BUDGET, never at a
// number of its own: the budget is what the git cache measured the node's
// memory to leave its background indexing, and a run AT it starts — so only
// an estimate past it is a repository refused. A node that serves no git
// measures nothing and must alarm about nothing, and a node whose lanes leave
// its maintenance nothing at all is the alarm, not the absence.
//
// Mutation: fire at the budget, or on any refused count without comparing,
// and a case below fails.
func TestTheCodeMaintenanceAlarmFiresPastTheNodesBudget(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		reading statelog.Reading
		fires   bool
	}{
		"an estimate at the budget": {statelog.Reading{
			CodeMaintenanceLargest: 1 << 30, CodeMaintenanceBudget: 1 << 30}, false},
		"an estimate a byte past it": {statelog.Reading{CodeMaintenanceRefused: 1,
			CodeMaintenanceLargest: 1<<30 + 1, CodeMaintenanceBudget: 1 << 30}, true},
		"a node that leaves its maintenance nothing": {statelog.Reading{CodeMaintenanceRefused: 1,
			CodeMaintenanceLargest: 320}, true},
		"a budget with nothing refused": {statelog.Reading{CodeMaintenanceBudget: 1 << 30}, false},
		"a node that serves no git":     {statelog.Reading{}, false},
	} {
		_, fired := find(statelog.Evaluate(c.reading), statelog.KindCodeMaintenanceRefused)
		if fired != c.fires {
			t.Errorf("%s: fired %v, want %v", name, fired, c.fires)
		}
	}
}

// THE COMPACTION-BEHIND ALARM BORROWS THE PACK BOUND, never a number of its
// own: the node's compactor counts the repositories it compacts that its
// listing found AT the bound the push decide refuses at (gitlet.MaxPacksPerRepo,
// a package this framework does not import), and the rule fires at any count —
// so a repository the compactor did not count, whatever its live packs, raises
// nothing here. The largest a reading carries is a figure for the detail, and
// a rule reading it against a threshold of its own — the pack count a
// compaction aims for, say — would raise a repository a node merges routinely.
//
// Mutation: fire on the largest's count past a threshold of the rule's own
// (fifty, the target), and the reading that counts nothing raises it.
func TestTheCompactionBehindAlarmBorrowsThePackBound(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		reading statelog.Reading
		fires   bool
	}{
		"one repository at the bound": {statelog.Reading{CodeCompactionBehind: 1,
			CodeCompactionBehindLargest: 2_048, CodeCompactionBehindRepo: "web"}, true},
		"a largest the compactor counted nothing at": {statelog.Reading{
			CodeCompactionBehindLargest: 2_047, CodeCompactionBehindRepo: "web"}, false},
		"a node that compacts nothing": {statelog.Reading{}, false},
	} {
		alarm, fired := find(statelog.Evaluate(c.reading), statelog.KindCodeCompactionBehind)
		if fired != c.fires {
			t.Errorf("%s: fired %v, want %v", name, fired, c.fires)
		}
		if fired && !strings.Contains(alarm.Detail, c.reading.CodeCompactionBehindRepo) {
			t.Errorf("%s: the detail %q names no repository, and an operator is told the node is behind "+
				"on nothing they can find", name, alarm.Detail)
		}
	}
}

// THE MERGE-RATE ALARM FIRES AT THE QUEUE'S OWN CAPACITY, never at a rate of
// its own (ADR-0015, M5-D28): every queue the reading counts was judged by its
// home against its depth × batch at the rounds it timed (config's
// LandingCapacity), so one is the alarm, and figures with no queue counted —
// however many enqueues they name — are nothing.
//
// Mutation: fire on the asked figure past a rate of the rule's own (a hundred
// an hour, say), and the reading that counts no queue raises it — red.
func TestTheMergeRateAlarmFiresAtTheQueuesCapacity(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		reading statelog.Reading
		fires   bool
	}{
		"one queue past its capacity": {statelog.Reading{CodeMergeRateOver: 1, CodeMergeRateOverTarget: "main of web",
			CodeMergeRateOverAsked: 5, CodeMergeRateOverCapacity: 4, CodeMergeRateOverRound: time.Hour,
			CodeMergeRateWindow: time.Hour}, true},
		"figures the home counted no queue at": {statelog.Reading{CodeMergeRateOverTarget: "main of web",
			CodeMergeRateOverAsked: 4_000, CodeMergeRateOverCapacity: 96, CodeMergeRateWindow: time.Hour}, false},
		"a node home to no queue": {statelog.Reading{}, false},
	} {
		alarm, fired := find(statelog.Evaluate(c.reading), statelog.KindCodeMergeRateOver)
		if fired != c.fires {
			t.Errorf("%s: fired %v, want %v", name, fired, c.fires)
		}
		if fired && !strings.Contains(alarm.Detail, c.reading.CodeMergeRateOverTarget) {
			t.Errorf("%s: the detail %q names no queue, and an operator is told a queue is behind on "+
				"nothing they can find", name, alarm.Detail)
		}
	}
}

// THE BUSY ALARM FIRES AT THE COMMITTER'S BOUNDS, never at a number of its
// own: every counted proposal was refused busy by the committer at a
// repository's queue or the node's whole bound (gitlet.CommitterInbox,
// CommitterInboxBytes, CommitterNodeBytes; gitlet is not imported here), so
// one is the alarm. A repository, a node's share and the proposals that waited
// out their time are detail only, and the window is the trim's tick, borrowed
// from gitlet.CommitBusyWindow, never a copy.
//
// Mutations: fire past a count of the rule's own, and the single refusal
// raises nothing; fire on a named repository, and a reading counting nothing
// raises it; name another span (AlarmInterval), or the node's share where the
// detail says how many waited, and the detail misstates it.
func TestCodeCommitBusyFiresAtTheCommittersBounds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		reading statelog.Reading
		fires   bool
	}{
		"one proposal refused at a repository's queue": {statelog.Reading{CodeCommitBusy: 1,
			CodeCommitBusyRepo: "web", CodeCommitBusyOfRepo: 1}, true},
		"proposals refused at the node's whole bound": {statelog.Reading{CodeCommitBusy: 5,
			CodeCommitBusyRepo: "api", CodeCommitBusyOfRepo: 3, CodeCommitBusyNode: 5}, true},
		"proposals that waited in the queue until their asker could wait no longer": {statelog.Reading{
			CodeCommitBusy: 3, CodeCommitBusyRepo: "web", CodeCommitBusyOfRepo: 3, CodeCommitBusyWaited: 3}, true},
		"a repository named with nothing counted": {statelog.Reading{CodeCommitBusyRepo: "web"}, false},
		"a node that decides no push":             {statelog.Reading{}, false},
	} {
		alarm, fired := find(statelog.Evaluate(c.reading), statelog.KindCodeCommitBusy)
		if fired != c.fires {
			t.Errorf("%s: fired %v, want %v", name, fired, c.fires)
		}
		if !fired {
			continue
		}
		window := "in the last " + statelog.SpokenForTest(statelog.TrimInterval)
		if !strings.Contains(alarm.Detail, c.reading.CodeCommitBusyRepo) || !strings.Contains(alarm.Detail, window) {
			t.Errorf("%s: the detail %q does not name the repository with the most refusals and the window %q",
				name, alarm.Detail, window)
		}
		waited := strconv.Itoa(c.reading.CodeCommitBusyWaited) + " after waiting in the queue"
		if !strings.Contains(alarm.Detail, waited) {
			t.Errorf("%s: the detail %q does not say how many waited out their asker's attempt (%q)",
				name, alarm.Detail, waited)
		}
	}
}

// A SETTING OF THE WHOLE FLEET HAS HALF AN HOUR TO COME NEARER before a person is told of it, and then only of the ones that
// didn't: another that is on its way is nobody's work.
//
// Mutations: raise it at once; name every one that isn't there yet.
func TestASettingOfTheFleetIsRaisedOnceNothingComesNearer(t *testing.T) {
	t.Parallel()
	waits := func(after time.Duration) []statelog.Alarm {
		return statelog.Evaluate(statelog.Reading{FleetSettingsWaiting: []statelog.FleetSettingWaits{
			{Path: "stream.event_retention_hours", Want: "48 hours of events", Streams: 4, Done: 3, For: time.Minute},
			{Path: "stream.replicas", Want: "3 copies", Streams: 48, Done: 12, For: after}}})
	}
	if raised := waits(statelog.FleetSettingAlarmAfter - time.Second); len(raised) > 0 {
		t.Errorf("a second before its time it raises %v", raised)
	}
	raised := waits(statelog.FleetSettingAlarmAfter)
	if len(raised) != 1 || raised[0].Kind != statelog.KindFleetSettingWaits ||
		raised[0].Detail != "12 of 48 streams have the 3 copies that stream.replicas asks for, and no more of them for 30m" {
		t.Errorf("at its time it raises %+v, want the one that comes no nearer", raised)
	}
}

// EACH NODE HAS HALF AN HOUR TO SAY THAT IT HAS THE NEXT KEY before a person is told which one doesn't.
//
// Mutations: raise it at once; a moment late; leave out whom it waits for.
func TestAKeyThatWaitsIsRaisedAfterAWhile(t *testing.T) {
	t.Parallel()
	waits := func(past time.Duration) []statelog.Alarm {
		return statelog.Evaluate(statelog.Reading{KeyWaitsFor: past, KeyWaits: "node-b hasn't said yet that it has the new key"})
	}
	if raised := waits(statelog.FleetKeyAlarmAfter - time.Second); len(raised) > 0 {
		t.Errorf("a second before that it raises %v", raised)
	}
	raised := waits(statelog.FleetKeyAlarmAfter)
	if len(raised) != 1 || raised[0].Kind != statelog.KindFleetKeyWaits ||
		raised[0].Detail != "the renewal of the fleet's own keys has waited for 30m: node-b hasn't said yet that it has the new key" {
		t.Errorf("at its time it raises %+v", raised)
	}
}

// WHAT THE FILES LEFT BEHIND HAS UNTIL IT WON'T GO BY ITSELF, a day and more past its time, before a person is told of it.
//
// Mutations: raise it as soon as it is due; a moment late; leave out what keeps it.
func TestWhatTheFilesLeftIsRaisedOnceItWontGoByItself(t *testing.T) {
	t.Parallel()
	left := func(past time.Duration) []statelog.Alarm {
		return statelog.Evaluate(statelog.Reading{FilesLeftFor: past, FilesLeftBytes: 7, FilesLeftWaits: "2 objects there aren't the company's"})
	}
	if raised := left(statelog.FilesLeftAlarmAfter - time.Second); len(raised) > 0 {
		t.Errorf("a second before that it raises %v", raised)
	}
	raised := left(statelog.FilesLeftAlarmAfter)
	if len(raised) != 1 || raised[0].Kind != statelog.KindFilesLeftBehind ||
		raised[0].Detail != "what the company's files left in the broker's own bucket (7 B) is still there, 26h past its time: 2 objects "+
			"there aren't the company's" {
		t.Errorf("at its time it raises %+v", raised)
	}
}

// THE REFS ALARM FIRES AT ANY REPOSITORY ITS READER COUNTED, and at none is
// silent: the reader judged each one at the bound the push decide refuses a
// create at and the ref lifecycle's window (internal/gitlet's NearLimit), which
// this framework does not import, so the rule borrows that judgement whole
// (ADR-0015) and its detail names the figures and both decisions as the node
// handed them in. The figures of a repository with nothing counted are no
// alarm: the count is.
//
// Mutation: fire on the worst repository's figures rather than the count — the
// named repository with none counted fires, red; name the window in spoken's
// hours — "336h", red.
func TestCodeRefsNearLimitFiresAtTheBound(t *testing.T) {
	t.Parallel()
	const window = 14 * 24 * time.Hour
	for name, c := range map[string]struct {
		reading statelog.Reading
		fires   bool
	}{
		"none counted": {statelog.Reading{CodeRefsLimit: 100_000, CodeRefsWindow: window}, false},
		"figures with none counted": {statelog.Reading{CodeRefsNearLimitRepo: "web", CodeRefsNearLimitLive: 99_000,
			CodeRefsNearLimitRecent: 99_000, CodeRefsLimit: 100_000, CodeRefsWindow: window}, false},
		"one counted": {statelog.Reading{CodeRefsNearLimit: 1, CodeRefsNearLimitRepo: "web",
			CodeRefsNearLimitLive: 50_001, CodeRefsNearLimitRecent: 50_000, CodeRefsLimit: 100_000,
			CodeRefsWindow: window}, true},
		"three counted": {statelog.Reading{CodeRefsNearLimit: 3, CodeRefsNearLimitRepo: "api",
			CodeRefsNearLimitLive: 90_000, CodeRefsNearLimitRecent: 80_000, CodeRefsLimit: 100_000,
			CodeRefsWindow: window}, true},
	} {
		alarm, fired := find(statelog.Evaluate(c.reading), statelog.KindCodeRefsNearLimit)
		if fired != c.fires {
			t.Errorf("%s: fired %v, want %v", name, fired, c.fires)
		}
		if !fired {
			continue
		}
		r := c.reading
		want := strconv.Itoa(r.CodeRefsNearLimit) + " repository(ies) set refs so fast that they reach the " +
			strconv.Itoa(r.CodeRefsLimit) + "-ref bound within 14 days unless refs are deleted (the most: " +
			r.CodeRefsNearLimitRepo + ", " + strconv.Itoa(r.CodeRefsNearLimitLive) + " live and " +
			strconv.Itoa(r.CodeRefsNearLimitRecent) + " set in the last 14 days)"
		if !strings.HasPrefix(alarm.Detail, want) {
			t.Errorf("%s: the detail %q does not begin %q", name, alarm.Detail, want)
		}
	}
}

// A CLOCK OFF THE FLEET'S BY MORE THAN THE BOUND RAISES `clock_skew`, NAMING
// WHICH CLOCK — this node's own, or the broker member's leading the position
// register — and one inside it, or measured against no bound, does not.
//
// The bound is objstore.AssumedClockSkew, handed in with the measure: the
// alarm fires exactly where a clock stops being one the collector's grace and
// the retired-pack sweep hold on, and is silent AT it. THE DETAIL NAMES THE
// CLOCK to fix: how far, which way, against the median of how many data nodes;
// a node apart from the median (no `data`) never as a fleet of its own.
// Mutation: fire at the bound or past a zero bound, name the wrong clock or
// direction, or read a node apart as a fleet of its own, and a case fails.
func TestAClockOffTheFleetsRaisesClockSkew(t *testing.T) {
	t.Parallel()
	const bound = time.Hour
	past := time.Hour + time.Minute
	const thisNode, member = "this node's clock", "the clock of the broker member"
	for name, c := range map[string]struct {
		reading statelog.Reading
		says    []string // what a firing alarm's detail says
		never   []string // what it never says
	}{
		"this node's clock an hour and a minute ahead": {
			reading: statelog.Reading{ClockSkew: past, ClockSkewNodes: 3, ClockSkewBound: bound},
			says: []string{"this node's clock runs 1h 1m ahead of the fleet's clock " +
				"(the median of 3 data nodes'), past the 1h"},
			never: []string{member},
		},
		"this node's clock an hour and a minute behind": {
			reading: statelog.Reading{ClockSkew: -past, BrokerClockSkew: time.Minute,
				ClockSkewNodes: 5, ClockSkewBound: bound},
			says: []string{"this node's clock runs 1h 1m behind the fleet's clock " +
				"(the median of 5 data nodes'), past the 1h"},
			never: []string{member},
		},
		"the member's clock an hour and a minute ahead": {
			reading: statelog.Reading{BrokerClockSkew: past, ClockSkewNodes: 3, ClockSkewBound: bound},
			says: []string{"the clock of the broker member leading the position register runs " +
				"1h 1m ahead of the fleet's clock (the median of 3 data nodes'), past the 1h"},
			never: []string{thisNode},
		},
		"both clocks, each past the bound": {
			reading: statelog.Reading{ClockSkew: 90 * time.Minute, BrokerClockSkew: 90 * time.Minute,
				ClockSkewNodes: 3, ClockSkewBound: bound},
			says: []string{"this node's clock runs 1h 30m ahead of the fleet's clock (the median " +
				"of 3 data nodes'), and the clock of the broker member leading the position " +
				"register runs 1h 30m ahead of it, past the 1h"},
		},
		"the member's clock behind a fleet of one": {
			reading: statelog.Reading{BrokerClockSkew: -past, ClockSkewNodes: 1, ClockSkewBound: bound},
			says: []string{"the clock of the broker member leading the position register runs " +
				"1h 1m behind the fleet's clock (this node's own: the register holds no other " +
				"data node's recent row)"},
			never: []string{thisNode},
		},
		"a node without `data` an hour and a minute ahead, apart from the median": {
			reading: statelog.Reading{ClockSkew: past, ClockSkewNodes: 3, ClockSkewApart: true,
				ClockSkewBound: bound},
			says: []string{"this node's clock runs 1h 1m ahead of the fleet's clock " +
				"(the median of 3 data nodes'), past the 1h"},
			never: []string{member},
		},
		"a node without `data` behind a fleet's one data node": {
			reading: statelog.Reading{ClockSkew: -past, ClockSkewNodes: 1, ClockSkewApart: true,
				ClockSkewBound: bound},
			says: []string{"this node's clock runs 1h 1m behind the fleet's clock " +
				"(its one data node's)"},
			never: []string{member, "this node's own"},
		},
		"fifty-nine minutes off, either clock and either way": {
			reading: statelog.Reading{ClockSkew: 59 * time.Minute, BrokerClockSkew: -59 * time.Minute,
				ClockSkewNodes: 3, ClockSkewBound: bound},
		},
		"exactly the bound off": {
			reading: statelog.Reading{ClockSkew: -bound, BrokerClockSkew: bound,
				ClockSkewNodes: 3, ClockSkewBound: bound},
		},
		"clocks in time with the fleet's": {
			reading: statelog.Reading{ClockSkewNodes: 3, ClockSkewBound: bound},
		},
		"a skew with no bound to judge it by": {
			reading: statelog.Reading{ClockSkew: 2 * time.Hour, BrokerClockSkew: 2 * time.Hour,
				ClockSkewNodes: 3},
		},
		"a node that measured nothing": {},
	} {
		alarm, fired := find(statelog.Evaluate(c.reading), statelog.KindClockSkew)
		if fires := len(c.says) > 0; fired != fires {
			t.Errorf("%s: fired %v, want %v", name, fired, fires)
			continue
		}
		for _, want := range c.says {
			if !strings.Contains(alarm.Detail, want) {
				t.Errorf("%s: the alarm reads %q, want it to say %q", name, alarm.Detail, want)
			}
		}
		for _, not := range c.never {
			if strings.Contains(alarm.Detail, not) {
				t.Errorf("%s: the alarm reads %q, naming %q, which is inside the bound",
					name, alarm.Detail, not)
			}
		}
	}
}

// THE FLOOR ALARM NAMES ONLY THE LOGS WHOSE READS IT REFUSES, EACH WITH ITS
// OWN AGE.
//
// A log whose floor began failing inside [statelog.FloorCacheStale] is still
// served from its memo. Read as one longest age beside every failing name, the
// alarm told an operator that log's reads were refused, with another log's age
// as the evidence, and its remedy said so of every name it gave. Each log is
// evaluated on its own measurement, so a log inside the bound is named by no
// alarm and every log past it carries its own age.
//
// Mutation: compare FloorUnknownFor against zero rather than the bound, or
// hand every log the node's longest age, and a case below fails.
func TestTheFloorAlarmNamesOnlyTheLogsPastTheBound(t *testing.T) {
	t.Parallel()
	past := statelog.FloorCacheStale
	for name, c := range map[string]struct {
		unread map[string]time.Duration
		names  map[string]string // each log the alarm names, and the age it says
	}{
		"one log past the bound, one inside it": {
			unread: map[string]time.Duration{"pages": past + time.Minute, "tracker": time.Second},
			names:  map[string]string{"pages": "for 2m"},
		},
		"three past the bound, each with its own age": {
			unread: map[string]time.Duration{
				"tracker": past + 30*time.Second, "pages": past + time.Minute,
				"usage": past + 2*time.Minute,
			},
			names: map[string]string{"tracker": "for 1m 30s", "pages": "for 2m", "usage": "for 3m"},
		},
		"every log inside the bound": {
			unread: map[string]time.Duration{"pages": past, "tracker": time.Second},
		},
	} {
		var domains []statelog.DomainInputs
		for _, log := range slices.Sorted(maps.Keys(c.unread)) {
			d := healthyDomain(log, true)
			d.FloorUnknownFor = c.unread[log]
			d.FloorUnknownCause = "coordination unreachable"
			domains = append(domains, d)
		}
		rep := statelog.NewReport(statelog.ReportInputs{
			NodeID: "node-1", At: reportAt, RegisterReadable: true,
			ReplayWindow: replayWindow, Domains: domains,
		})
		got := map[string]string{}
		for _, a := range rep.Alarms {
			if a.Kind != statelog.KindFloorUnknown {
				continue
			}
			for _, d := range a.Domains {
				for _, log := range d.Domains {
					got[log] = d.Detail
				}
			}
		}
		if len(got) != len(c.names) {
			t.Errorf("%s: floor_unknown named %v, want exactly %v", name, got, c.names)
			continue
		}
		for log, age := range c.names {
			if !strings.Contains(got[log], age) {
				t.Errorf("%s: the %s log's floor_unknown reads %q, want its own age, %q",
					name, log, got[log], age)
			}
		}
	}
}

// THE UNREADABLE-FILES ALARM IS SILENT ON NOTHING MISSING — including a reading
// from a node that holds no collector duty, which reports no audit at all.
func TestTheObjectStoreAlarmIsSilentWithNothingMissing(t *testing.T) {
	t.Parallel()
	if got := statelog.Evaluate(statelog.Reading{}); len(got) != 0 {
		t.Errorf("an empty reading raised %v", kindsOf(got))
	}
}

// THE BACKUP ALARM FIRES AT THE POLICY'S OWN THRESHOLD, once.
//
// The form this replaces had two: a flag set when the newest backup passed
// backup_max_age, and an alarm raised when THAT flag had been true for
// backup_max_age again. A 24-hour policy alarmed at 48 hours — eight missed
// six-hourly runs after the first one that mattered, on a deployment whose
// operator had asked to hear about one.
func TestTheBackupAlarmFiresAtTheAgeThePolicyNames(t *testing.T) {
	t.Parallel()
	const policy = 24 * time.Hour
	for name, tc := range map[string]struct {
		age  time.Duration
		want bool
	}{
		"a backup taken this second":   {0, false},
		"an hour before the threshold": {policy - time.Hour, false},
		"exactly at it":                {policy, false},
		"a minute past it":             {policy + time.Minute, true},
		"at twice it":                  {2 * policy, true},
	} {
		t.Run(name, func(t *testing.T) {
			got := statelog.Evaluate(statelog.Reading{
				BackupAge: statelog.Age(tc.age), BackupMaxAge: policy,
			})
			_, firing := find(got, statelog.KindBackupAge)
			if firing != tc.want {
				t.Errorf("a %s-old backup against a %s policy fires = %v, want %v",
					tc.age, policy, firing, tc.want)
			}
		})
	}

	// AND A DEPLOYMENT WITH NO POLICY IS NOT ALARMED AT. Zero is "we do
	// not take backups", which is a decision rather than a fault.
	stale := statelog.Age(100 * 24 * time.Hour)
	if got := statelog.Evaluate(statelog.Reading{BackupAge: stale}); len(got) != 0 {
		t.Errorf("a node with no backup policy raised %v", kindsOf(got))
	}
}

// A COMPANY WITH NO BACKUP AT ALL IS ALARMED AT, AND IS NOT TOLD AN AGE.
//
// Both halves are the bug this closes. The alarm has to fire — the trim does
// not advance one sequence until a backup exists, so an operator who never
// hears about it watches the log grow to its ceiling — and the sentence has to
// be true, which the form this replaces was not: the reading was filled with
// `backup_max_age + 1h` to reach the threshold, so a company four seconds old
// was told "the newest verified backup is 25h0m0s old" one line above the trim
// term reporting that no backup had been recorded at all. Two sentences about
// one state, and the louder of them invented a backup.
func TestNoBackupAtAllFiresAndSaysSoRatherThanNamingAnAge(t *testing.T) {
	t.Parallel()
	const policy = 24 * time.Hour

	got := statelog.Evaluate(statelog.Reading{BackupMaxAge: policy})
	alarm, firing := find(got, statelog.KindBackupAge)
	if !firing {
		t.Fatalf("a company with no backup raised %v — the trim will not "+
			"advance until one exists", kindsOf(got))
	}
	if want := "no verified backup has been recorded, and the " +
		"policy asks for one every 24h"; alarm.Detail != want {
		t.Errorf("detail = %q, want %q", alarm.Detail, want)
	}
	// AND IT NAMES NO AGE. The word the fabricated sentence turned on was
	// "old", and any age at all here is a measurement nobody took.
	if strings.Contains(alarm.Detail, " old") {
		t.Errorf("detail = %q: it reports an age for a backup that does not "+
			"exist", alarm.Detail)
	}

	// A LOG YOUNGER THAN THE POLICY IS OWED NONE YET, or every new company
	// opens on an alarm its first scheduled backup is minutes from clearing. One
	// whose age nobody knows is judged as old, never excused.
	for name, tc := range map[string]struct {
		age  *time.Duration
		want bool
	}{
		"made this second":       {statelog.Age(0), false},
		"as old as the policy":   {statelog.Age(policy), false},
		"a minute older than it": {statelog.Age(policy + time.Minute), true},
		"of an age nobody knows": {nil, true},
	} {
		got := statelog.Evaluate(statelog.Reading{BackupMaxAge: policy, LogAge: tc.age})
		if _, firing := find(got, statelog.KindBackupAge); firing != tc.want {
			t.Errorf("a log %s with no backup fires = %v, want %v", name, firing, tc.want)
		}
	}
	stale := statelog.Reading{BackupAge: statelog.Age(policy + time.Minute), BackupMaxAge: policy,
		LogAge: statelog.Age(time.Minute)}
	if _, firing := find(statelog.Evaluate(stale), statelog.KindBackupAge); !firing {
		t.Error("a young log excused a backup that is measured and old")
	}

	// THE MEASURED CASE STILL NAMES ITS AGE, so the two states are told
	// apart by what the operator reads rather than only by a nil.
	got = statelog.Evaluate(statelog.Reading{
		BackupAge: statelog.Age(30 * time.Hour), BackupMaxAge: policy,
	})
	measured, firing := find(got, statelog.KindBackupAge)
	if !firing || !strings.Contains(measured.Detail, "30h old") {
		t.Errorf("a 30h backup reported %q, want its own age", measured.Detail)
	}
}

// EVERY KIND IS IN THE TABLE EXACTLY ONCE, and every one has a remedy.
//
// A duplicate kind would raise the same alarm twice on every surface; a kind
// with no remedy is a row that tells an operator something is wrong and
// nothing about what to do, which is the state the table was written to end.
func TestTheAlarmTableIsWellFormed(t *testing.T) {
	t.Parallel()
	kinds := statelog.Kinds()
	if len(kinds) == 0 {
		t.Fatal("the alarm table is empty")
	}
	seen := map[statelog.Kind]bool{}
	for _, kind := range kinds {
		if seen[kind] {
			t.Errorf("%s appears twice in the table", kind)
		}
		seen[kind] = true
		if strings.TrimSpace(string(kind)) == "" {
			t.Error("an alarm has no name, so nothing can be searched for it")
		}
	}
}

// AN ALARM IS LOGGED ONCE WHEN IT STARTS AND ONCE WHEN IT ENDS.
//
// Not on every tick: evaluated on a ten-second heartbeat, a level would
// write the same line six times a minute for as long as the condition holds,
// and the one thing an operator needs from a log — when it STARTED — would be
// buried under thousands of repetitions of the fact that it is still true.
func TestAnAlarmIsLoggedOnItsTransitionsAndTheGaugeIsALevel(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	clock := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	tracker := statelog.NewTracker(rec, func() time.Time { return clock })
	lagging := statelog.Reading{ApplyLag: 2 * time.Minute}

	tracker.Observe(t.Context(), statelog.Evaluate(lagging))
	if got := tracker.Firing()[statelog.KindApplyLag]; got != 0 {
		t.Errorf("an alarm just raised has been up for %v", got)
	}
	if got := gauge(t, rec, statelog.KindApplyLag); got != 1 {
		t.Errorf("the gauge reads %v while the alarm is up, want 1", got)
	}
	// EVERY KIND IS WRITTEN, not only the firing one: a series that is
	// never written reads as no data, and a series left at 1 is an alarm
	// that never clears for anybody reading the metric.
	if got := gauge(t, rec, statelog.KindWALLarge); got != 0 {
		t.Errorf("a quiet alarm's gauge reads %v, want 0", got)
	}

	clock = clock.Add(5 * time.Minute)
	tracker.Observe(t.Context(), statelog.Evaluate(lagging))
	if got := tracker.Firing()[statelog.KindApplyLag]; got != 5*time.Minute {
		t.Errorf("the alarm has been up for %v, want 5m — its start moved", got)
	}

	clock = clock.Add(time.Minute)
	tracker.Observe(t.Context(), statelog.Evaluate(statelog.Reading{}))
	if _, still := tracker.Firing()[statelog.KindApplyLag]; still {
		t.Error("a cleared alarm is still firing")
	}
	if got := gauge(t, rec, statelog.KindApplyLag); got != 0 {
		t.Errorf("the gauge reads %v after the alarm cleared, want 0", got)
	}
}

// AN ENTRY NAMING SEVERAL LOGS IS A LINE PAIR PER LOG.
//
// The report carries a measurement taken alike on several logs once, naming
// them ([statelog.AlarmDomain.Domains]) — a missing backup, on every log. That
// is how it is carried, and nothing about which log lines are
// written: each log it names raises its own `alarm_raised`, and one leaving it
// while the rest stand writes its own `alarm_cleared`.
//
// Mutation: read only an entry's first log as its instance and this fails.
func TestAnEntryNamingSeveralLogsIsALinePairPerLog(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	tracker := statelog.NewTracker(nil, func() time.Time { return clock })
	var logs bytes.Buffer
	statelog.LogTrackerTo(tracker, slog.New(slog.NewJSONHandler(&logs, nil)))
	domainsOf := func(event string) []string {
		var out []string
		for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == event {
				domain, _ := line["domain"].(string)
				out = append(out, domain)
			}
		}
		slices.Sort(out)
		return out
	}
	const missing = "no verified backup has been recorded"
	uncovered := func(domains ...string) statelog.Alarm {
		return statelog.Alarm{Kind: statelog.KindBackupAge, Detail: missing,
			Domains: []statelog.AlarmDomain{{Domains: domains, Detail: missing}}}
	}
	tracker.Observe(t.Context(), []statelog.Alarm{uncovered("tracker", "pages", "usage")})
	if got := domainsOf("alarm_raised"); !slices.Equal(got, []string{"pages", "tracker", "usage"}) {
		t.Fatalf("one entry naming three logs raised lines for %v, want one per log", got)
	}
	clock = clock.Add(time.Minute)
	tracker.Observe(t.Context(), []statelog.Alarm{uncovered("tracker", "usage")})
	if got := domainsOf("alarm_cleared"); !slices.Equal(got, []string{"pages"}) {
		t.Errorf("the pages log leaving the entry cleared %v, want the pages log alone", got)
	}
}

// ONE KIND ON TWO LOGS IS ONE ALARM AND TWO PAIRS OF LOG LINES: each log is
// logged when it comes to stand under the kind and when it leaves it.
//
// Seven conditions are evaluated once per log and the report lists every log a
// kind stands on under its one alarm. Keyed on the kind alone, the second log
// folded into the first: no line of its own, a silent clearing, and an
// `alarm_cleared` with the wrong log's detail. The gauge stays one series per
// kind, up while either is. A NODE-WIDE KIND IS ONE PAIR OF LINES naming no log.
//
// Mutation: key the instances on the kind alone, or take a kind's age from
// whichever log the map hands back last rather than the longest, and this fails.
func TestOneKindOnTwoLogsIsOneAlarmWithALinePairPerLog(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	clock := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	tracker := statelog.NewTracker(rec, func() time.Time { return clock })
	var logs bytes.Buffer
	statelog.LogTrackerTo(tracker, slog.New(slog.NewJSONHandler(&logs, nil)))
	lines := func(event string) []map[string]any {
		var out []map[string]any
		for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == event {
				out = append(out, line)
			}
		}
		return out
	}
	held := func(domain string) statelog.AlarmDomain {
		return statelog.AlarmDomain{Domains: []string{domain},
			Detail: "the " + domain + " log's trim has not advanced"}
	}
	blocked := func(logs ...string) statelog.Alarm {
		a := statelog.Alarm{Kind: statelog.KindTrimBlocked}
		for _, domain := range logs {
			a.Domains = append(a.Domains, held(domain))
		}
		a.Detail = a.Domains[0].Detail
		return a
	}
	lagging := statelog.Alarm{Kind: statelog.KindApplyLag, Detail: "this node is 2m behind"}
	uncovered := statelog.Alarm{Kind: statelog.KindBackupAge,
		Domains: []statelog.AlarmDomain{{Domains: []string{"usage"},
			Detail: "no verified backup has been recorded"}}}
	uncovered.Detail = uncovered.Domains[0].Detail

	// The tracker's log first, alone.
	tracker.Observe(t.Context(), []statelog.Alarm{lagging, blocked("tracker")})
	if raised := lines("alarm_raised"); len(raised) != 2 {
		t.Fatalf("raising a node alarm and one log's trim_blocked wrote %d "+
			"line(s), want two: %v", len(raised), raised)
	}

	// THE KNOWLEDGE BASE'S LOG JOINS a kind that is already up: its own line.
	// And another per-log kind raised on a third log: its own line too.
	clock = clock.Add(5 * time.Minute)
	tracker.Observe(t.Context(), []statelog.Alarm{lagging, uncovered, blocked("tracker", "pages")})
	raised := lines("alarm_raised")
	if len(raised) != 4 {
		t.Fatalf("a second log joining trim_blocked, and backup_age raised on a "+
			"third, wrote %d raise line(s) in all, want four: %v", len(raised), raised)
	}
	domains := map[string]bool{}
	for _, line := range raised {
		switch line["alarm"] {
		case string(statelog.KindApplyLag):
			// A NODE'S ALARM NAMES NO LOG.
			if _, named := line["domain"]; named {
				t.Errorf("a node-wide alarm's line names a log: %v", line)
			}
		case string(statelog.KindBackupAge):
			if line["domain"] != "usage" || line["detail"] != uncovered.Detail {
				t.Errorf("backup_age's line reads %v; want the usage log's own", line)
			}
		default:
			domain, _ := line["domain"].(string)
			domains[domain] = true
			if line["detail"] != held(domain).Detail {
				t.Errorf("the %s log's line carries another's detail: %v", domain, line)
			}
		}
	}
	if !domains["tracker"] || !domains["pages"] {
		t.Errorf("trim_blocked was raised for %v, want each log once", domains)
	}
	// THE KIND'S AGE IS ITS LONGEST-STANDING LOG'S: the tracker's five
	// minutes, never the knowledge base's none. Asked repeatedly, because
	// which instance a map hands back last is random per call.
	for range 16 {
		if got := tracker.Firing()[statelog.KindTrimBlocked]; got != 5*time.Minute {
			t.Fatalf("trim_blocked on two logs has been up for %v, want the "+
				"tracker's log's 5m", got)
		}
	}

	// THE TRACKER'S LOG LEAVES while the knowledge base's stands: its own line,
	// its own age, its own detail, and the kind is still up.
	clock = clock.Add(20 * time.Minute)
	tracker.Observe(t.Context(), []statelog.Alarm{lagging, uncovered, blocked("pages")})
	cleared := lines("alarm_cleared")
	if len(cleared) != 1 || cleared[0]["domain"] != "tracker" ||
		cleared[0]["for"] != "25m" || cleared[0]["detail"] != held("tracker").Detail {
		t.Fatalf("one log leaving the kind wrote %v; want one line naming the "+
			"tracker's log, its twenty-five minutes and its detail", cleared)
	}
	if got := gauge(t, rec, statelog.KindTrimBlocked); got != 1 {
		t.Errorf("the gauge reads %v while the knowledge base's log stands, want 1", got)
	}
	if got := tracker.Firing()[statelog.KindTrimBlocked]; got != 20*time.Minute {
		t.Errorf("trim_blocked on the knowledge base's log alone has been up "+
			"for %v, want its own 20m", got)
	}

	clock = clock.Add(10 * time.Minute)
	tracker.Observe(t.Context(), nil)
	cleared = lines("alarm_cleared")
	if len(cleared) != 4 {
		t.Fatalf("clearing everything wrote %d clear line(s) in all, want four: %v",
			len(cleared), cleared)
	}
	for _, line := range cleared[1:] {
		if line["alarm"] == string(statelog.KindTrimBlocked) &&
			(line["domain"] != "pages" || line["for"] != "30m") {
			t.Errorf("the knowledge base's clear reads %v; want its own thirty minutes", line)
		}
	}
	if got := gauge(t, rec, statelog.KindTrimBlocked); got != 0 {
		t.Errorf("the gauge reads %v once every log's alarm cleared, want 0", got)
	}
}

// THE STANDING ALARMS ARE THE LATEST EVALUATION'S, ONE PER KIND, THE OLDEST
// FIRST, and "not evaluated" is not "none firing".
//
// Every node's health envelope counts and names these, so they must match what
// the gauge and the log were just told: a cleared alarm is gone at once, and
// the name shown is the condition unanswered longest, not the table's first.
// Before any evaluation it says it cannot say: an empty list would render a
// node that has not looked as one with nothing wrong. A KIND ON TWO LOGS STANDS
// ONCE (per-log counting overstates the gauge's one), dated from its OLDEST log.
// Mutation: return the table's order, report (nil, true) before an evaluation,
// count a kind once per log, or date it by its newest log, and this fails.
func TestTheStandingAlarmsAreTheLatestEvaluationsOldestFirst(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	tracker := statelog.NewTracker(nil, func() time.Time { return clock })

	if standing, known := tracker.Standing(); known || standing != nil {
		t.Fatalf("before any evaluation Standing = (%v, %v), want (nil, false)", standing, known)
	}

	// The knowledge base's blocked trim is raised first; the WAL alarm joins
	// it two minutes later, and apply lag (which the table lists ahead of
	// both) and the tracker's blocked trim three minutes after that.
	wal := statelog.Alarm{Kind: statelog.KindWALLarge, Detail: "the write-ahead log is 2.0 GiB"}
	lag := statelog.Alarm{Kind: statelog.KindApplyLag, Detail: "this node is 2m behind the log"}
	blocked := func(logs ...string) statelog.Alarm {
		a := statelog.Alarm{Kind: statelog.KindTrimBlocked, Detail: "the trim has not advanced"}
		for _, domain := range logs {
			a.Domains = append(a.Domains, statelog.AlarmDomain{Domains: []string{domain},
				Detail: "the trim has not advanced"})
		}
		return a
	}
	tracker.Observe(t.Context(), []statelog.Alarm{blocked("pages")})
	clock = clock.Add(2 * time.Minute)
	tracker.Observe(t.Context(), []statelog.Alarm{blocked("pages"), wal})
	clock = clock.Add(3 * time.Minute)
	tracker.Observe(t.Context(), []statelog.Alarm{lag, blocked("tracker", "pages"), wal})

	standing, known := tracker.Standing()
	want := []statelog.Kind{statelog.KindTrimBlocked, statelog.KindWALLarge, statelog.KindApplyLag}
	if !known || !slices.Equal(standing, want) {
		t.Errorf("Standing = (%v, %v), want (%v, true): the longest-standing "+
			"alarm leads whatever the table's order is, and a kind on two logs "+
			"stands once", standing, known, want)
	}

	// THE OLDEST LOG LEAVES: the kind now dates from the tracker's log, which
	// joined after the WAL alarm, so it no longer leads.
	clock = clock.Add(time.Minute)
	tracker.Observe(t.Context(), []statelog.Alarm{lag, blocked("tracker"), wal})
	standing, _ = tracker.Standing()
	want = []statelog.Kind{statelog.KindWALLarge, statelog.KindApplyLag, statelog.KindTrimBlocked}
	if !slices.Equal(standing, want) {
		t.Errorf("after the oldest log left Standing = %v, want %v: the kind has "+
			"stood since its oldest log still standing", standing, want)
	}

	clock = clock.Add(time.Minute)
	tracker.Observe(t.Context(), statelog.Evaluate(statelog.Reading{}))
	standing, known = tracker.Standing()
	if !known || standing == nil || len(standing) != 0 {
		t.Errorf("after an evaluation that raised nothing Standing = (%v, %v), "+
			"want an empty list that is known", standing, known)
	}
}

// A FIRING ALARM IS MARKED SINCE IT WAS RAISED, and the marks are the standing
// alarms: the same kinds in the same order, so the presence heartbeat every
// peer reads never names a different set, or longest-standing alarm, from the
// node's own health card. A kind on several logs is dated by its OLDEST log (a
// later log joining does not move it); a kind that stays up keeps its start
// however its detail changes; before any evaluation there is nothing to mark,
// which is not a node with nothing firing. A kind that has just cleared is said as
// that, once it stands on no log.
//
// Mutation: date a kind by its newest log, re-date it every evaluation, mark in
// the table's order, answer (nil, true) before an evaluation, or take a kind one
// log let go of for a cleared one, and this fails.
func TestAFiringAlarmIsMarkedSinceItWasRaised(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	clock := t0
	tracker := statelog.NewTracker(nil, func() time.Time { return clock })

	if marks, lapsed, known := tracker.Marks(); known || marks != nil || lapsed != nil {
		t.Fatalf("before any evaluation Marks = (%v, %v, %v), want nothing", marks, lapsed, known)
	}

	lag := func(detail string) statelog.Alarm {
		return statelog.Alarm{Kind: statelog.KindApplyLag, Detail: detail}
	}
	wal := statelog.Alarm{Kind: statelog.KindWALLarge, Detail: "the write-ahead log is 2.0 GiB"}
	blocked := func(logs ...string) statelog.Alarm {
		// ONE ENTRY NAMING EVERY LOG, as a report carries logs it measured
		// in the same words.
		return statelog.Alarm{Kind: statelog.KindTrimBlocked, Detail: "the trim has not advanced",
			Domains: []statelog.AlarmDomain{{Domains: logs, Detail: "the trim has not advanced"}}}
	}
	marked := func(when string, want []coord.AlarmMark, cleared ...coord.AlarmLapse) {
		t.Helper()
		marks, lapsed, known := tracker.Marks()
		if !known || !slices.Equal(marks, want) || !slices.Equal(lapsed, cleared) {
			t.Errorf("%s: Marks = (%v, %v, %v), want (%v, %v, true)", when, marks, lapsed, known, want, cleared)
		}
		standing, _ := tracker.Standing()
		kinds := make([]statelog.Kind, 0, len(marks))
		for _, m := range marks {
			kinds = append(kinds, statelog.Kind(m.Kind))
		}
		if !slices.Equal(kinds, standing) {
			t.Errorf("%s: the marks name %v and the standing alarms %v", when, kinds, standing)
		}
	}

	// The knowledge base's blocked trim is raised first, the WAL alarm two
	// minutes later, and apply lag (which the table lists ahead of both)
	// with the tracker's blocked trim three minutes after that.
	tracker.Observe(t.Context(), []statelog.Alarm{blocked("pages")})
	clock = t0.Add(2 * time.Minute)
	tracker.Observe(t.Context(), []statelog.Alarm{blocked("pages"), wal})
	clock = t0.Add(5 * time.Minute)
	tracker.Observe(t.Context(), []statelog.Alarm{lag("2m behind"), blocked("tracker", "pages"), wal})
	marked("with three alarms up", []coord.AlarmMark{
		{Kind: string(statelog.KindTrimBlocked), Since: t0},
		{Kind: string(statelog.KindWALLarge), Since: t0.Add(2 * time.Minute)},
		{Kind: string(statelog.KindApplyLag), Since: t0.Add(5 * time.Minute)},
	})

	// THE OLDEST LOG LEAVES, and the lag grows: the blocked trim now dates
	// from the tracker's log, and the lag keeps its start.
	clock = t0.Add(6 * time.Minute)
	tracker.Observe(t.Context(), []statelog.Alarm{lag("3m behind"), blocked("tracker"), wal})
	marked("after the oldest log left", []coord.AlarmMark{
		{Kind: string(statelog.KindWALLarge), Since: t0.Add(2 * time.Minute)},
		{Kind: string(statelog.KindApplyLag), Since: t0.Add(5 * time.Minute)},
		{Kind: string(statelog.KindTrimBlocked), Since: t0.Add(5 * time.Minute)},
	})

	clock = t0.Add(7 * time.Minute)
	tracker.Observe(t.Context(), statelog.Evaluate(statelog.Reading{}))
	marked("after an evaluation that raised nothing", []coord.AlarmMark{},
		coord.AlarmLapse{Kind: string(statelog.KindApplyLag)}, coord.AlarmLapse{Kind: string(statelog.KindTrimBlocked)},
		coord.AlarmLapse{Kind: string(statelog.KindWALLarge)})
}

// WHOEVER ASKS WHAT STANDS READS NO CLOCK: it is as the latest evaluation judged it, one
// verdict for the heartbeat, the health card and the atlas, which ask on goroutines of their
// own while a case drives the evaluations on its clock. Mutation: judge it where it is
// asked for, and an alarm settles between two evaluations.
func TestAskingWhatStandsReadsNoClock(t *testing.T) {
	t.Parallel()
	reads, clock := 0, time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	tracker := statelog.NewTracker(nil, func() time.Time { reads++; return clock })
	low := []statelog.Alarm{{Kind: statelog.KindVolumeLow, Detail: "1.0 GiB free"}}
	settled := func() bool {
		t.Helper()
		before := reads
		marks, _, known := tracker.Marks()
		up, _ := tracker.Standing()
		if !known || len(marks) != 1 || len(up) != 1 || reads != before {
			t.Fatalf("it says %v and %v, known %v, on %d readings of the clock, want one alarm on none",
				marks, up, known, reads-before)
		}
		return marks[0].Settled
	}
	tracker.Observe(t.Context(), low)
	clock = clock.Add(statelog.SettledAfter)
	if settled() {
		t.Error("an alarm settled with no evaluation finding it still up")
	}
	tracker.Observe(t.Context(), low)
	if !settled() {
		t.Error("an alarm the evaluation found up for as long as it takes has not settled")
	}
}

func find(alarms []statelog.Alarm, kind statelog.Kind) (statelog.Alarm, bool) {
	for _, a := range alarms {
		if a.Kind == kind {
			return a, true
		}
	}
	return statelog.Alarm{}, false
}

func kindsOf(alarms []statelog.Alarm) []statelog.Kind {
	out := make([]statelog.Kind, 0, len(alarms))
	for _, a := range alarms {
		out = append(out, a.Kind)
	}
	return out
}

func gauge(t *testing.T, rec *metrics.Recorder, kind statelog.Kind) float64 {
	t.Helper()
	for _, s := range rec.Read() {
		if s.Name == metrics.AlarmActive && s.Attrs["kind"] == string(kind) {
			return s.Value
		}
	}
	t.Fatalf("no gauge series for %s", kind)
	return -1
}

// THE TABLE IS EVALUATED AT A QUARTER OF ITS FINEST THRESHOLD OR FINER.
//
// Every alarm here fires at a duration another decision made, and the table is
// only as punctual as the loop evaluating it: a condition that crossed its
// threshold is named at most one interval later. The table once ran on the
// trim's quarter-hour, which made every sixty-second alarm fire up to fifteen
// minutes late while every case above — each handed a reading directly — went
// on passing. Four evaluations inside the shortest threshold bounds the
// lateness at a quarter of it.
func TestTheTableIsEvaluatedFinerThanItsThresholds(t *testing.T) {
	t.Parallel()
	for name, threshold := range map[string]time.Duration{
		"StallGrace":      statelog.StallGrace,
		"FloorCacheStale": statelog.FloorCacheStale,
		"DeferralGrace":   statelog.DeferralGrace,
	} {
		if 4*statelog.AlarmInterval > threshold {
			t.Errorf("the table is evaluated every %s, which names a condition "+
				"past %s (%s) up to a quarter of it late or worse",
				statelog.AlarmInterval, name, threshold)
		}
	}
}

// THE TABLE IS EVALUATED ON THE POSITION HEARTBEAT, the loop that publishes
// the positions its fastest input — a node's lag behind the log — is measured
// against.
//
// Slower raises every threshold to its own period (the case above); faster
// re-evaluates facts nothing has republished. The cadence was once one
// declaration in the engine bound to the heartbeat, then two literals in two
// packages bound by a comment saying they were the same number — which held
// only until somebody retuned one. This is the binding stated where a retune
// of either fails it.
func TestTheTableIsEvaluatedOnThePositionHeartbeat(t *testing.T) {
	t.Parallel()
	switch every, beat := statelog.AlarmInterval, statelog.PositionHeartbeat; {
	case every > beat:
		t.Errorf("the table is evaluated every %s and the positions it reads "+
			"are republished every %s — a condition the register already shows "+
			"is named up to %s later than the heartbeat could have named it",
			every, beat, every-beat)
	case every < beat:
		t.Errorf("the table is evaluated every %s and the positions it reads "+
			"are republished every %s — evaluations between two beats re-read "+
			"a register that has not moved", every, beat)
	}
}

// A LOG'S CENSUS IS PER SEAT, NEVER ZERO — AND PLUS WHAT THE ENGINE READS ON
// ITS OWN.
//
// The reference company (100 seats, one tracker log) is the 12 500 the sizing
// was derived from; twice the seats takes twice it, which a fixed figure read
// as drift. No agent seat is still one seat's worth, since operators read too
// and an expectation of zero fires on the first read. The engine's own periodic
// reads are added, each a barrier on every log it reads: without them a
// one-seat company put 293 barriers a day on a log expected to take 125. THE
// RATE IS THE DOMAIN'S DECLARATION ([statelog.ReadModel]): a log no read takes
// a barrier on declares none, plus the engine's own reads.
func TestALogsCensusIsPerSeat(t *testing.T) {
	t.Parallel()
	read := statelog.ReadModel{PerSeatDay: statelog.LinearizableReadsPerSeatDay}
	for _, tc := range []struct {
		name   string
		census statelog.Census
		want   int
	}{
		{"the reference company", statelog.Census{Reads: read, Seats: 100}, 12_500},
		{"twice the company", statelog.Census{Reads: read, Seats: 200}, 25_000},
		{"no agent seat", statelog.Census{Reads: read}, 125},
		{"one seat beside one data node's passes",
			statelog.Census{Reads: read, Seats: 1, Background: 168}, 293},
		{"a small company beside the engine's own reads",
			statelog.Census{Reads: read, Seats: 3, Background: 504}, 879},
		{"a negative background adds nothing",
			statelog.Census{Reads: read, Seats: 1, Background: -5}, 125},
		{"a domain no read takes a barrier on", statelog.Census{Seats: 300}, 0},
		{"a domain no seat reads, beside the engine's own reads",
			statelog.Census{Seats: 300, Background: 25}, 25},
		{"a negative rate reads as none",
			statelog.Census{Reads: statelog.ReadModel{PerSeatDay: -3}, Seats: 10}, 0},
	} {
		if got := tc.census.Expected(); got != tc.want {
			t.Errorf("%s: %+v expects %d a day, want %d", tc.name, tc.census, got, tc.want)
		}
	}
	if statelog.LinearizableReadsPerSeatDay*100 != 12_500 {
		t.Errorf("the per-seat census is %d, and the reference company's 12 500 "+
			"over its 100 seats is 125", statelog.LinearizableReadsPerSeatDay)
	}
}

// A LOG'S CENSUS COUNTS THE READERS ITS OWN SIZING DECLARES, beside the seats
// and the engine's passes: the code log's git clients — people and their CI,
// whom no seat count predicts — are a term of their own, so a small company's
// git traffic is held to what its code log was sized for rather than to 125 a
// day per agent seat. A negative term adds nothing, like Background.
//
// AT THE CODE LOG'S OWN READ MODEL, the reference company's whole rate per
// seat (the engine's register declares it for the code domain), so the seats'
// term is the 125 a day per seat the git clients are counted beside.
func TestTheCensusCountsALogsClients(t *testing.T) {
	t.Parallel()
	read := statelog.ReadModel{PerSeatDay: statelog.LinearizableReadsPerSeatDay}
	for _, tc := range []struct {
		name   string
		census statelog.Census
		want   int
	}{
		{"five seats, the collector and a thousand git reads",
			statelog.Census{Reads: read, Seats: 5, Background: 25, Clients: 1000}, 1650},
		{"clients alone beside no seat", statelog.Census{Reads: read, Clients: 112_788}, 125 + 112_788},
		{"a negative client term adds nothing", statelog.Census{Reads: read, Seats: 5, Clients: -40}, 625},
		{"clients on a log no seat's read takes a barrier on",
			statelog.Census{Seats: 5, Background: 25, Clients: 1000}, 1025},
	} {
		if got := tc.census.Expected(); got != tc.want {
			t.Errorf("%s: %+v expects %d a day, want %d", tc.name, tc.census, got, tc.want)
		}
	}
}

// THE HISTORY ALARM BORROWS THE READ BUDGET (ADR-0015).
//
// A partial fleet history answer means a node did not answer inside the fleet
// read budget, so that budget IS the threshold, and the alarm names the one the
// reads waited on, stated by the counting node ([statelog.Reading.HistoryReadBudget]).
// A second number would drift: an operator told "every node had 5s" by a node
// that waited two would hunt a slowness that is not there. A reading that
// states no budget names none, not a zero budget nobody waited on.
//
// Mutation: spell a budget as a literal in the detail, or print the zero
// budget, and this fails.
func TestHistoryPartialNamesTheBudgetItsReadsWaitedOn(t *testing.T) {
	t.Parallel()
	for _, budget := range []time.Duration{2 * time.Second, 3500 * time.Millisecond} {
		alarm, found := find(statelog.Evaluate(statelog.Reading{
			HistoryPartialFraction: 0.5, HistoryReadBudget: budget,
		}), statelog.KindHistoryPartial)
		if !found {
			t.Fatal("a partial fleet read raised nothing")
		}
		spelled := map[time.Duration]string{
			2 * time.Second: "the 2s fleet read budget", 3500 * time.Millisecond: "the 3.5s fleet read budget",
		}[budget]
		if !strings.Contains(alarm.Detail, spelled) {
			t.Errorf("detail %q does not name the %s budget the reads waited on as %q",
				alarm.Detail, budget, spelled)
		}
	}
	alarm, found := find(statelog.Evaluate(statelog.Reading{HistoryPartialFraction: 0.5}),
		statelog.KindHistoryPartial)
	if !found {
		t.Fatal("a partial fleet read with no stated budget raised nothing")
	}
	if strings.Contains(alarm.Detail, "0ms") || !strings.Contains(alarm.Detail, "inside the fleet read budget") {
		t.Errorf("detail %q names a budget the reading never stated", alarm.Detail)
	}
	if _, found := find(statelog.Evaluate(statelog.Reading{}), statelog.KindHistoryPartial); found {
		t.Error("a node that read no fleet history alarmed about it")
	}
}

// THE BUCKET ALARM FIRES AT FOUR FIFTHS, TWICE A LOG'S HEADROOM, and an
// unmeasured or unreserved bucket raises nothing.
func TestTheBucketAlarmFiresAtTwiceALogsHeadroom(t *testing.T) {
	t.Parallel()
	if statelog.ObjectsHeadroomAlarmFraction != 2*statelog.HeadroomAlarmFraction {
		t.Fatalf("the bucket's headroom is %v, want twice a log's %v",
			statelog.ObjectsHeadroomAlarmFraction, statelog.HeadroomAlarmFraction)
	}
	for _, c := range []struct {
		bytes, max int64
		fires      bool
	}{
		{79, 100, false}, {81, 100, true}, {100, 100, true}, {5, 0, false}, {0, 0, false},
	} {
		_, fired := find(statelog.Evaluate(statelog.Reading{
			ObjectsBucketBytes: c.bytes << 20, ObjectsBucketMaxBytes: c.max << 20,
		}), statelog.KindObjectsBucketNearCeiling)
		if fired != c.fires {
			t.Errorf("%d MiB of %d MiB: fired %v, want %v", c.bytes, c.max, fired, c.fires)
		}
	}
}

// THE EMAILS' ALARM FIRES AT FOUR FIFTHS OF THE ROOM, OR OF A PART OF IT THAT SOME HAVE, which is
// full first where strangers write the most; and not where nobody has email.
//
// Mutation: judge the first of them alone, or a part against the whole room.
func TestTheEmailSpaceAlarmFiresBeforeAnyRoomIsFull(t *testing.T) {
	t.Parallel()
	of := func(bytes, most int64) statelog.EmailSpace {
		return statelog.EmailSpace{Bytes: bytes << 20, MaxBytes: most << 20}
	}
	for _, c := range []struct {
		space []statelog.EmailSpace
		fires bool
	}{
		{[]statelog.EmailSpace{of(79, 100), of(59, 75), of(39, 50)}, false},
		{[]statelog.EmailSpace{of(80, 100), of(0, 75), of(0, 50)}, true},
		{[]statelog.EmailSpace{of(61, 100), of(60, 75), of(0, 50)}, true},
		{[]statelog.EmailSpace{of(41, 100), of(40, 75), of(40, 50)}, true},
		{[]statelog.EmailSpace{of(5, 0), of(5, 0), of(5, 0)}, false},
		{nil, false},
	} {
		if _, fired := find(statelog.Evaluate(statelog.Reading{EmailSpace: c.space}), statelog.KindEmailSpaceNearLimit); fired != c.fires {
			t.Errorf("%+v: fired %v, want %v", c.space, fired, c.fires)
		}
	}
}

// NOBODY CAN WRITE TO THE AGENTS FOR FIVE MINUTES before an operator is told, whether no server takes
// an email or none can tell who comes. A lock that is open is told at once, and alone, though it shuts
// the door too: one fault is one alarm.
//
// Mutations: fire within the five minutes, on a node that measured nothing, or both for one lock.
func TestAnOperatorIsToldThatNobodyCanWriteToTheAgents(t *testing.T) {
	t.Parallel()
	const late = statelog.EmailNotTakenAlarm
	for name, tc := range map[string]struct {
		r    statelog.Reading
		want []statelog.Kind
	}{
		"nothing measured":                 {},
		"no server for five minutes":       {r: statelog.Reading{EmailShutFor: late}},
		"and a second more":                {r: statelog.Reading{EmailShutFor: late + time.Second}, want: []statelog.Kind{statelog.KindEmailNotTaken}},
		"hidden for five minutes":          {r: statelog.Reading{EmailHiddenFor: late, EmailHidden: 9}},
		"and hidden for a second more":     {r: statelog.Reading{EmailHiddenFor: late + time.Second, EmailHidden: 9}, want: []statelog.Kind{statelog.KindEmailNotTaken}},
		"a lock that has just been opened": {r: statelog.Reading{EmailLockOpen: "it could start a program"}, want: []statelog.Kind{statelog.KindEmailLockOpen}},
		"and for an hour":                  {r: statelog.Reading{EmailLockOpen: "it could start a program", EmailShutFor: time.Hour}, want: []statelog.Kind{statelog.KindEmailLockOpen}},
	} {
		var got []statelog.Kind
		for _, a := range statelog.Evaluate(tc.r) {
			got = append(got, a.Kind)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if !statelog.Halts(statelog.KindEmailLockOpen) || statelog.Halts(statelog.KindEmailNotTaken) {
		t.Error("only a lock that is open waits for a person, whatever else is done")
	}
}

// AN EMAIL THAT WAITS TELLS AN OPERATOR AFTER HALF AN HOUR, for whichever step it waits, and a
// server that holds back all it should send tells at once. The step is named in words, and
// where nothing failed the alarm says that, not nothing.
//
// Mutation: fire at any wait, wait before a held server says so, or leave out a step's words.
func TestAnEmailThatWaitsTellsAnOperator(t *testing.T) {
	t.Parallel()
	for step, words := range map[string]string{
		"agents":     " wait to be handed to their agents, ",
		"checks":     " wait for the check that lets them leave, ",
		"deliveries": " wait to be sent, ",
	} {
		r := statelog.Reading{EmailLateStep: step, EmailLateCount: 1, EmailLateFor: statelog.EmailLateAlarm}
		if a, fired := find(statelog.Evaluate(r), statelog.KindEmailNotSent); fired {
			t.Errorf("%s: half an hour is late already: %s", step, a.Detail)
		}
		r.EmailLateFor += time.Second
		a, fired := find(statelog.Evaluate(r), statelog.KindEmailNotSent)
		if !fired || !strings.Contains(a.Detail, words) || !strings.Contains(a.Detail, "more to do than this server gets done") {
			t.Errorf("%s: past half an hour the alarm fires %t and says %q", step, fired, a.Detail)
		}
	}
	if _, fired := find(statelog.Evaluate(statelog.Reading{EmailHeldBack: "It changed."}), statelog.KindEmailNotSent); !fired {
		t.Error("a server that sends nothing tells nobody")
	}
	if _, fired := find(statelog.Evaluate(statelog.Reading{}), statelog.KindEmailNotSent); fired {
		t.Error("a node with no email at all raises the alarm")
	}
}

// THE WAITING MEMORY'S ALARM FIRES AT FOUR FIFTHS OF EITHER BOUND, the seat's or
// the company's, once the oldest has waited a day however little waits, and for
// one record nobody reads; and not on a node that measured nothing. Mutations,
// each red: judge one bound alone; leave the age out; leave the unread out.
func TestTheWaitingMemoryAlarmFiresWhereItIsHeldUp(t *testing.T) {
	t.Parallel()
	const day = statelog.HarnessMemoryAlarmAge
	for _, c := range []struct {
		bytes, max int64
		seat       float64
		age        time.Duration
		unread     int
		fires      bool
	}{
		{79, 100, 0.79, day - time.Second, 0, false}, {80, 100, 0.1, 0, 0, true}, {1, 100, 0.8, 0, 0, true},
		{1, 100, 0.1, day, 0, true}, {0, 100, 0, 0, 1, true}, {0, 0, 0, 0, 0, false}, {5, 0, 0, 0, 0, false},
	} {
		_, fired := find(statelog.Evaluate(statelog.Reading{HarnessMemoryWaits: 1,
			HarnessMemoryBytes: c.bytes << 20, HarnessMemoryMaxBytes: c.max << 20, HarnessMemorySeatUsed: c.seat,
			HarnessMemoryOldest: c.age, HarnessMemoryUnread: c.unread,
		}), statelog.KindHarnessMemoryHeldUp)
		if fired != c.fires {
			t.Errorf("%d MiB of %d MiB with a seat at %v, the oldest %s and %d unread: fired %v, want %v", c.bytes,
				c.max, c.seat, c.age, c.unread, fired, c.fires)
		}
	}
}

// THE BUCKET'S ALARM LEADS WITH THE COMMAND THAT GIVES IT MORE ROOM, which needs no restart.
//
// Mutation: lead with the move to another store.
func TestTheBucketAlarmLeadsWithTheSetting(t *testing.T) {
	t.Parallel()
	near, _ := find(statelog.Evaluate(statelog.Reading{
		ObjectsBucketBytes: 9 << 30, ObjectsBucketMaxBytes: 10 << 30,
	}), statelog.KindObjectsBucketNearCeiling)
	if !strings.HasPrefix(near.Remedy, "Once the bucket is full every upload is refused. Give it more room with "+
		"`crewlet fleet set store.objects.nats_max_bytes=") {
		t.Errorf("the near-ceiling remedy does not lead with the command: %q", near.Remedy)
	}
}

// WHICH COPIES A START MAY COST IS FOR THE REFUSAL OF THE RESTART TO SAY, which knows how the others stand. A remedy is the
// same text whatever they do, so none has a person start another node before its store is copied, as the alarm of a short copy
// says of that node too, or force this one before they read that.
//
// Mutation: have the remedy start another node or name force by itself, or leave out the order that says what to do.
func TestTheRemedyOfAStoppedCopyLeavesTheOrderToItsRefusal(t *testing.T) {
	t.Parallel()
	stopped, _ := find(statelog.Evaluate(statelog.Reading{StoppedWrites: 1, StoppedWritesStream: "S", StoppedWritesCopies: 3,
		StoppedWritesLast: 1}), statelog.KindStreamWritesStopped)
	short, _ := find(statelog.Evaluate(statelog.Reading{ShortCopies: 1, ShortCopyStream: "S", ShortCopyMissing: 1, ShortCopyMember: "node-b",
		ShortCopyFor: time.Minute}), statelog.KindStreamCopyShort)
	for _, alarm := range []statelog.Alarm{stopped, short} {
		if alarm.Remedy == "" || strings.Contains(alarm.Remedy, "-force") {
			t.Errorf("the remedy of %q names force by itself: %q", alarm.Kind, alarm.Remedy)
		}
	}
	for _, want := range []string{"start no other node before its stream.store_dir is copied", "Run `crewlet fleet restart` for this node"} {
		if !strings.Contains(stopped.Remedy, want) {
			t.Errorf("the remedy of a stopped copy doesn't say %q: %q", want, stopped.Remedy)
		}
	}
}

// burning is what a meter judges after good and bad events of objective n
// in the current minute: the burns the engine hands the alarm table.
func burning(n objectives.Name, good, bad int) []objectives.Burn {
	at := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	m := objectives.NewMeter(nil, func() time.Time { return at })
	for range good {
		m.Record(n, 0, true)
	}
	for range bad {
		m.Record(n, 0, false)
	}
	return m.Burning()
}

// THE BURN ALARM BORROWS THE OBJECTIVES' JUDGEMENT WHOLE: it fires for every
// objective the meter judged burning, naming each, and for nothing the meter
// judged inside its budget.
func TestTheBurnAlarmFiresOnWhatTheObjectivesJudge(t *testing.T) {
	t.Parallel()
	inside := burning(objectives.PublishSuccess, 999, 1)
	if len(inside) != 0 {
		t.Fatalf("control: one failure in a thousand is inside a 99.9%% budget, and the "+
			"meter judged %+v", inside)
	}
	if _, fired := find(statelog.Evaluate(statelog.Reading{ObjectiveBurns: inside}),
		statelog.KindObjectiveBurn); fired {
		t.Error("the alarm fired on objectives inside their budgets")
	}
	both := append(burning(objectives.PublishSuccess, 90, 10),
		burning(objectives.ViewFirstByte, 80, 20)...)
	alarm, fired := find(statelog.Evaluate(statelog.Reading{ObjectiveBurns: both}),
		statelog.KindObjectiveBurn)
	if !fired {
		t.Fatal("two burning objectives raised nothing")
	}
	for _, want := range []string{"publish_success is spending", "view_first_byte is spending"} {
		if !strings.Contains(alarm.Detail, want) {
			t.Errorf("detail %q does not name %q", alarm.Detail, want)
		}
	}
}

// A FEED WITH NO CONSUMER IS NAMED ONCE IT HAS BEEN DOWN FOR THE STALL GRACE,
// and not before: the feed reopens on its own inside the grace once its broker
// answers ([statelog.FeedReopenCeiling]), so a blip a feed rode out is not an
// alarm, and a feed still down past it is a broker or a consumer still
// refusing. One alarm names every feed past the grace, each with its own
// cause, and none that is not; the alarm clears the beat its feeds hold
// consumers again.
//
// Mutation: fire on any feed in the list, and the blip a feed is reopening
// from raises the alarm.
func TestAFeedIsNamedOnceItHasBeenDownForTheStallGrace(t *testing.T) {
	t.Parallel()
	if statelog.FeedReopenCeiling >= statelog.StallGrace {
		t.Fatalf("a feed waits up to %s between attempts, which is not inside the "+
			"%s grace the alarm fires at", statelog.FeedReopenCeiling, statelog.StallGrace)
	}
	blip := statelog.FeedOutage{Source: "work", For: statelog.StallGrace,
		Failures: 2, Cause: "nats: no heartbeat received"}
	if _, fired := find(statelog.Evaluate(statelog.Reading{
		FeedsDown: []statelog.FeedOutage{blip}}), statelog.KindFeedStopped); fired {
		t.Error("a feed down for exactly the grace raised the alarm")
	}

	down := []statelog.FeedOutage{
		blip,
		{Source: "page", For: 4 * time.Minute, Failures: 9,
			Cause: "changefeed: open the page feed: context deadline exceeded"},
		{Source: "chat", For: 2 * time.Minute},
	}
	alarm, fired := find(statelog.Evaluate(statelog.Reading{FeedsDown: down}),
		statelog.KindFeedStopped)
	if !fired {
		t.Fatal("two feeds down past the grace raised nothing")
	}
	for _, want := range []string{
		"the page change feed has held no consumer for 4m, after 9 failed " +
			"attempt(s), the latest: changefeed: open the page feed: context " +
			"deadline exceeded",
		// A FEED WHOSE FIRST OPEN HAS NOT ANSWERED has no cause to give,
		// and says so rather than naming an empty one.
		"the chat change feed has held no consumer for 2m, and its first open " +
			"has not answered",
	} {
		if !strings.Contains(alarm.Detail, want) {
			t.Errorf("detail %q does not say %q", alarm.Detail, want)
		}
	}
	if strings.Contains(alarm.Detail, "work") {
		t.Errorf("detail %q names the feed still inside the grace", alarm.Detail)
	}

	// RAISED ON THE BEAT IT PASSES THE GRACE AND CLEARED ON THE BEAT ITS
	// FEEDS HOLD CONSUMERS AGAIN, by the one tracker every alarm goes
	// through.
	rec, err := metrics.New()
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	clock := time.Date(2026, 11, 1, 0, 1, 14, 0, time.UTC)
	tracker := statelog.NewTracker(rec, func() time.Time { return clock })
	tracker.Observe(t.Context(), statelog.Evaluate(statelog.Reading{FeedsDown: down}))
	if got := gauge(t, rec, statelog.KindFeedStopped); got != 1 {
		t.Errorf("the gauge reads %v while feeds are down, want 1", got)
	}
	clock = clock.Add(statelog.AlarmInterval)
	tracker.Observe(t.Context(), statelog.Evaluate(statelog.Reading{}))
	if _, still := tracker.Firing()[statelog.KindFeedStopped]; still {
		t.Error("the alarm still stands after every feed holds a consumer again")
	}
	if got := gauge(t, rec, statelog.KindFeedStopped); got != 0 {
		t.Errorf("the gauge reads %v after the feeds reopened, want 0", got)
	}
}

// A RAISED VOLUME ALARM CLEARS ONLY PAST ITS WIDER MARGIN. Between the raise
// and the clear a reading raises nothing new and keeps a standing alarm up,
// and the detail names the free space that clears it.
//
// Mutation: drop the rule's stays, or judge it at the raise factor, and the
// standing case clears.
func TestAVolumeAlarmClearsOnlyPastItsMargin(t *testing.T) {
	t.Parallel()
	const store = 4 << 30
	at := func(factor float64, up ...statelog.Kind) statelog.Reading {
		return statelog.Reading{Up: up, FreeBytes: int64(factor * store), StoreBytes: store,
			CopyHeldBytes: 0, StoreVolume: "/var/lib/crewlet"}
	}
	between := (statelog.VolumeHeadroomFactor + statelog.VolumeClearFactor) / 2
	for name, c := range map[string]struct {
		reading statelog.Reading
		want    bool
	}{
		"short of the raise, nothing up":       {at(statelog.VolumeHeadroomFactor - 0.01), true},
		"between, nothing up":                  {at(between), false},
		"between, standing":                    {at(between, statelog.KindVolumeLow), true},
		"between, another alarm standing":      {at(between, statelog.KindWALLarge), false},
		"at the clear, standing":               {at(statelog.VolumeClearFactor, statelog.KindVolumeLow), false},
		"past the clear, standing":             {at(statelog.VolumeClearFactor+0.01, statelog.KindVolumeLow), false},
		"a held log moves the clear, standing": {statelog.Reading{Up: []statelog.Kind{statelog.KindVolumeLow}, FreeBytes: int64(statelog.VolumeClearFactor*store) + 1, StoreBytes: store, CopyHeldBytes: 1 << 30, StoreVolume: "/v"}, true},
	} {
		a, firing := find(statelog.Evaluate(c.reading), statelog.KindVolumeLow)
		if firing != c.want {
			t.Errorf("%s: volume_low firing = %v, want %v", name, firing, c.want)
		}
		if firing && !strings.Contains(a.Detail, "the alarm clears once ") {
			t.Errorf("%s: the detail %q does not say what clears it", name, a.Detail)
		}
	}
	a, _ := find(statelog.Evaluate(at(1, statelog.KindVolumeLow)), statelog.KindVolumeLow)
	if !strings.Contains(a.Detail, "the alarm clears once 5.0 GiB is free") {
		t.Errorf("the detail %q does not name 1.25 times the 4 GiB store", a.Detail)
	}
}

// A FLAP IS ONE RUN. An alarm raised again inside the relapse window of its
// clear is a new raise in the log and to whoever is told, and its mark keeps
// the run's first raise; one raised past the window starts a run of its own.
//
// Mutation: date a raise from now whatever lapsed, or never prune a lapse, and
// a mark is wrong.
func TestARaiseInsideTheRelapseWindowKeepsItsRunsStart(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	clock := t0
	tracker := statelog.NewTracker(nil, func() time.Time { return clock })
	var said []statelog.AlarmTransition
	tracker.OnTransition("node-a", func(tr statelog.AlarmTransition) { said = append(said, tr) })
	low := []statelog.Alarm{{Kind: statelog.KindVolumeLow, Detail: "1.0 GiB free"}}
	markedSince := func(when string, want time.Time, age time.Duration) {
		t.Helper()
		marks, _, _ := tracker.Marks()
		if len(marks) != 1 || !marks[0].Since.Equal(want) {
			t.Errorf("%s: marks = %v, want one since %v", when, marks, want)
		}
		if got := tracker.Firing()[statelog.KindVolumeLow]; got != age {
			t.Errorf("%s: the alarm's age is %v, want %v", when, got, age)
		}
	}

	tracker.Observe(t.Context(), low)
	clock = t0.Add(5 * time.Minute)
	tracker.Observe(t.Context(), nil)
	clock = t0.Add(5*time.Minute + statelog.RelapseWindow - time.Second)
	tracker.Observe(t.Context(), low)
	markedSince("raised again inside the window", t0, 5*time.Minute+statelog.RelapseWindow-time.Second)
	if len(said) != 3 || said[2].Change != statelog.TransitionFired || !said[2].Since.Equal(clock) {
		t.Fatalf("handed on %+v, want a fire, a clear and a second fire dated now", said)
	}

	cleared := clock.Add(time.Minute)
	clock = cleared
	tracker.Observe(t.Context(), nil)
	clock = cleared.Add(statelog.RelapseWindow)
	tracker.Observe(t.Context(), low)
	markedSince("raised again at the window", clock, 0)
}

// AN ALARM STAYS OR IT DOES NOT, AND THE NODE SAYS WHICH. It has settled once its run
// has lasted [statelog.SettledAfter], at once where nothing but a person ends it, and
// goes on having settled however it comes and goes: while it stands, and until it has
// stayed clear for the relapse window. A condition that moves from one log to the next
// is one run. One that is over, or cleared before it settled, is said without that word
// for as long as it explains an error.
//
// Mutations, each red: settle a second early or late, by the raise and not the run, or
// leave out what halts; call a clear settled that never did, or past the window; drop
// one that still explains, or keep one that no longer does; go on with a run that is
// over; judge each log alone; or name a kind both standing and cleared.
func TestAnAlarmThatStaysIsSaidToHaveSettled(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	const low, stopped, held = statelog.KindVolumeLow, statelog.KindLogStopped, statelog.KindTrimBlocked
	up := func(kinds ...statelog.Kind) []statelog.Alarm {
		var out []statelog.Alarm
		for _, k := range kinds {
			out = append(out, statelog.Alarm{Kind: k, Detail: "up"})
		}
		return out
	}
	on := func(log string) []statelog.Alarm {
		return []statelog.Alarm{{Kind: held, Detail: "held",
			Domains: []statelog.AlarmDomain{{Domains: []string{log}, Detail: "held on " + log}}}}
	}
	type step struct {
		at     time.Duration
		alarms []statelog.Alarm
		// settled, lapsed and past are what the node says then: the kinds standing
		// that have settled, those that had and may yet come back as the same run, and
		// those that are over and still explain an error.
		settled, lapsed, past []statelog.Kind
	}
	const settle, window, explains = statelog.SettledAfter, statelog.RelapseWindow, statelog.ExplainsFor
	for name, steps := range map[string][]step{
		"one that stands": {
			{at: 0, alarms: up(low)},
			{at: settle - time.Second, alarms: up(low)},
			{at: settle, alarms: up(low), settled: []statelog.Kind{low}},
			{at: settle + time.Minute, lapsed: []statelog.Kind{low}},
			{at: settle + time.Minute + window - time.Second, lapsed: []statelog.Kind{low}},
			{at: settle + time.Minute + window, past: []statelog.Kind{low}},
			{at: settle + time.Minute + explains - time.Second, past: []statelog.Kind{low}},
			{at: settle + time.Minute + explains},
		},
		"one gone before it settles": {
			{at: 0, alarms: up(low)},
			{at: settle - time.Second, past: []statelog.Kind{low}},
			{at: settle - time.Second + explains},
		},
		"one that comes and goes": {
			{at: 0, alarms: up(low)},
			{at: time.Minute, past: []statelog.Kind{low}},
			{at: settle, alarms: up(low), settled: []statelog.Kind{low}},
			{at: settle + time.Minute, lapsed: []statelog.Kind{low}},
			{at: settle + window, alarms: up(low), settled: []statelog.Kind{low}},
		},
		"one that comes back once its run is over": {
			{at: 0, alarms: up(low)},
			{at: settle, lapsed: []statelog.Kind{low}},
			{at: settle + window, alarms: up(low)},
			{at: 2*settle + window, alarms: up(low), settled: []statelog.Kind{low}},
		},
		"one that only a person ends": {
			{at: 0, alarms: up(stopped), settled: []statelog.Kind{stopped}},
			{at: time.Second, lapsed: []statelog.Kind{stopped}},
			{at: time.Second + window, past: []statelog.Kind{stopped}},
		},
		"one that moves to another log": {
			{at: 0, alarms: on("pages")},
			{at: settle, alarms: on("tracker"), settled: []statelog.Kind{held}},
			{at: settle + window - time.Second, alarms: on("tracker"), settled: []statelog.Kind{held}},
			{at: settle + window, alarms: on("chat"), settled: []statelog.Kind{held}},
		},
		"one raised on another log as the first is over": {
			{at: 0, alarms: on("pages")},
			{at: settle, lapsed: []statelog.Kind{held}},
			{at: settle + window - time.Minute, alarms: on("tracker"), settled: []statelog.Kind{held}},
			{at: settle + window, alarms: on("tracker")},
			{at: 2*settle + window - time.Minute, alarms: on("tracker"), settled: []statelog.Kind{held}},
		},
		"one beside another": {
			{at: 0, alarms: up(low)},
			{at: settle, alarms: up(low, stopped), settled: []statelog.Kind{low, stopped}},
			{at: settle + time.Minute, alarms: up(stopped), settled: []statelog.Kind{stopped},
				lapsed: []statelog.Kind{low}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := t0
			tracker := statelog.NewTracker(nil, func() time.Time { return clock })
			for _, s := range steps {
				clock = t0.Add(s.at)
				tracker.Observe(t.Context(), s.alarms)
				marks, lapsed, _ := tracker.Marks()
				var settled []statelog.Kind
				for _, m := range marks {
					if m.Settled {
						settled = append(settled, statelog.Kind(m.Kind))
					}
				}
				var just, past []statelog.Kind
				for _, l := range lapsed {
					if l.Settled {
						just = append(just, statelog.Kind(l.Kind))
					} else {
						past = append(past, statelog.Kind(l.Kind))
					}
				}
				if len(marks) != len(s.alarms) || !slices.Equal(settled, s.settled) ||
					!slices.Equal(just, s.lapsed) || !slices.Equal(past, s.past) {
					t.Errorf("%s in, with %v up: settled %v, just cleared %v and over %v, want %v, %v and %v", s.at,
						marks, settled, just, past, s.settled, s.lapsed, s.past)
				}
			}
		})
	}
}

// THE BOX ALARMS ARE DECIDED AT THEIR LINE: a run that fits the line exactly
// and a launch waiting exactly the threshold raise nothing, nor counts holding
// exactly the readings' budget or a node keeping none; a byte or a nanosecond
// past them does.
//
// Mutations, each red: fire at the line rather than past it, at the
// threshold, or at the budget.
func TestTheBoxAlarmsAreDecidedAtTheirLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind    statelog.Kind
		reading statelog.Reading
		fires   bool
	}{
		{statelog.KindBoxLineShort, statelog.Reading{BoxLineHarness: "codex", BoxLine: 1 << 30,
			BoxLineMost: 1 << 30}, false},
		{statelog.KindBoxLineShort, statelog.Reading{BoxLineHarness: "codex", BoxLine: 1 << 30,
			BoxLineMost: 1<<30 + 1}, true},
		{statelog.KindBoxRoomHeld, statelog.Reading{BoxRoomHeld: 1, BoxRoomHeldSeat: "swe",
			BoxRoomHeldFor: statelog.BoxRoomHeldAlarm}, false},
		{statelog.KindBoxRoomHeld, statelog.Reading{BoxRoomHeld: 1, BoxRoomHeldSeat: "swe",
			BoxRoomHeldFor: statelog.BoxRoomHeldAlarm + time.Nanosecond}, true},
		{statelog.KindBoxQuotaHeld, statelog.Reading{BoxQuotaHeld: 1, BoxQuotaHeldSeat: "swe",
			BoxQuotaHeldFor: statelog.BoxRoomHeldAlarm}, false},
		{statelog.KindBoxQuotaHeld, statelog.Reading{BoxQuotaHeld: 1, BoxQuotaHeldSeat: "swe",
			BoxQuotaHeldFor: statelog.BoxRoomHeldAlarm + time.Nanosecond}, true},
		{statelog.KindSealedBoxWaits, statelog.Reading{SealedBoxWaits: 1, SealedBoxSeat: "swe",
			SealedBoxFor: statelog.SealedBoxAlarm}, false},
		{statelog.KindSealedBoxWaits, statelog.Reading{SealedBoxWaits: 1, SealedBoxSeat: "swe",
			SealedBoxFor: statelog.SealedBoxAlarm + time.Nanosecond}, true},
		{statelog.KindSealedBoxWaits, statelog.Reading{SealsPutOff: 1, SealsPutOffSeat: "swe",
			SealsPutOffFor: statelog.SealedBoxAlarm}, false},
		{statelog.KindSealedBoxWaits, statelog.Reading{SealsPutOff: 1, SealsPutOffSeat: "swe",
			SealsPutOffFor: statelog.SealedBoxAlarm + time.Nanosecond}, true},
		{statelog.KindReadingCountsOver, statelog.Reading{ReadingCounts: 2, ReadingCountsHeld: 100,
			ReadingBudget: 100}, false},
		{statelog.KindReadingCountsOver, statelog.Reading{ReadingCounts: 2, ReadingCountsHeld: 101,
			ReadingBudget: 100}, true},
		{statelog.KindReadingCountsOver, statelog.Reading{ReadingCounts: 2, ReadingCountsHeld: 101}, false},
	} {
		raised := slices.Contains(kindsOf(statelog.EvaluateLocal(c.reading)), c.kind)
		if raised != c.fires {
			t.Errorf("%s on %+v raised %v, want %v", c.kind, c.reading, raised, c.fires)
		}
	}
}
