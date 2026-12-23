package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"
)

// A restored reanchor follows the log from its END ([ReanchorRestored]),
// assuming the log holds nothing these rows lack; but a node whose rows were
// the copy's age may have written past it, records then lost silently. Past
// the copy every record postdates the restore, so the rows hold a prefix of the
// log and the question is its NEWEST row-writing record. Framework records
// (barriers; trimmed records, ADR-0080) write no domain row and carry no
// operation id, so they are stepped over. "Held": the ledger, which travels in
// snapshots ([Domain.OpsTable]) so a donor's applies count, or a retained record
// matches it at any generation up to the rows' ([logRecord.heldBy]). A "no" may be
// false (lost ledger rows, [TailRecord.LedgerLostBefore]; a gate dropped the
// record), costing a refusal the operator overrides ([ReanchorGuard.Discard]); no
// answer skips a record unsaid.

// TailRecord is one record on a log, as a reanchor names it: the newest that writes
// rows this node's do not hold, or that it makes void ([VoidedTail]).
type TailRecord struct {
	Seq      uint64    `json:"seq"`
	Kind     string    `json:"kind"`
	Subject  string    `json:"subject"`
	Writer   string    `json:"writer,omitempty"`
	OpID     string    `json:"op_id,omitempty"`
	StoredAt time.Time `json:"stored_at"`

	// LedgerLostBefore is set when the record's operation was minted before
	// the instant this node's ledger may have lost rows from ([Rows.LostBefore]),
	// so its absence there says nothing and these rows may hold the record
	// after all. Zero when the ledger's silence is conclusive.
	LedgerLostBefore time.Time `json:"ledger_lost_before,omitzero"`
}

// String names the record for a refusal.
func (r TailRecord) String() string {
	writer := r.Writer
	if writer == "" {
		writer = "a writer that did not say who it was"
	}
	return fmt.Sprintf("%s on %s at sequence %d, written by %s as operation %q",
		r.Kind, r.Subject, r.Seq, writer, r.OpID)
}

// UnheldTail walks a log back from last to first and answers its newest record
// that writes rows and that this node's rows, at generation gen, do not hold,
// or nil when they hold it (or there is none); this file's doc says why that
// one record is the whole question.
//
// A record whose envelope does not decode is an error: whether it writes rows
// cannot be told, and a reanchor refuses rather than guesses. log is a
// [VerifiedLog], since the broker holds signed frames that decode as nothing.
func UnheldTail(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	gen uint32, first, last uint64) (*TailRecord, error) {

	t, err := newTables(d, spec)
	if err != nil {
		return nil, err
	}
	for seq := last; seq >= max(first, 1); seq-- {
		_, payload, storedAt, ok, readErr := log.At(ctx, seq)
		if readErr != nil {
			return nil, fmt.Errorf("statelog: read %s's record at %d: %w", t.stream, seq, readErr)
		}
		if !ok {
			// A HOLE: nothing at this sequence writes anything.
			continue
		}
		env, decodeErr := d.Envelope(payload)
		if decodeErr != nil {
			return nil, fmt.Errorf("statelog: %s's record at %d does not decode, so "+
				"whether it writes rows cannot be told: %w", t.stream, seq, decodeErr)
		}
		if frameworkRecord(env.Subject.Kind) {
			continue
		}
		record := logRecord{opID: env.OpID, seq: seq, storedAt: storedAt}
		held := false
		var lostBefore time.Time
		if err := db.Read(ctx, func(tx *sql.Tx) error {
			var readErr error
			if held, readErr = t.appliedRecord(ctx, tx, record, gen); readErr != nil || held {
				return readErr
			}
			if held, readErr = t.retainedRecord(ctx, tx, record, gen); readErr != nil || held {
				return readErr
			}
			// NOT HELD; the watermark, read in the ledger's transaction so
			// no sweep lands between, says whether that is conclusive. An
			// id with no instant reads as minted at zero, before every
			// loss, as the publisher reads it.
			bound, lost, readErr := t.lostBefore(ctx, tx, env.Subject.Kind)
			if readErr == nil && lost && mintedAt(env.OpID).Before(bound) {
				lostBefore = bound.UTC()
			}
			return readErr
		}); err != nil {
			return nil, err
		}
		if held {
			return nil, nil
		}
		return &TailRecord{
			Seq: seq, Kind: env.Kind, Subject: env.Subject.String(), Writer: env.Writer,
			OpID: env.OpID, StoredAt: storedAt.UTC(), LedgerLostBefore: lostBefore,
		}, nil
	}
	return nil, nil
}

// VoidedTail walks a log back from last to the first opener of the generations in lost, and
// answers the newest record written in one of them, an opener itself where there is no later
// one, or nil where the log holds none: what a reanchor done again makes void, lost being
// the numbers whose records of this node's the log lost ([Repeat.Lost]).
//
// BY THE GENERATION A RECORD SAYS, NEVER ITS PLACE: one that a node which had not learned
// of that opener wrote after it, in a lower one, is the history these rows go on along.
// Where that opener was a restored log's its writer may have been told it was overtaken.
// A retry under the operation's id still lands once: one written in the opener's generation
// is void here, and a later one finds the first in the ledger.
func VoidedTail(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log StandingLog,
	lost []uint32, last uint64) (*TailRecord, error) {

	first := uint64(0)
	for _, gen := range lost {
		opener, _, err := generationAt(ctx, d, spec, enc, log, gen)
		if err != nil {
			return nil, err
		}
		if opener.seq > 0 && (first == 0 || opener.seq < first) {
			first = opener.seq
		}
	}
	for seq := last; first > 0 && seq >= first; seq-- {
		_, payload, storedAt, ok, err := log.At(ctx, seq)
		if err != nil {
			return nil, fmt.Errorf("statelog: read %s's record at %d: %w", spec.Name, seq, err)
		}
		if !ok {
			continue
		}
		env, err := d.Envelope(payload)
		if err != nil {
			return nil, fmt.Errorf("statelog: %s's record at %d does not decode, so which "+
				"generation it was written in cannot be told: %w", spec.Name, seq, err)
		}
		if frameworkRecord(env.Subject.Kind) || !slices.Contains(lost, env.Gen) {
			continue
		}
		return &TailRecord{Seq: seq, Kind: env.Kind, Subject: env.Subject.String(), Writer: env.Writer,
			OpID: env.OpID, StoredAt: storedAt.UTC()}, nil
	}
	return nil, nil
}
