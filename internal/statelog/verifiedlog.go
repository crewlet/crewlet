package statelog

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/words"
)

// VerifiedLog is a [LogReader] over a domain's own log that answers each
// record's BODY, its frame opened and signature checked
// ([recordseal.Verifier.Open], ADR-0031), for readers that decode straight off
// the log rather than through an applier. Opening it here, at the seam every
// such reader is handed, keeps the next reader from forgetting to and
// decoding the frame as an unreadable record.
//
// It is strict, because these readers decide from what they read: a record
// under a key this node does not hold is [ErrRecordUnverified] (fit for the
// applier's filing, not for deciding) and a tampered one [ErrRecordTampered],
// so the caller says it cannot tell.
type VerifiedLog struct {
	Log      LogReader
	Verifier *recordseal.Verifier
}

// VerifiedReader is a [LogReader] whose At answers each record's BODY, what
// every reader that decodes straight off the log must be handed
// ([Standings], [GenerationOpeners], [OwnGeneration], [UnheldTail], a
// reanchor's [ReanchorStream]).
//
// Only a [VerifiedLog], or a type embedding one, satisfies it: the unexported
// method keeps a raw log out at compile time, whose At answers the signed
// frame and so reads every record as undecodable (an evicted node as never
// evicted).
type VerifiedReader interface {
	LogReader
	verifiedBodies()
}

func (VerifiedLog) verifiedBodies() {}

// ErrRecordUnverified is a record signed under a key this node does not hold:
// retained by the applier and reprocessed once the key arrives, and not a
// record anything may decide from until then.
var ErrRecordUnverified = errors.New("statelog: the record is signed under a key this node does not hold")

// ErrRecordTampered is a record whose frame fails under the keys this node
// holds, or bytes that are not a frame at all: not written by this fleet.
var ErrRecordTampered = errors.New("statelog: the record is not signed by this fleet")

// UnopenedRecord is [ErrRecordUnverified] or [ErrRecordTampered] naming the record and the key
// its frame claims: asking again reads the same, and a person needs both to do anything about it.
type UnopenedRecord struct {
	Seq   uint64
	KeyID string
	Err   error
}

func (e *UnopenedRecord) Error() string { return fmt.Sprintf("sequence %d: %v", e.Seq, e.Err) }

func (e *UnopenedRecord) Unwrap() error { return e.Err }

// At answers the body of the record at seq, or why it cannot.
func (v VerifiedLog) At(ctx context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	if v.Log == nil || v.Verifier == nil {
		return "", nil, time.Time{}, false, fmt.Errorf("statelog: a verified log "+
			"needs both a log and a verifier: %w", recordseal.ErrUnsigned)
	}
	subject, framed, storedAt, ok, err := v.Log.At(ctx, seq)
	if err != nil || !ok {
		return subject, nil, storedAt, ok, err
	}
	body, err := OpenRecord(v.Verifier, framed)
	if err != nil {
		return subject, nil, storedAt, true, &UnopenedRecord{Seq: seq, KeyID: recordseal.ClaimedKeyID(framed), Err: err}
	}
	return subject, body, storedAt, true, nil
}

// OpenRecord answers the body of a signed record, [ErrRecordUnverified] or
// [ErrRecordTampered] where it is not one this node may decide from.
func OpenRecord(v *recordseal.Verifier, framed []byte) ([]byte, error) {
	body, verdict := v.Open(framed)
	switch verdict {
	case recordseal.Verified:
		return body, nil
	case recordseal.KeyUnknown:
		return nil, fmt.Errorf("%w (this node holds %s)", ErrRecordUnverified,
			words.And(v.KeyIDs()))
	}
	return nil, ErrRecordTampered
}
