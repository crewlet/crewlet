package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// DroppedCopy is one delivery the seat's inbox dropped because a step of the
// run read it as a wake: what the run's ending publishes where the run ends
// without answering it. Kept beside the record ([coord.RunDropped]), so it
// lasts as long as the run, however long that is parked; a completion-ledger
// mark lasts [coord.LedgerRetention].
type DroppedCopy struct {
	// Wake is the wake's id ([SealedWake.ID]), in the clear: the store keeps
	// one copy a wake.
	Wake string `json:"wake"`

	// Sealed is the delivery's event, sealed by the engine in a domain of its
	// own and bound to the turn and Wake, so no store writer can have an ending
	// publish words nobody sent.
	Sealed []byte `json:"sealed"`
}

// droppedPart is the part's value.
type droppedPart struct {
	Copies []DroppedCopy `json:"copies"`

	// Closed says the run's ending took the copies ([PendingStore.TakeDropped]):
	// those it holds are published in their deliveries' place, and none is added
	// or removed again.
	Closed bool `json:"closed,omitempty"`
}

// holds is wake's copy in the part, and whether it has one.
func (p droppedPart) holds(wake string) (DroppedCopy, bool) {
	at := slices.IndexFunc(p.Copies, func(d DroppedCopy) bool { return d.Wake == wake })
	if at < 0 {
		return DroppedCopy{}, false
	}
	return p.Copies[at], true
}

// ErrDroppedFull is a copy the part has no room for ([RowBytes], every copy of
// the run together): the delivery is kept rather than dropped.
var ErrDroppedFull = errors.New("sandbox: the run's record has no room for a copy of the delivery")

// KeepDropped keeps c beside turnID's record. See the contract on
// [PendingStore].
func (s *CoordStore) KeepDropped(ctx context.Context, turnID string, c DroppedCopy) (bool, error) {
	if turnID == "" || !validWakeID(c.Wake) || len(c.Sealed) == 0 {
		return false, errors.New("sandbox: a copy of a dropped delivery names its turn, its wake and its seal")
	}
	// SET ON EVERY ASK of the decision, which runs again on a lost race.
	var wrote, stands bool
	_, changed, err := s.runs.MutateSandboxRunPart(ctx, turnID, coord.RunDropped,
		func(current coord.Record, found bool) ([]byte, error) {
			wrote, stands = false, false
			part, err := droppedOf(turnID, current, found)
			if err != nil {
				return nil, err
			}
			if _, stands = part.holds(c.Wake); stands || part.Closed {
				return nil, nil
			}
			part.Copies = append(part.Copies, c)
			raw, err := json.Marshal(part)
			if err != nil {
				return nil, err
			}
			// LESS THE MARK its ending adds, which must always fit.
			if len(raw) > RowBytes-len(`,"closed":true`) {
				return nil, ErrDroppedFull
			}
			wrote = true
			return raw, nil
		})
	if err != nil {
		return false, fmt.Errorf("sandbox: keep a copy of delivery %s beside run %s: %w", c.Wake, turnID, err)
	}
	return stands || wrote && changed, nil
}

// TakeDropped closes the part on the copies of wakes. See the contract on
// [PendingStore].
func (s *CoordStore) TakeDropped(ctx context.Context, turnID string, wakes []string) ([]DroppedCopy, error) {
	var taken []DroppedCopy
	_, _, err := s.runs.MutateSandboxRunPart(ctx, turnID, coord.RunDropped,
		func(current coord.Record, found bool) ([]byte, error) {
			part, err := droppedOf(turnID, current, found)
			if err != nil {
				return nil, err
			}
			if part.Closed {
				taken = part.Copies
				return nil, nil
			}
			taken = slices.DeleteFunc(part.Copies, func(d DroppedCopy) bool { return !slices.Contains(wakes, d.Wake) })
			return json.Marshal(droppedPart{Copies: taken, Closed: true})
		})
	if err != nil {
		return nil, fmt.Errorf("sandbox: take the dropped deliveries kept beside run %s: %w", turnID, err)
	}
	return taken, nil
}

// ForgetDropped removes wake's copy, or answers it as taken. See the contract
// on [PendingStore].
func (s *CoordStore) ForgetDropped(ctx context.Context, turnID, wake string) (DroppedCopy, bool, error) {
	var (
		copied DroppedCopy
		taken  bool
	)
	_, _, err := s.runs.MutateSandboxRunPart(ctx, turnID, coord.RunDropped,
		func(current coord.Record, found bool) ([]byte, error) {
			copied, taken = DroppedCopy{}, false
			part, err := droppedOf(turnID, current, found)
			if err != nil {
				return nil, err
			}
			held, ok := part.holds(wake)
			switch {
			case !ok:
				return nil, nil
			case part.Closed:
				copied, taken = held, true
				return nil, nil
			}
			return json.Marshal(droppedPart{
				Copies: slices.DeleteFunc(part.Copies, func(d DroppedCopy) bool { return d.Wake == wake })})
		})
	if err != nil {
		return DroppedCopy{}, false, fmt.Errorf("sandbox: remove the copy of delivery %s kept beside run %s: %w",
			wake, turnID, err)
	}
	return copied, taken, nil
}

// droppedOf is the part record holds, empty where there is none.
func droppedOf(turnID string, record coord.Record, found bool) (droppedPart, error) {
	var part droppedPart
	if !found {
		return part, nil
	}
	if err := json.Unmarshal(record.Value, &part); err != nil {
		return droppedPart{}, fmt.Errorf("decode the dropped deliveries kept beside run %s: %w", turnID, err)
	}
	return part, nil
}
