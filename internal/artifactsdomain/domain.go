package artifactsdomain

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// Domain is the artifacts log as the state-log framework sees it.
//
// A DECLARATION: each method answers a question the framework asks before it
// applies anything, and a wrong answer fails silently. The tables decide what a
// donated snapshot scrubs and an identity claim compares; the arbitrated kinds
// where an anchor row is written; whether a record installs a gate, whether one
// this build cannot read stops the applier or is filed for later.
type Domain struct{}

// Name is the register key, the manifest key and the operator's column. NEVER
// renamed.
func (Domain) Name() string { return "artifacts" }

// ArtifactsLogMaxBytes is the ceiling this domain declares for its log, which
// the framework's own suites provision the stream with.
//
// A NODE DOES NOT CREATE THE STREAM AT IT: the broker grants every state log's
// ceiling in full, so the engine sizes them together from Tier A
// (`stream.artifacts_log_max_bytes`, unset deriving a quarter of the tracker
// log's) inside what the broker can grant. FOUR GIBIBYTES is a quarter of the
// tracker's declared default.
const ArtifactsLogMaxBytes = 4 << 30

// ArtifactsMaxRecordBytes is the largest record this domain publishes.
//
// TWO MEBIBYTES: the worst version a publish can name is
// [artifacts.MaxFilesPerVersion] entries, each a path of up to
// [artifacts.MaxPathBytes], a served type, a digest, a key, a size and a script
// policy, about 0.85 MiB of JSON, plus [artifacts.MaxSearchTextBytes] of search
// text, doubled for additive fields. The gate reserve is sized by it, so a
// larger declaration would hold back room no append could use.
const ArtifactsMaxRecordBytes = 2 << 20

// ArtifactsLogDuplicates is the window the broker collapses a repeated
// operation id in: AN OPTIMISATION, NEVER A MECHANISM (the ledger makes a retry
// idempotent). Two minutes, as the tracker's and the pages': it must outlast a
// publisher's retry budget and no longer.
const ArtifactsLogDuplicates = 2 * time.Minute

// Stream is the artifacts log, at the domain's whole budget.
func (Domain) Stream() statelog.StreamSpec {
	return statelog.StreamSpec{
		Name:            topics.ArtifactsLogStream,
		Subjects:        []string{topics.ArtifactsLogWildcard},
		SubjectPrefix:   topics.ArtifactsLogPrefix,
		MaxBytes:        ArtifactsLogMaxBytes,
		MaxRecordBytes:  ArtifactsMaxRecordBytes,
		Duplicates:      ArtifactsLogDuplicates,
		Replay:          statelog.ReplayStrict,
		ArbitratedKinds: arbitratedKinds(),
	}
}

// arbitratedKinds is derived from the enum rather than typed again: a list
// written twice is a kind that arbitrates in one place and not the other.
func arbitratedKinds() []string {
	out := make([]string, 0, len(ObjectKinds))
	for _, k := range ObjectKinds {
		if k.Arbitrated() {
			out = append(out, string(k))
		}
	}
	return out
}

// RecordFields is every versioned field this build reads.
func (Domain) RecordFields() statelog.RecordFields { return versionedFields.Clone() }

// Envelope decodes the half every build can read.
func (Domain) Envelope(payload []byte) (statelog.Envelope, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return statelog.Envelope{}, err
	}
	return frameworkEnvelope(env), nil
}

// frameworkEnvelope is the domain's envelope in the framework's terms: the one
// conversion the domain declaration, the applier's tests and the replay
// harnesses share.
func frameworkEnvelope(env RecordEnvelope) statelog.Envelope {
	return statelog.Envelope{
		Needs:   env.Needs,
		Kind:    string(env.Subject.Kind),
		Subject: env.Subject.framework(),
		Op:      string(env.Op),
		OpID:    env.OpID,
		Gen:     env.Gen,
		Scope:   env.Scope.Resolve(env.Subject),
		Writer:  env.Writer,
	}
}

// InstallsGate reports a record that must STOP the applier where this build
// cannot read it: an eviction by its kind and a purge by its op. A deferred purge is a node that
// goes on serving an artifact every other node has destroyed.
func (Domain) InstallsGate(env statelog.Envelope) bool {
	return ObjectKind(env.Kind).InstallsGate() || OpKind(env.Op) == OpPurge
}

// NodeGate reports a node's eviction or readmission, BY ITS KIND, and
// deliberately not a purge: the purge is an ordinary write the gate reserve and
// the fences a node gate is excused must hold.
func (Domain) NodeGate(env statelog.Envelope) bool {
	return ObjectKind(env.Kind) == KindEviction
}

// EvictionSubject is where a node's evictions and readmissions are published
// on this log, for a node the fleet re-anchored past that never applies an
// eviction written after its applier stopped ([statelog.EvictionProbe]).
func (Domain) EvictionSubject(node string) statelog.Subject {
	return EvictionSubject(node).framework()
}

