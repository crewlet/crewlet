package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
)

// MaxRunMeets bounds the meets one run is in at once ([PendingRun.Meets]):
// EIGHT. Each open meet's messages are notes in the run's one session, and a
// run following more exchanges than a seat's whole team around its work
// ([MaxRunsAround]) is talking rather than working; at eight ids the list
// stays under its row figure ([meetsRowBytes]).
const MaxRunMeets = 8

// ErrRunMeetsFull refuses a join that would put a run in more meets than
// [MaxRunMeets]: the seat is busy on its work, and the meet goes on without it.
var ErrRunMeetsFull = errors.New("sandbox: the run is in as many meets as it may be")

// JoinMeet records that the run is in the meet id, ahead of the meet's own
// record naming the run (internal/meet), and reports whether the list
// changed: a run in it already is no change. Past [MaxRunMeets] it is
// [ErrRunMeetsFull], the list unchanged.
func (r *PendingRun) JoinMeet(id uuid.UUID) (bool, error) {
	switch {
	case id == uuid.Nil:
		return false, errors.New("sandbox: a meet needs an id")
	case slices.Contains(r.Meets, id):
		return false, nil
	case len(r.Meets) >= MaxRunMeets:
		return false, fmt.Errorf("%w (%d): leave one first", ErrRunMeetsFull, MaxRunMeets)
	}
	r.Meets = append(slices.Clone(r.Meets), id)
	return true, nil
}

// LeaveMeet records that the run is no longer in the meet id, and reports
// whether the list changed.
func (r *PendingRun) LeaveMeet(id uuid.UUID) bool {
	i := slices.Index(r.Meets, id)
	if i < 0 {
		return false
	}
	r.Meets = slices.Delete(slices.Clone(r.Meets), i, i+1)
	if len(r.Meets) == 0 {
		r.Meets = nil
	}
	return true
}

// JoinMeet records that run turnID is in meet id. See the contract on
// [PendingStore].
func (s *CoordStore) JoinMeet(ctx context.Context, turnID string, id uuid.UUID) (bool, error) {
	var refused error
	_, wrote, err := s.mutate(ctx, turnID, func(run *PendingRun) bool {
		joined, err := run.JoinMeet(id)
		refused = err
		return joined
	})
	switch {
	case refused != nil:
		return false, fmt.Errorf("sandbox: run %s joins meet %s: %w", turnID, id, refused)
	case err != nil:
		return false, fmt.Errorf("sandbox: run %s joins meet %s: %w", turnID, id, err)
	}
	return wrote, nil
}
