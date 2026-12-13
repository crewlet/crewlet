package livestate

import "github.com/crewlet/crewlet/internal/iam"

// A SEAT A PERSON PAUSED, as the dashboard draws it.
//
// The pause itself is a coordination record every node reads (coord.SeatPause);
// what this projection holds is the account of it a screen needs — who paused
// the seat, when, why, and whether they also stopped its turn — moved by the
// `seat_paused` and `seat_resumed` events the winning writer publishes, and
// seeded from the record itself at boot, because a pause taken last week is in
// no event this process will ever hear.
//
// It is an INPUT to the seat's state, not the state: whether a paused seat
// reads as stopped, and above what, is the one seat-state vocabulary's to say,
// and a screen reads it from there rather than deriving it here.

// Paused is who paused a seat, when, and why.
type Paused struct {
	// By is who paused it, ByKind what sort of author that is, and
	// OperatorID the credential they did it through — the three halves
	// iam.ActorFor names and the pause record and its event carry: the
	// seat for a person the identity directory binds to one (kind human),
	// the login for anybody else. The credential is what an audit asks
	// about; the author is who a screen names.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`

	// At is when the seat was paused, RFC 3339 in UTC.
	At string `json:"at"`

	// Reason is why, in the pauser's words; empty when none was given.
	Reason string `json:"reason,omitempty"`

	// StopRunning is whether the pause also ended the seat's running work
	// rather than letting it finish: the turn it was on, at its next round,
	// and an executor it had out, at once.
	StopRunning bool `json:"stop_running"`
}

func (p *Paused) clone() *Paused {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// SeedPause is one paused seat as the coordination record holds it, named by
// the AGENT ID this projection keys seats by — which is what the record itself
// is keyed on (coord.SeatPause.Seat).
type SeedPause struct {
	AgentID string
	Paused  Paused
}

// applyPause moves a seat's pause for one event, in arrival order (the package
// doc's ORDERING), reporting whether it did.
func (s *LiveState) applyPause(agent *agentLive, env Envelope, payload map[string]any) bool {
	var next *Paused
	switch env.Type {
	case "seat_paused":
		next = &Paused{
			By:          str(payload, "paused_by"),
			ByKind:      iam.ActorKind(str(payload, "paused_by_kind")),
			OperatorID:  str(payload, "operator_id"),
			At:          str(payload, "paused_at"),
			Reason:      str(payload, "reason"),
			StopRunning: flag(payload, "stop_running"),
		}
	case "seat_resumed":
	default:
		return false
	}
	agent.pauseLive = true
	before := agent.paused
	agent.paused = next
	return !samePaused(before, next)
}

// SeedPauses sets each seat's pause from the coordination record, every pause
// it holds, reporting the seats it moved.
//
// A SEED FILLS ONLY WHAT NO LIVE EVENT SET since the last feed gap (the package
// doc's ORDERING): a seat the stream has moved keeps what the stream said. A
// seat the record does not list is not paused, so a pause a gap hid the
// resume of is lifted here.
func (s *LiveState) SeedPauses(pauses []SeedPause) Change {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pausesRead = true
	var change Change
	listed := map[string]bool{}
	for _, p := range pauses {
		if p.AgentID == "" {
			continue
		}
		listed[p.AgentID] = true
		agent := s.ensureAgent(p.AgentID)
		if agent.pauseLive {
			continue
		}
		paused := p.Paused
		agent.paused = &paused
		change.agentMoved(p.AgentID)
	}
	for id, agent := range s.agents {
		if agent.paused != nil && !agent.pauseLive && !listed[id] {
			agent.paused = nil
			change.agentMoved(id)
		}
	}
	return change
}

func samePaused(a, b *Paused) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
