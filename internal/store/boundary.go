package store

import (
	"database/sql"
	"errors"
	"fmt"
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
