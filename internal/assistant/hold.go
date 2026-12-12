package assistant

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/redact"
)

// THE COMPANY'S HOLD (ADR-0205). A held company starts no new turn: a question
// is refused before any round ([Held]). A turn parked on a proposal is running
// work: a decision landing while the company is held is recorded, and its
// resume waits on this node for the lift, never past the turn's own expiry
// (its proposals' [proposal.TTL]), which no node's expiry backstop shortens
// while the company is held.

// Hold is the company's hold as the assistant reads it.
type Hold interface {
	// Held is the hold now: its reason and whether it is set. An error is a
	// hold this node has not read yet, which refuses rather than lets past.
	Held() (reason string, held bool, err error)

	// Lifted is closed once the company is not held: at once where it is
	// not held now.
	Lifted() <-chan struct{}

	// LiftedAt is when this node last saw the hold lifted, the zero instant
	// where it never has.
	LiftedAt() time.Time
}

// HoldLiftGrace is how long after this node sees the hold lifted a parked
// turn a decision may be waiting to resume still does not lapse: another node
// can hear the lift first. A hold watch that lost the store re-watches within
// coord.ReconcileInterval (15 s), so the deciding node hears the lift at most
// that much later than any other; twice that covers its resume landing too.
const HoldLiftGrace = 30 * time.Second

// refuseHeld is the refusal a held company answers a new turn with, nil where
// it is not held: [Held], or [Unavailable] for a hold not read yet.
func (s *Service) refuseHeld() error {
	if s.hold == nil {
		return nil
	}
	reason, held, err := s.hold.Held()
	switch {
	case err != nil:
		return &Unavailable{Cause: err}
	case held:
		return &Held{Reason: reason}
	}
	return nil
}

// waitsOnHold reports whether a parked turn whose proposals are own may not
// lapse yet: the company is held (or its hold is not read, or was lifted less
// than [HoldLiftGrace] before now, by this node's own receipt), and one of
// them has not reached its own expiry on fleet ([proposal.Expired]), so a
// decided resume may still be waiting for, or acting on, the lift.
func (s *Service) waitsOnHold(own []assistantdomain.Proposal, fleet fleettime.Clock, now time.Time) bool {
	if s.hold == nil {
		return false
	}
	if _, held, err := s.hold.Held(); err == nil && !held &&
		!now.Before(s.hold.LiftedAt().Add(HoldLiftGrace)) {
		return false
	}
	for _, p := range own {
		if !proposal.Expired(p.ExpiresAt, fleet) {
			return true
		}
	}
	return false
}

// expiryOf is the latest of a parked turn's proposals' own expiries, the
// zero Lapse, passed, where it has none.
func expiryOf(t assistantdomain.Transcript, turn assistantdomain.Turn) fleettime.Lapse {
	var until fleettime.Lapse
	for _, p := range t.Proposals {
		if p.Turn == turn.ID && p.ExpiresAt.After(until) {
			until = p.ExpiresAt
		}
	}
	return until
}

// resumeOnLift keeps r, a decision the hold refused to resume, on this node
// until the company's hold is lifted, then resumes it, as the deciding request
// would have. Its read grant is kept as long; it is revoked where the turn's
// own expiry (until) or the node's drain comes first. ctx keeps the deciding
// request's values, never its cancellation. False where the node is closing.
func (s *Service) resumeOnLift(ctx context.Context, r approval.Resumption, until fleettime.Lapse) bool {
	lifted := s.hold.Lifted()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	s.reaperWG.Add(1)
	s.mu.Unlock()
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer s.reaperWG.Done()
		expiry := time.NewTimer(proposal.ExpiresIn(until, s.clock))
		defer expiry.Stop()
		select {
		case <-lifted:
		case <-expiry.C:
			s.revoker.Revoke(r.Read.ID())
			s.log.InfoContext(ctx, "assistant_turn_not_resumed", "turn", r.Turn, "proposal", r.Proposal,
				"detail", "the company was still on hold when the turn's proposals expired; "+
					"the expiry backstop closes it")
			return
		case <-s.base.Done():
			s.revoker.Revoke(r.Read.ID())
			return
		}
		if _, err := s.Resume(ctx, r); err != nil {
			s.log.WarnContext(ctx, "assistant_turn_not_resumed", "turn", r.Turn,
				"proposal", r.Proposal, "error", redact.Secrets(err.Error()),
				"detail", "the company's hold was lifted, and the turn could not be resumed")
		}
	}()
	return true
}
