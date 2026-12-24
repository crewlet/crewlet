package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// DroppedCopy is one delivery the seat's inbox dropped because it is the run's:
// one that started its turn, or one a step of the run read as a wake. What the
// run's ending publishes where the run ends without answering it, or gives its
// work to another run. Kept beside the record ([coord.RunDropped]), so it lasts as
// long as the run, however long that is parked; a completion-ledger mark lasts
// [coord.LedgerRetention].
type DroppedCopy struct {
	// Wake is the delivery's id ([SealedWake.ID], [PendingRun.WakeIDs]), in the
	// clear: the store keeps one copy of each.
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
// the run together): the delivery of a joined message is kept rather than dropped,
// and a run whose own could not all be kept gives its work to no other.
var ErrDroppedFull = errors.New("sandbox: the run's record has no room for a copy of the delivery")

// KeepDropped keeps copies beside turnID's record, all of them or none. See the
// contract on [PendingStore].
func (s *CoordStore) KeepDropped(ctx context.Context, turnID string, copies ...DroppedCopy) (bool, error) {
	if turnID == "" || len(copies) == 0 || slices.ContainsFunc(copies, func(c DroppedCopy) bool {
		return !validWakeID(c.Wake) || len(c.Sealed) == 0
	}) {
		return false, errors.New("sandbox: a copy of a dropped delivery names its turn, its wake and its seal")
	}
	// SET ON EVERY ASK of the decision, which runs again on a lost race.
	var wrote, stand bool
	_, changed, err := s.runs.MutateSandboxRunPart(ctx, turnID, coord.RunDropped,
		func(current coord.Record, found bool) ([]byte, error) {
			wrote, stand = false, true
			part, err := droppedOf(turnID, current, found)
			if err != nil {
				return nil, err
			}
			for _, c := range copies {
				if _, held := part.holds(c.Wake); !held {
					part.Copies, stand = append(part.Copies, c), false
				}
			}
			if stand || part.Closed {
				return nil, nil
			}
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
		return false, fmt.Errorf("sandbox: keep copies of %d deliveries, the first %s, beside run %s: %w",
			len(copies), copies[0].Wake, turnID, err)
	}
	return stand || wrote && changed, nil
}

// HeldDropped reads the copies kept beside turnID's record. See the contract on
// [PendingStore].
func (s *CoordStore) HeldDropped(ctx context.Context, turnID string) ([]DroppedCopy, error) {
	record, found, err := s.runs.SandboxRunPart(ctx, turnID, coord.RunDropped)
	if err != nil {
		return nil, fmt.Errorf("sandbox: read the dropped deliveries kept beside run %s: %w", turnID, err)
	}
	part, err := droppedOf(turnID, record, found)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	return part.Copies, nil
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
