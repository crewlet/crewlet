package usage

import (
	"context"
	"database/sql"
	"time"

	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// Domain is the usage domain as the state-log framework sees it.
//
// THE FRAMEWORK'S ONE COMPACTED DOMAIN: a keyed table rather than a log, so no
// arbitration, no operation ledger, no identity claim, no seat gating and no
// generation record ([GenerationRecord]). EVERY DATA NODE is a writer. It
// derives its own days alone, which is what the node in the subject buys, and
// puts back any node's that the log lost (putback.go). A node
// without `data` is no writer at all, since its spend is counted in its custody
// keeper's day (see the package doc).
type Domain struct{}

// Name is the register key, the manifest key and the operator's own column.
func (Domain) Name() string { return "usage" }

const (
	// History is how far back a node's day is kept: on the stream (its age
	// bound) and in every data node's rows (the apply's own horizon).
	//
	// A HUNDRED AND EIGHTY-ONE DAYS, and the arithmetic is the offered
	// range rather than a round number: a spend window reaches back ninety
	// days and compares itself with the ninety before it, and the day
	// before THAT is the one a window cut on a clock that moved can touch.
	// Anything shorter answers a ninety-day comparison with a silently
	// empty previous half — which is the bug this domain replaced.
	History = 181 * 24 * time.Hour

	// FlushInterval is how often a data node re-derives the days that moved
	// and publishes what changed.
	//
	// FIFTEEN SECONDS, the staleness of "today" in the fleet's rows, and it is
	// the cadence the live budget meters are pushed on: a spend figure that
	// trailed the meter above it by more than one of the meter's own
	// refreshes would read as two different numbers. A tick that finds
	// nothing moved costs a read of the re-derive marks, two of the day cuts
	// (usage_day_windows) and two counts per day; a moved day adds its
	// derivation and one [Applied] read per changed object.
	FlushInterval = 15 * time.Second

	// ReadsPerSeatDay is how many (page, via) entries one seat-day record
	// carries.
	//
	// TWO HUNDRED AND FIFTY-SIX, and what it bounds is ONE RECORD: an entry is
	// a few hundred bytes plus its query (at most [knowledge.MaxQueryBytes]), so
	// a seat-day at the cap is under 1 MiB even escaped, far under
	// [LogMaxRecordBytes], as TestAFullSeatDayRecordFitsOneMessage measures. The
	// most-read survive; what was dropped is counted on the record.
	//
	// It does NOT bound the stream: [LogMaxBytes] is sized from busy seat-days,
	// and a fleet whose every seat reached this cap would outgrow it, which the
	// headroom alarm reports and `stream.usage_log_max_bytes` raises.
	ReadsPerSeatDay = 256

	// ReadersPerRepoDay is how many readers one repo_read record carries —
	// one unit repository's day on one node.
	//
	// A THOUSAND AND TWENTY-FOUR, and what it bounds is ONE RECORD. An entry
	// is a principal of at most 255 bytes, a seat handle of at most 64, two
	// words and three figures: under 2 KiB even escaped, a record at the cap
	// under 2 MiB, far under [LogMaxRecordBytes], as
	// TestAFullRepoReadRecordFitsOneMessage measures. It is past the readers
	// any unit's repository has (its subtree's seats and leads, persons
	// through their credentials, its tokens). The most-read survive, and what
	// was dropped is counted on the record, so an answer says it lost readers.
	ReadersPerRepoDay = 1_024

	// ToolsPerSeatDay is how many (server, tool) entries one seat-day record
	// carries.
	//
	// FIVE HUNDRED AND TWELVE, and like [ReadsPerSeatDay] what it bounds is
	// ONE RECORD. An entry is two names (a server at most 32 characters, a tool
	// at most the 64 a harness accepts, never escaped) and six figures: under
	// 300 bytes, a seat-day at the cap under 150 KiB beside its reads, as
	// TestAFullSeatDayRecordFitsOneMessage measures. It is four times the 128
	// tools OpenAI's API takes in one request. The most-called survive, and
	// what was dropped is counted on the record.
	ToolsPerSeatDay = 512

	// LedgerPerSeatDay is how many (wake, outcome) rows one seat-day record
	// carries: a wake is a kind and a reason (or a schedule's name) under 100
	// bytes, so a row is under 300 and the cap under 40 KiB beside the tools.
	// A seat woken in more than forty distinct ways a day keeps its busiest.
	LedgerPerSeatDay = 128

	// RefusalsPerSeatDay is how many (server, tool, class) refusal rows one
	// seat-day record carries: half [ToolsPerSeatDay], since a refusal row is a
	// tool's calls under one class and a seat refused hundreds of distinct tools
	// a day is a seat whose tools are misconfigured, which the busiest rows say.
	RefusalsPerSeatDay = 256

	// LogMaxBytes is the ceiling this domain declares for its stream, which
	// the framework's own suites provision it with; a node sizes it from
	// Tier A (`stream.usage_log_max_bytes`) instead.
	//
	// ONE GIBIBYTE: the stream holds one message per (node, day, object)
	// for [History], so its size is a census rather than a rate. Three nodes,
	// forty seats and twenty schedules, every seat working every day, is
	// 60 × 3 × 181 ≈ 32 600 messages; at a busy seat-day's ≈ 9.5 KiB that is
	// about 320 MB. Ten unit repositories read daily on three nodes by a dozen
	// readers each add ≈ 5 400 messages of about 2.3 KiB, some 13 MB. A
	// gibibyte is three times the two together. Crossing it REFUSES an append
	// and raises the log's headroom alarm rather than dropping the oldest day.
	LogMaxBytes = 1 << 30

	// LogMaxRecordBytes is the largest record this domain publishes
	// ([statelog.StreamSpec.MaxRecordBytes]).
	//
	// THE LARGEST THE TRANSPORT CARRIES ([statelog.MaxTransportRecordBytes]):
	// this log claims no identity and keeps no gate reserve, so the declaration
	// only says where the publisher and the broker refuse. Records are bounded
	// far below it by their own caps ([ReadsPerSeatDay]; a schedule-day's fires of
	// about 150 bytes, one per cron minute, and at most the week's a fleet that
	// was down records as missed on the day it is back, 11 520 in all;
	// [ReadersPerRepoDay], under 2 MiB), so a record that does
	// meet the refusal is one no retry places, and the publisher says so once
	// rather than every tick ([Publisher]).
	LogMaxRecordBytes = statelog.MaxTransportRecordBytes

	// LogDuplicates is the window the broker collapses a repeated op id in.
	//
	// An optimisation: nothing here relies on it, because the apply is
	// idempotent under its position guard. Two minutes, the window every state
	// log uses — long enough to outlast a publisher's retry budget and no
	// longer.
	LogDuplicates = 2 * time.Minute
)

// Stream is the usage domain's compacted changelog, at the domain's whole
// budget.
func (Domain) Stream() statelog.StreamSpec {
	return statelog.StreamSpec{
		Name:           topics.UsageLogStream,
		Subjects:       []string{topics.UsageLogWildcard},
		SubjectPrefix:  topics.UsageLogPrefix,
		MaxBytes:       LogMaxBytes,
		MaxRecordBytes: LogMaxRecordBytes,
		MaxPerSubject:  1,
		// THE STREAM FORGETS A DAY WHEN THE ROWS DO, but for a day's meters,
		// whose row outlives its message: a node that cannot replay from
		// the first record adopts a peer's snapshot, rows and all.
		MaxAge:     History,
		Duplicates: LogDuplicates,
		Replay:     statelog.ReplayCompacted,
		// NO ARBITRATED KIND, so the applier keeps no anchor of a subject: a write
		// here is conditional, and reads what it expects off the log itself
		// ([Publisher.append]). Declared, a kind also promises its caller the
		// position a write took, which only an operation ledger can answer for
		// (statelogtest refuses it without one). This writer reports none, and
		// decides a write whose answer was lost again on the rows.
		ArbitratedKinds: nil,
	}
}

// RecordFields is every versioned field this build reads.
func (Domain) RecordFields() statelog.RecordFields { return versionedFields.Clone() }

// Envelope decodes the half every build can read.
func (Domain) Envelope(payload []byte) (statelog.Envelope, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return statelog.Envelope{}, err
	}
	return statelog.Envelope{
		Needs: env.Needs,
		Kind:  string(env.Subject.Kind),
		// THE WRITER'S IDENTITY for a kind this build does not know — the
		// key a deferred record supersedes on. See [RecordEnvelope.Wire].
		Subject: env.Wire(),
		OpID:    env.OpID,
		Gen:     env.Gen,
		Scope:   env.Scope,
		Writer:  env.Writer,
	}, nil
}

