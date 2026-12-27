package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// FireMarkSchedules is the most schedules one [FireMark] names, and
// FireMarkIDBytes the bytes each takes.
const (
	FireMarkSchedules = 4096
	FireMarkIDBytes   = 8
)

// MaxFireMarkBytes bounds the mark's record as stored: every schedule it may
// name, base64 in JSON (43,692 bytes), and the rest for its instant and the
// field names, which take under 100.
const MaxFireMarkBytes = 44 << 10

// FireMark is how far the fleet's schedules are settled, which the holder of
// the scheduler's duty moves and the next one starts from: ONE record for the
// company, since two could not be moved together, and a holder that died between
// the writes would leave a schedule added since the last looking missed.
type FireMark struct {
	// Through is the instant every fire due up to is settled by, on the clock of
	// the node that moved the mark, and never later than the store's own as it
	// took the write: a node whose clock ran ahead settles nothing of the future.
	Through time.Time

	// Schedules is which schedules it was moved for, [FireMarkIDBytes] each, in
	// the scheduler's own encoding; the store reads nothing in it.
	Schedules []byte

	// Revision is where the record stands, zero for none, and what the next move
	// is made at.
	Revision uint64
}

// FireMarks is where the mark is kept, beside the claims it is judged with, and
// for as long: a mark not moved for [FireRetention] is gone, as a fire that old
// is not judged.
type FireMarks interface {
	// FireMark reads the mark, the zero one where the fleet holds none. One that
	// cannot be decoded reads as none at its revision, so the next move replaces
	// it: an error on every read would stop every schedule for good.
	FireMark(ctx context.Context) (FireMark, error)

	// MoveFireMark writes m over the mark at m.Revision, answering where it
	// landed, and false where another writer moved it since.
	MoveFireMark(ctx context.Context, m FireMark) (uint64, bool, error)

	// DropFireMark removes the mark, whatever it holds: what a company that
	// stopped firing schedules on purpose leaves, so that starting again
	// records nothing missed.
	DropFireMark(ctx context.Context) error
}

// fireMarkRecord is a mark on the wire.
type fireMarkRecord struct {
	Through   time.Time `json:"through"`
	Schedules []byte    `json:"schedules,omitempty"`
}

// EncodeFireMark is m as both backends store it, refused past its bounds.
func EncodeFireMark(m FireMark) ([]byte, error) {
	switch {
	case m.Through.IsZero():
		return nil, fmt.Errorf("coord: a fire mark needs the instant it settles through")
	case len(m.Schedules)%FireMarkIDBytes != 0 || len(m.Schedules) > FireMarkSchedules*FireMarkIDBytes:
		return nil, fmt.Errorf("coord: a fire mark names at most %d schedules of %d bytes, not %d bytes",
			FireMarkSchedules, FireMarkIDBytes, len(m.Schedules))
	}
	raw, err := json.Marshal(fireMarkRecord{Through: m.Through.UTC(), Schedules: m.Schedules})
	if err != nil {
		return nil, fmt.Errorf("coord: encode the fire mark: %w", err)
	}
	return raw, HoldValue("the fire mark", len(raw), MaxFireMarkBytes)
}

// DecodeFireMark reads a stored mark, taken by the store at stored.
func DecodeFireMark(raw []byte, stored time.Time, revision uint64) FireMark {
	var rec fireMarkRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Through.IsZero() ||
		len(rec.Schedules)%FireMarkIDBytes != 0 {
		return FireMark{Revision: revision}
	}
	if rec.Through.After(stored) {
		rec.Through = stored
	}
	return FireMark{Through: rec.Through.UTC(), Schedules: rec.Schedules, Revision: revision}
}
