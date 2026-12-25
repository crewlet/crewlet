package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// A restored reanchor follows the log from its END ([ReanchorRestored]),
// assuming the log holds nothing these rows lack; but a node whose rows were
// the copy's age may have written past it, records then lost silently. Past
// the copy every record postdates the restore, so the rows hold a prefix of the
// log and the question is its NEWEST row-writing record. Framework records
// (barriers; trimmed records, ADR-0080) write no domain row, and a node gate stays
// taken ([DecidedGates.Since]), so they are stepped over. "Held": the ledger, which travels in
// snapshots ([Domain.OpsTable]) so a donor's applies count, or a retained record
// matches it at any generation up to the rows' ([logRecord.heldBy]). A "no" may be
// false (lost ledger rows, [TailRecord.LedgerLostBefore]; a gate dropped the
// record), costing a refusal the operator overrides ([ReanchorGuard.Discard]). A
// record that cannot be read ends the walk in an error, never in a "yes".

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

// MissingRecord is a sequence between the ends of a log that keeps every record between them
// ([ReplayStrict], as every domain that claims an identity keeps its own) which holds none:
// the broker lost it, or a trim took it since the ends were read.
type MissingRecord struct {
	Stream string
	Seq    uint64
}

func (m *MissingRecord) Error() string {
	return fmt.Sprintf("%s holds no record at %d, between its ends when they were read: a trim removed "+
		"it since, or the broker lost it", m.Stream, m.Seq)
}

// WalkRemedy is what to do about a reanchor whose walk over the log ended on fault
// ([UnheldTail], [VoidedTail]), opened saying that its generation is on the log already.
//
// A RECORD THE BROKER LOST IS NOT READ BY ASKING AGAIN, nor by the discard flag, which
// accepts what the walk names and not what nobody can: so that one names what does help.
func WalkRemedy(fault error, opened bool) string {
	var missing *MissingRecord
	if !errors.As(fault, &missing) {
		return "Check the broker and re-run"
	}
	evict := ""
	if opened {
		evict = ", and evict this node (crewlet retention evict), which abandons the generation it opened"
	}
	return fmt.Sprintf("%s holds no record at %d. Re-run once in case a trim just removed it. If the broker "+
		"lost it, a re-run refuses every time, with the discard flag too: let a stream member that still holds "+
		"it lead and re-run, or replace this node's rows with another node's (stop it, "+MoveAside+
		" and start it again), which gives up what only this node's rows hold%s", missing.Stream, missing.Seq, evict)
}

// UnheldTail walks a log back from last to first and answers its newest record
// that writes rows and that this node's rows, at generation gen, do not hold,
// or nil when they hold it (or there is none); this file's doc says why that
// one record is the whole question.
//
// A record whose envelope does not decode is an error: whether it writes rows
// cannot be told, and a reanchor refuses rather than guesses. So is a sequence that
// holds none, between the log's ends first and last ([MissingRecord]). log is a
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
			return nil, fmt.Errorf("statelog: whether a record there writes rows cannot be told: %w",
				&MissingRecord{Stream: t.stream, Seq: seq})
		}
		env, decodeErr := d.Envelope(payload)
		if decodeErr != nil {
			return nil, fmt.Errorf("statelog: %s's record at %d does not decode, so "+
				"whether it writes rows cannot be told: %w", t.stream, seq, decodeErr)
		}
		if frameworkRecord(env.Subject.Kind) || d.NodeGate(env) {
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

// RepeatVoids is which records of a log a reanchor done again makes void: those of a generation
// strictly between From and Opens ([reanchorRow]) standing past After, up to Last.
type RepeatVoids struct {
	From, Opens uint32
	After, Last uint64

	// Node is the node re-anchoring, Gone whether it goes on without a peer
	// ([Standings.Gone]), nil where the domain evicts nobody, and Below what that is asked by.
	Node  string
	Gone  func(ctx context.Context, node string, below uint64) (bool, error)
	Below uint64
}

// VoidedTail walks a log back over v and answers the newest record a reanchor done again
// ([Repeat]) would make void with nobody asked, nil where it holds none.
//
// EVERY GENERATION THE REANCHOR'S ROW VOIDS, not the lost numbers alone, whether or not
// its opener is on the log: another node may have opened one in between, and works in it
// over a restore that took the later one. By what a record SAYS, never its place: one in
// a lower generation is history these rows go on along. Two kinds go unnamed: an evicted
// node's, whose generation is abandoned ([ReanchorInputs.Abandoned]), and an opener of
// this node's own, which no other node's rows rest on. A sequence that holds none is an
// error ([MissingRecord]), since what it said cannot be told: never one the trim took,
// since only a log that still holds what follows the rows is repeated ([RepeatOf]).
func VoidedTail(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log VerifiedReader,
	v RepeatVoids) (*TailRecord, error) {

	evicted := map[string]bool{}
	for seq := v.Last; seq > v.After; seq-- {
		subject, payload, storedAt, ok, err := log.At(ctx, seq)
		if err != nil {
			return nil, fmt.Errorf("statelog: read %s's record at %d: %w", spec.Name, seq, err)
		}
		if !ok {
			return nil, fmt.Errorf("statelog: which generation a record there was written in cannot be told: %w",
				&MissingRecord{Stream: spec.Name, Seq: seq})
		}
		env, err := d.Envelope(payload)
		if err != nil {
			return nil, fmt.Errorf("statelog: %s's record at %d does not decode, so which "+
				"generation it was written in cannot be told: %w", spec.Name, seq, err)
		}
		if frameworkRecord(env.Subject.Kind) || env.Gen <= v.From || env.Gen >= v.Opens {
			continue
		}
		if opener, _ := enc.GenerationSubject(env.Gen); env.Writer == v.Node && subject == wireSubject(spec.SubjectPrefix, opener) {
			continue
		}
		gone, asked := evicted[env.Writer]
		if !asked && env.Writer != "" && v.Gone != nil {
			if gone, err = v.Gone(ctx, env.Writer, v.Below); err != nil {
				return nil, fmt.Errorf("statelog: read whether %s, which wrote %s's record at %d, is evicted: %w",
					env.Writer, spec.Name, seq, err)
			}
			evicted[env.Writer] = gone
		}
		if gone {
			continue
		}
		return &TailRecord{Seq: seq, Kind: env.Kind, Subject: env.Subject.String(), Writer: env.Writer,
			OpID: env.OpID, StoredAt: storedAt.UTC()}, nil
	}
	return nil, nil
}