// InstallsGate reports a record that must STOP the applier where it needs a
// field this build does not read.
//
// FALSE, ALWAYS: a usage record never licenses dropping any other record. A
// node that defers one serves a day that is a flush behind, which is what a
// compacted domain tolerates by construction.
func (Domain) InstallsGate(statelog.Envelope) bool { return false }

// NodeGate reports a node's eviction or readmission: FALSE, ALWAYS. This
// domain claims no identity, so no node is counted on its log and none is
// evicted from it — a record here flagged a node gate is a mistake the
// publisher refuses rather than one it lets past the fences.
func (Domain) NodeGate(statelog.Envelope) bool { return false }

// Tables is every durable table this domain writes, with its class.
//
// NOTHING IS `Replicated`: every row table is written only by applying a
// committed record and travels inside a snapshot, but two nodes legitimately
// hold different days — one joined last month — so none of them is in the
// identity claim.
func (Domain) Tables() map[string]statelog.TableClass {
	return map[string]statelog.TableClass{
		"usage_turns":               statelog.Divergent,
		"usage_tokens":              statelog.Divergent,
		"usage_reads":               statelog.Divergent,
		"usage_schedule_runs":       statelog.Divergent,
		"usage_schedule_superseded": statelog.Divergent,
		"usage_person_tokens":       statelog.Divergent,
		"usage_tool_calls":          statelog.Divergent,
		"usage_turn_ledger":         statelog.Divergent,
		"usage_tool_refusals":       statelog.Divergent,
		"usage_repo_read_days":      statelog.Divergent,
		"usage_repo_reads":          statelog.Divergent,
		"usage_meter_days":          statelog.Divergent,
		"usage_meter_agent_days":    statelog.Divergent,

		"usage_log_deferred":       statelog.Local,
		"usage_log_deferred_scope": statelog.Local,
	}
}