// Evicts decodes one record from a node's eviction subject: true for an
// eviction, false for the readmission that inverts one.
func (Domain) Evicts(payload []byte) (statelog.NodeGate, error) {
	record, err := Decode(payload)
	if err != nil {
		return statelog.NodeGate{}, fmt.Errorf("artifactsdomain: decode a record from an "+
			"eviction subject: %w", err)
	}
	mutation, err := DecodeMutation(record)
	if err != nil {
		return statelog.NodeGate{}, fmt.Errorf("artifactsdomain: decode the eviction: %w", err)
	}
	eviction, ok := mutation.(Eviction)
	if !ok {
		return statelog.NodeGate{}, fmt.Errorf("artifactsdomain: the record on an eviction "+
			"subject carries a %T", mutation)
	}
	return statelog.NodeGate{By: eviction.EvictedBy, Evicts: !eviction.Readmitted, Stands: eviction.Stands}, nil
}

// Generations is this log's reanchor record.
func (Domain) Generations() statelog.GenerationEncoder { return GenerationRecord{} }

// evictions is the table [Applier] keeps this log's evictions in.
var evictions = statelog.EvictionTable{Name: "artifacts_evictions"}

// SetEvictions leaves exactly evicted, for a reanchor ([statelog.EvictionProbe]).
func (Domain) SetEvictions(ctx context.Context, tx *sql.Tx, _ string, evicted []statelog.EvictionRow) error {
	return evictions.Set(ctx, tx, evicted)
}

// Evictions is every eviction this log's applied rows hold: the rows the trim
// reads to stop counting an evicted node on THIS log once its fence window has
// passed. THIS DOMAIN'S OWN TABLE, because an eviction is a record on this log.
func (Domain) Evictions(ctx context.Context, db store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	var out []statelog.EvictionRow
	err := db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT node_id, at, by, from_position, readmitted_position
			FROM artifacts_evictions ORDER BY node_id`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		out = nil
		for rows.Next() {
			var (
				e          statelog.EvictionRow
				at, from   int64
				readmitted sql.NullInt64
			)
			if err := rows.Scan(&e.NodeID, &at, &e.By, &from, &readmitted); err != nil {
				return err
			}
			e.At = store.DecodeTime(at)
			e.From = uint64(from)
			e.Readmitted = uint64(readmitted.Int64)
			// THE COMPARISON [Fence.Evicted] MAKES, so the trim and the
			// node's own fence never disagree about whether it is back.
			e.Back = readmitted.Valid && readmitted.Int64 > from
			out = append(out, e)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("artifactsdomain: read the evictions on this log: %w", err)
	}
	return out, nil
}

// Tables is every durable table this domain writes, with its class.
//
// THE SCRUB LIST, THE IDENTITY CLAIM AND THE LOCAL SWEEP ARE DERIVED FROM THIS
// MAP, built from the inventories. A reproducible table is Replicated: written
// only by applying a record, from the record and same-log rows, with broker
// instants, so two nodes at one checkpoint hold the same bytes. The ledger is
// Divergent: it travels so an adopter can answer a retry of what its donor
// applied, but its `applied_at` is each node's own. So are a comment record's
// notices (apply_notices.go): whether one is written depends on the batch's
// instant and the epoch's inbox horizon, which two nodes need not share.
func (Domain) Tables() map[string]statelog.TableClass {
	out := make(map[string]statelog.TableClass,
		len(ReproducibleTables)+len(MachineryTables))
	for _, table := range ReproducibleTables {
		out[table] = statelog.Replicated
	}
	for _, table := range MachineryTables {
		out[table] = statelog.Local
	}
	out[Domain{}.OpsTable()] = statelog.Divergent
	out[NoticesTable] = statelog.Divergent
	return out
}

// DeferredTable is where a record this build cannot decode is retained.
func (Domain) DeferredTable() string { return "artifacts_log_deferred" }

// ScopeIndex is the deferred record's blast radius, one row per scope path.
func (Domain) ScopeIndex() string { return "artifacts_log_deferred_scope" }

// OpsTable is the operation ledger: what this node has already applied.
func (Domain) OpsTable() string { return "artifacts_ops" }

// GatesSeatAdmission reports that this domain's health does NOT gate seat
// admission.
//
// FALSE, unlike the tracker's and the pages': a seat reads no artifact on its
// turn path, so a stalled copy must not stop a node admitting seats. The copy
// is still judged (ADR-0079): a stalled strict replay is a fault, its reads are
// refused, and the estate router and serving origin go through a peer.
func (Domain) GatesSeatAdmission() bool { return false }

// ClaimsIdentity reports that every data node's Replicated tables must be
// byte-identical: N copies of one SQL state from one ordered log.
func (Domain) ClaimsIdentity() bool { return true }

// FeedGroup is the artifacts log's wake consumer ([FeedGroup]): a comment
// record carries who it wakes ([CommentNotify]), and the feed derives each
// wake from the committed record (ADR-0012). The trim waits on it.
func (Domain) FeedGroup() string { return FeedGroup }

// BarrierTables is the empty set, DECLARED: the barrier writes no row, and
// stating it keeps "this kind wrote nothing" apart from "nobody classified it".
var BarrierTables = map[string]statelog.TableClass{}
