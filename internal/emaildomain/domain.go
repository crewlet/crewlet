package emaildomain

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// Domain is the email log as the state-log framework sees it: a strict, identity-claiming
// domain.
type Domain struct{}

// Name is the register key, the manifest key and the operator's column. Never renamed.
func (Domain) Name() string { return "email" }

// EmailLogMaxBytes is the ceiling this domain declares for its log, which the framework's
// own suites provision the stream with; a node sizes it from Tier A
// (`stream.email_log_max_bytes`, config.DefaultEmailLogMaxBytes).
const EmailLogMaxBytes = 512 << 20

// MaxRecordBytes is the largest record this domain publishes: 384 KiB, measured
// ([TestTheLargestRecordFitsWhatTheLogAdmits]). The largest is an email to a hundred
// agents, as many as one may be written to (RFC 5321, section 4.5.3.1.8): a row for each,
// 353 KB with every word at its longest. The log's gate reserve is sized by this, and at
// 384 KiB it stays under a sixteenth of even the smallest log.
const MaxRecordBytes = 384 << 10

// EmailLogDuplicates is the broker's duplicate window: every strict log's two minutes,
// which outlasts a publisher's retry budget.
const EmailLogDuplicates = 2 * time.Minute

// LinearizableReadsPerSeatDay is this log's read model, which `census_drift` holds the log
// to. A barrier is written where this node's rows lack an email, and where a call of the
// engine's comes to nothing ([Book.settle]): a second mail server ends the wake that the
// first one ended, or an agent closes an email that is closed. That is one for an email as a
// rule. 100 is half of the 200 emails that a company receives in a day where it sets no
// budget: the alarm speaks at twice what is declared, so a company whose one agent gets all
// of them is not told that its log is too busy.
const LinearizableReadsPerSeatDay = 100

// Stream is the email log, at the domain's whole budget.
func (Domain) Stream() statelog.StreamSpec {
	return statelog.StreamSpec{
		Name:            topics.EmailLogStream,
		Subjects:        []string{topics.EmailLogWildcard},
		SubjectPrefix:   topics.EmailLogPrefix,
		MaxBytes:        EmailLogMaxBytes,
		MaxRecordBytes:  MaxRecordBytes,
		Duplicates:      EmailLogDuplicates,
		Replay:          statelog.ReplayStrict,
		ArbitratedKinds: arbitratedKinds(),
	}
}

// arbitratedKinds is derived from the enum rather than typed again.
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
	return statelog.Envelope{
		Needs: env.Needs, Kind: string(env.Subject.Kind), Subject: env.Subject.framework(),
		Op: string(env.Op), OpID: env.OpID, Gen: env.Gen,
		Scope: env.Subject.scope(), Writer: env.Writer,
	}, nil
}

// InstallsGate reports a record that must stop the applier where this build cannot read
// it: a node's eviction. A deletion is none. One this build can't read is retained like
// any other record, and from then on this node answers nothing from its copy ([Book]).
func (Domain) InstallsGate(env statelog.Envelope) bool {
	return ObjectKind(env.Kind).InstallsGate()
}

// NodeGate reports a node's eviction or readmission, by its kind.
func (Domain) NodeGate(env statelog.Envelope) bool { return ObjectKind(env.Kind) == KindEviction }

// EvictionSubject is where a node's evictions are published on this log.
func (Domain) EvictionSubject(node string) statelog.Subject {
	return EvictionSubject(node).framework()
}

// Evicts decodes one record from a node's eviction subject: true for an eviction, false
// for the readmission that inverts one.
func (Domain) Evicts(payload []byte) (statelog.NodeGate, error) {
	record, err := Decode(payload)
	if err != nil {
		return statelog.NodeGate{}, fmt.Errorf("emaildomain: decode a record from an eviction subject: %w", err)
	}
	eviction, err := decodePayload[Eviction](record)
	if err != nil {
		return statelog.NodeGate{}, err
	}
	return statelog.NodeGate{By: eviction.EvictedBy, Evicts: !eviction.Readmitted, Stands: eviction.Stands}, nil
}

// Generations is this log's reanchor record.
func (Domain) Generations() statelog.GenerationEncoder { return GenerationRecord{} }

// evictions is the table [Applier] keeps this log's evictions in.
var evictions = statelog.EvictionTable{Name: "email_evictions"}

// SetEvictions leaves exactly evicted, for a reanchor ([statelog.EvictionProbe]).
func (Domain) SetEvictions(ctx context.Context, tx *sql.Tx, _ string, evicted []statelog.EvictionRow) error {
	return evictions.Set(ctx, tx, evicted)
}

const evictionRows = `SELECT node_id, at, by, from_position, readmitted_position FROM email_evictions ORDER BY node_id`

// Evictions is every eviction this log's applied rows hold, which the trim reads to stop
// counting an evicted node here.
func (Domain) Evictions(ctx context.Context, db store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	var out []statelog.EvictionRow
	err := db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, evictionRows)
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
			// The comparison [Fence.Evicted] makes, so the two never disagree.
			e.Back = readmitted.Valid && readmitted.Int64 > from
			out = append(out, e)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("emaildomain: read the evictions on this log: %w", err)
	}
	return out, nil
}

// Tables is every durable table this domain writes, with its class: the scrub list, the
// identity claim and the local sweep all derive from it.
func (Domain) Tables() map[string]statelog.TableClass {
	out := make(map[string]statelog.TableClass, len(ReproducibleTables)+len(MachineryTables))
	for _, table := range ReproducibleTables {
		out[table] = statelog.Replicated
	}
	for _, table := range MachineryTables {
		out[table] = statelog.Local
	}
	out[Domain{}.OpsTable()] = statelog.Divergent
	return out
}

// DeferredTable is where a record this build cannot decode is retained.
func (Domain) DeferredTable() string { return "email_log_deferred" }

// ScopeIndex is the deferred record's blast radius, one row per scope path.
func (Domain) ScopeIndex() string { return "email_log_deferred_scope" }

// OpsTable is the operation ledger.
func (Domain) OpsTable() string { return "email_ops" }

// GatesSeatAdmission reports that no seat depends on this copy: strangers cause this
// log's records, and a flood of them must not keep an agent from starting.
func (Domain) GatesSeatAdmission() bool { return false }

// ClaimsIdentity reports that every node's Replicated tables are byte-identical.
func (Domain) ClaimsIdentity() bool { return true }

// FeedGroup is empty: no record on this log wakes a seat. An email that is due says so in
// its own row, and a mail server reads which are ([Book.Due]).
func (Domain) FeedGroup() string { return "" }