// DeferredTable is where a record this build cannot decode is retained.
func (Domain) DeferredTable() string { return "usage_log_deferred" }

// ScopeIndex is the deferred record's blast radius, one row per scope path.
func (Domain) ScopeIndex() string { return "usage_log_deferred_scope" }

// OpsTable is EMPTY: the apply is a total function under a monotone position
// guard, and nothing waits on a usage record — a node publishes its day for the
// fleet, not for a caller. The framework asserts that pairing.
func (Domain) OpsTable() string { return "" }

// GatesSeatAdmission reports that a seat does NOT depend on this domain's
// copy: a node behind on usage answers spend a flush late, which is a coverage
// number and never a reason to withhold or move a company's seats. Its copy is
// still judged, and a wrong one — not one that is behind — goes out of service
// on its own, its seats untouched — ADR-0079.
func (Domain) GatesSeatAdmission() bool { return false }

// ClaimsIdentity reports that two nodes at one checkpoint are NOT asserted to
// hold the same rows, because per-node coverage differs by construction.
func (Domain) ClaimsIdentity() bool { return false }

// FeedGroup is EMPTY: this domain has no wake feed.
//
// A node's day is news to nobody — every turn it counts already woke whoever
// it was going to on its own log — so there is no consumer here for the trim
// to wait on, and its `feed_ack_floor` term reports absent rather than zero.
// Stated rather than inferred from the compaction, because "is compacted" and
// "notifies nobody" are two facts that merely coincide here.
func (Domain) FeedGroup() string { return "" }

// NewRows builds the publisher's read seam for this domain.
//
// The guards answer FALSE for both, and that is this domain's answer rather
// than an omission: an object is created by its first record and there is no
// deletion marker, since a day leaves by the horizon rather than by a record.
//
// spec is the log the publisher writes, whose checkpoint the seam reads.
func NewRows(db store.ReplicatedReader, spec statelog.StreamSpec) (statelog.Rows, error) {
	return statelog.NewRows(db, Domain{}, spec,
		func(context.Context, *sql.Tx, statelog.Subject) (bool, bool, error) {
			return false, false, nil
		})
}

// Fence is this domain's write fence: OPEN to an evicted node, and the framework's own
// at zero.
//
// An evicted node's usage is still what its seats did: its turns ran and its
// tokens were spent, and a fence here would erase that history from every
// peer. This domain installs no apply gate, so nothing would drop the record
// anyway.
type Fence struct {
	// Ends and Committed are [statelog.ZeroFence]'s reads.
	Ends      func(context.Context) (statelog.LogEnds, error)
	Committed func() statelog.Position
}

// Evicted implements [statelog.Fence]. See the type doc for why it is open.
func (Fence) Evicted(context.Context) (bool, error) { return false, nil }

// ClearForZero implements [statelog.Fence]: an object the log holds nothing of is
// written over whatever this node's rows hold, so they must hold every record the log
// ever took of it ([statelog.ZeroFence]).
//
// NO PUBLISHED FLOOR IS ASKED: it is a sequence at the generation of the node that
// trimmed, and each node opens its generations of this log alone, so a node at a lower
// one would be refused every new day for as long as it stays there. The log's first
// sequence says it all: it is read after the object was found gone, and only a trim or
// its age, which take the front of a log, removes the last record of one.
func (f Fence) ClearForZero(ctx context.Context, cursor statelog.Position) error {
	return statelog.ZeroFence{
		Evicted: f.Evicted, Ends: f.Ends, Committed: f.Committed,
		Floor: func(context.Context, uint32) (uint64, error) { return 0, nil },
	}.ClearForZero(ctx, cursor)
}

// Gates answers whether a durable record produced rows on no node. NOTHING
// GATES A USAGE RECORD, which [Applier.Gated] states from the applier's side.
type Gates struct{}

// NewGates builds it.
func NewGates() Gates { return Gates{} }

// GatedAt implements [statelog.Gates]. The record's body is not read: no
// marker exists that a payload could name.
func (Gates) GatedAt(context.Context, statelog.Subject, string, string, statelog.Position,
	[]byte) (statelog.Reason, bool, error) {
	return "", false, nil
}

// THE FRAMEWORK'S SEAMS, held at compile time: the engine's register wires
// each of these by its interface, so a signature the framework moves under
// them is a build failure here rather than a register entry that no longer
// compiles in a package nobody built.
var (
	_ statelog.Domain            = Domain{}
	_ statelog.Applier           = Applier{}
	_ statelog.Fence             = Fence{}
	_ statelog.Gates             = Gates{}
	_ statelog.GenerationEncoder = GenerationRecord{}
)
