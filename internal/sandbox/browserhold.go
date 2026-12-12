package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// MaxBrowserHolds bounds the holds a round's record keeps ([BrowserHolds]):
// the newest sixteen, the older counted. A round past sixteen holds is
// somebody taking the browser again and again, which its newest sixteen say
// to the round's reviewer at about 300 bytes each ([browserHoldRowBytes]).
const MaxBrowserHolds = 16

// BrowserHolds is the people who held the browser of a run's jobs in one
// round, as its record keeps them for the round's review
// ([PendingRun.BrowserHolds]): the round, the newest [MaxBrowserHolds] holds
// oldest first, and how many older ones were dropped. THE ROUND IS STAMPED
// because a node of an older build relaunching a new round carries the
// section without clearing it, so a reader takes it only for the row's own
// round ([PendingRun.RoundBrowserHolds]).
type BrowserHolds struct {
	Round   string        `json:"round"`
	Holds   []BrowserHold `json:"holds"`
	Dropped int           `json:"dropped,omitempty"`
	// Extra is every key of the section this build does not know (wirekeys.go).
	Extra map[string]json.RawMessage `json:"-"`
}

// BrowserHold is one person's hold of a job's browser as the run's record
// keeps it: the job and the tenure's epoch, which name it; the holder's seat
// handle, a name somebody chose, declared so as the views and the trace
// declare it; from when and to when, the store's instants; how it ended
// (coord's closed list); and, on a hand-back the node holding the seat ended
// itself, what the person said they did, never their note, which is theirs
// to the agent alone. To, EndedBy and Result are zero while the hold is open.
type BrowserHold struct {
	Launch  string                  `json:"launch"`
	Epoch   int64                   `json:"epoch"`
	Seat    string                  `json:"seat" untrusted:"name"`
	From    time.Time               `json:"from"`
	To      time.Time               `json:"to,omitzero"`
	EndedBy coord.BrowserControlEnd `json:"ended_by,omitempty"`
	Result  browser.HandBackResult  `json:"result,omitempty"`
	// Extra is every key of the hold this build does not know (wirekeys.go).
	Extra map[string]json.RawMessage `json:"-"`
}

// Ended reports whether the hold has ended.
func (h BrowserHold) Ended() bool { return h.EndedBy != "" }

// check refuses a hold its writer got wrong, naming the field: a launch that
// is no job's id, an epoch no tenure has, a holder that is no seat handle, no
// start, an end with no instant or an instant with no end, or a result that is
// no hand-back's.
func (h BrowserHold) check() error {
	if id, err := uuid.Parse(h.Launch); err != nil || id == uuid.Nil || id.String() != h.Launch {
		return fmt.Errorf("its Launch %q is no job's id", h.Launch)
	}
	switch {
	case h.Epoch < 1:
		return fmt.Errorf("its Epoch %d names no tenure: a fencing token starts at 1", h.Epoch)
	case !iam.ValidSeatHandle(h.Seat):
		return fmt.Errorf("its Seat %q is no seat handle", h.Seat)
	case h.From.IsZero():
		return errors.New("its From is zero: a hold starts at its tenure's take")
	case h.To.IsZero() != (h.EndedBy == ""):
		return errors.New("its To and EndedBy are set together, at its end, or neither")
	case h.Result != "" && (!h.Result.Valid() || h.EndedBy != coord.ControlHandedBack):
		return fmt.Errorf("its Result %q is a known result of a hold ended %s, or none", h.Result,
			coord.ControlHandedBack)
	}
	return nil
}

// RoundBrowserHolds is the holds of the browsers of the run's jobs in its
// round, oldest first, and how many older ones were dropped: none where the
// record holds another round's, which an older build's relaunch carried. A
// hold this build would refuse to write is left out, so no name reaches the
// review that is not a seat handle, whichever build wrote the record; a result
// a later build wrote, which this one does not know, is read as none, the
// hold kept.
func (r PendingRun) RoundBrowserHolds() ([]BrowserHold, int) {
	h := r.BrowserHolds
	if h == nil || h.Round != r.Round {
		return nil, 0
	}
	holds := slices.Clone(h.Holds)
	for i := range holds {
		if !holds[i].Result.Valid() {
			holds[i].Result = ""
		}
	}
	return slices.DeleteFunc(holds, func(held BrowserHold) bool { return held.check() != nil }), h.Dropped
}

