package store

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"
)

// now is this node's own clock, for a row it stamps and judges itself (a
// custody batch's settle, a backup's copy): state only this node agrees on.
// No history read and no event-log sweep reads it: those count on the fleet's
// time ([asked], [EventLog.Purge]).
func now() time.Time { return time.Now().UTC() }

// ErrUnasked is a history read that pins no instant to be asked at: the store
// reads no clock for one, so its asker pins both edges ([asked]).
var ErrUnasked = errors.New("store: a history read pins the instants it is asked at")

// asked is a read's two instants, as its asker pinned them from ONE reading
// of the fleet's time (fleettime.Clock.AskedAt): every horizon is counted back
// from floorAt, the earliest, so no row inside it is hidden; at, the latest,
// caps the newest rows and labels the answer. Pinned once per question and
// sent to every node, so each floors and caps where the asker did. Either
// unset is refused, naming it.
func asked(floorAt, at time.Time) (time.Time, time.Time, error) {
	floorAt, err := askedFloor(floorAt)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if at.IsZero() {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: At is unset; pin it with FloorAt from one "+
			"fleettime.Clock.AskedAt reading", ErrUnasked)
	}
	return floorAt, at.UTC(), nil
}

// historyFloor is the encoded bottom of the history a read asked at floorAt
// answers, [EventHistory] below it, or the refusal of an unset one.
func historyFloor(floorAt time.Time) (int64, error) {
	floorAt, err := askedFloor(floorAt)
	if err != nil {
		return 0, err
	}
	return EncodeTime(floorAt.Add(-EventHistory)), nil
}

// askedFloor is [asked] for a read capped by nothing: floorAt alone.
func askedFloor(floorAt time.Time) (time.Time, error) {
	if floorAt.IsZero() {
		return time.Time{}, fmt.Errorf("%w: FloorAt is unset; pin it from a "+
			"fleettime.Clock.AskedAt reading's earliest edge", ErrUnasked)
	}
	return floorAt.UTC(), nil
}

// EncodeTime converts an instant to the storage encoding: microseconds since
// the Unix epoch, UTC.
//
// Integers rather than ISO-8601 text because ordering is load-bearing here.
// Keyset paging compares (event_time, event_id) as a tuple, and the same
// instant written "…T12:00:00+00:00" sorts AFTER itself written naive — so a
// text column silently interleaves rows a reader is paging through. Integer
// microseconds is also exactly the resolution TIMESTAMPTZ carried, so the
// encoding trades no precision for that guarantee.
func EncodeTime(t time.Time) int64 { return t.UTC().UnixMicro() }

// DecodeTime converts the storage encoding back to an instant, always UTC.
func DecodeTime(micros int64) time.Time { return time.UnixMicro(micros).UTC() }

// NullText maps a Go string onto a nullable TEXT column, sending NULL for the
// zero value.
//
// This is the boundary half of the nullable-work_key design: where a
// Postgres schema would write `UNIQUE(a, b) WHERE b <> ”` to mean "an empty b is
// legitimately unconstrained", the schema here writes a PLAIN unique index
// over a nullable column and stores NULL for that case. SQL treats NULLs as
// distinct, so the semantics are identical — and a plain index is the only
// thing a bare `ON CONFLICT (a, b)` can target, which is what makes the whole
// advisory-lock-and-WHERE-NOT-EXISTS idiom unnecessary.
//
// Callers keep the Go zero value on both sides: "" goes in, "" comes back.
func NullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Text reads a nullable TEXT column back as a Go string, mapping NULL to "".
// The inverse of NullText; see there for why the mapping exists.
func Text(v sql.NullString) string {
	if !v.Valid {
		return ""
	}
	return v.String
}

// NullTime maps an instant onto a nullable timestamp column, sending NULL for
// the zero time. A zero time.Time is "no deadline / never happened", which is
// what NULL means in every nullable timestamp column in the schema — writing
// its epoch encoding instead would record the year 1 as a real instant.
func NullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return EncodeTime(t)
}

// TimeAt reads a nullable timestamp column back, mapping NULL to the zero
// time.
func TimeAt(v sql.NullInt64) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return DecodeTime(v.Int64)
}

// ErrVectorDimension reports an embedding whose width is not the one the
// active configuration declared.
var ErrVectorDimension = errors.New("store: embedding dimension mismatch")

// ErrVectorNotFinite reports an embedding holding a NaN or an infinity.
//
// A SEPARATE SENTINEL FROM ErrVectorDimension because the two want opposite
// answers from a caller. A wrong width is a configuration fault — the company
// changed embedding model and something did not follow — and failing the write
// is right, because the next one will be wrong the same way. A non-finite
// component is one bad response from a provider, and failing the write would
// cost the row: the learning subsystem's whole premise is that a transient
// embeddings problem must never cost an episode. So callers store NULL and log,
// which is exactly what they already do when the provider is unreachable.
var ErrVectorNotFinite = errors.New("store: embedding holds a non-finite value")

// EncodeVector packs an embedding into the byte layout the vector columns
// hold: little-endian float32, no header, byte-identical to Turso's vector32().
//
// The width is checked against the configured dimension, not baked into the
// column type: a `vector(N)` column is fixed at creation and the schema is
// forward-only, so a width guessed at migrate time makes every later insert
// raise. Here a mismatch is one error on one insert.
//
// Finiteness is checked here, not tolerated on read: a NaN or infinity makes
// vector_distance_cos answer 0, a PERFECT match, so the row sorts ahead of
// every genuine hit. The read path drops such rows (learning.cosine) only
// AFTER spending a slot of the LIMIT on one. Refusing it here keeps it out.
func (d *DB) EncodeVector(v []float32) ([]byte, error) {
	if d == nil {
		return nil, ErrNoEstate
	}
	// READ ONCE, then compared and reported: the width is re-stated by every
	// config apply, and reading it twice could refuse a vector against one
	// width and name another in the error.
	if dim := d.EmbeddingDim(); dim > 0 && len(v) != dim {
		return nil, fmt.Errorf("%w: got %d, configured %d",
			ErrVectorDimension, len(v), dim)
	}
	out := make([]byte, 4*len(v))
	for i, f := range v {
		f64 := float64(f)
		if math.IsNaN(f64) || math.IsInf(f64, 0) {
			return nil, fmt.Errorf("%w: component %d of %d is %v",
				ErrVectorNotFinite, i, len(v), f)
		}
		binary.LittleEndian.PutUint32(out[4*i:], math.Float32bits(f))
	}
	return out, nil
}

// DecodeVector unpacks a stored embedding. A NULL column reads as nil, which
// is what a row written during an embeddings outage looks like — recall skips
// it, every other query still returns it.
func DecodeVector(b []byte) ([]float32, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if len(b)%4 != 0 {
		return nil, fmt.Errorf("%w: %d bytes is not a whole number of float32s",
			ErrVectorDimension, len(b))
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return out, nil
}