// recordedHold puts h on run's round's holds, answering whether that is a
// write and whether the row then holds h: an entry of h's launch and epoch is
// completed where h ends it and still open, and otherwise is h as the row has
// it already; a hold the row does not hold joins the round only where the row
// runs h's launch, IN ITS PLACE BY ITS START, since the writes of a round's
// holds land in no set order (one asked again, two nodes across a seat move),
// the newest [MaxBrowserHolds] kept and the older counted.
func recordedHold(run *PendingRun, h BrowserHold) (write, holds bool) {
	round := run.BrowserHolds
	if round != nil && round.Round != run.Round {
		round = nil
	}
	at := -1
	if round != nil {
		at = slices.IndexFunc(round.Holds, func(held BrowserHold) bool {
			return held.Launch == h.Launch && held.Epoch == h.Epoch
		})
	}
	switch {
	case at >= 0 && (!h.Ended() || round.Holds[at].Ended()):
		return false, true
	case at >= 0:
		next := *round
		next.Holds = slices.Clone(round.Holds)
		next.Holds[at].To, next.Holds[at].EndedBy, next.Holds[at].Result = h.To.UTC(), h.EndedBy, h.Result
		run.BrowserHolds = &next
		return true, true
	case run.LaunchID != h.Launch:
		return false, false
	}
	next := BrowserHolds{Round: run.Round}
	if round != nil {
		next = *round
		next.Holds = slices.Clone(round.Holds)
	}
	h.From = h.From.UTC()
	if h.Ended() {
		h.To = h.To.UTC()
	}
	at = slices.IndexFunc(next.Holds, func(held BrowserHold) bool { return held.From.After(h.From) })
	if at < 0 {
		at = len(next.Holds)
	}
	next.Holds = slices.Insert(next.Holds, at, h)
	if over := len(next.Holds) - MaxBrowserHolds; over > 0 {
		next.Holds, next.Dropped = slices.Delete(next.Holds, 0, over), next.Dropped+over
	}
	run.BrowserHolds = &next
	return true, true
}

// RecordBrowserHold puts a person's hold of a job's browser on the run's
// record. See the contract on [PendingStore].
func (s *CoordStore) RecordBrowserHold(ctx context.Context, turnID string, hold BrowserHold) (bool, error) {
	if err := hold.check(); err != nil {
		return false, fmt.Errorf("sandbox: a hold of run %s's browser: %w", turnID, err)
	}
	holds := false
	_, wrote, found, err := s.writeFound(ctx, turnID, true, Fence{}, func(run *PendingRun) bool {
		var write bool
		write, holds = recordedHold(run, hold)
		return write
	})
	switch {
	case errors.Is(err, ErrRunEnding):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("sandbox: record a hold of run %s's browser: %w", turnID, err)
	}
	return wrote || (found && holds), nil
}

// MarshalJSON writes the section with the keys a later build added to it.
func (h BrowserHolds) MarshalJSON() ([]byte, error) {
	type plain BrowserHolds
	return marshalCarrying(plain(h), wireKeys(reflect.TypeFor[BrowserHolds]()), h.Extra)
}

// UnmarshalJSON reads the section and keeps the keys this build does not know.
func (h *BrowserHolds) UnmarshalJSON(raw []byte) error {
	type plain BrowserHolds
	p := plain(*h)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[BrowserHolds]()))
	if err != nil {
		return err
	}
	*h = BrowserHolds(p)
	h.Extra = extra
	return nil
}

// MarshalJSON writes the hold with the keys a later build added to it.
func (h BrowserHold) MarshalJSON() ([]byte, error) {
	type plain BrowserHold
	return marshalCarrying(plain(h), wireKeys(reflect.TypeFor[BrowserHold]()), h.Extra)
}

// UnmarshalJSON reads the hold and keeps the keys this build does not know.
func (h *BrowserHold) UnmarshalJSON(raw []byte) error {
	type plain BrowserHold
	p := plain(*h)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[BrowserHold]()))
	if err != nil {
		return err
	}
	*h = BrowserHold(p)
	h.Extra = extra
	return nil
}
