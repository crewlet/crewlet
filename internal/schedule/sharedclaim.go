package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// The at-most-once guard, on the fleet.
//
// The scheduler is a singleton DUTY, so it moves (lease lapse, drain, rolling
// upgrade). A claim kept only in the node's own `scheduled_runs` left the new
// holder an EMPTY ledger, and its catchup pass re-fired everything the previous
// holder had claimed: two standups per company.
//
// So the split, as migration 0011 made for the token counter: what the FLEET
// has to agree on is "may I start" and, for the catchup pass, whether anybody
// started a given minute. The node's own ledger stays as its audit record of
// what it dispatched, from which the usage domain derives the schedules'
// history and the retention sweep purges.

// FireClaims is the fleet-shared half of the guard, satisfied by
// coord.Fires.
//
// Declared here rather than imported as coord's own interface for the reason
// every consumer interface in this tree is: this package needs these three
// methods, and a scheduler that could reach the whole coordination store is a
// scheduler whose blast radius nobody can see from its type.
type FireClaims interface {
	// ClaimFire records one runner's claim on a minute, reporting whether
	// claim holds it: written by this call, or by an earlier one of the same
	// claim that went unanswered. The runner is empty for a catchup skip. An
	// error is UNKNOWN and the caller fails closed.
	ClaimFire(ctx context.Context, minute string, claim coord.FireClaim) (bool, error)

	// FinishFire says the fire of the runner's claim is dealt with.
	FinishFire(ctx context.Context, minute, runner string, claim uuid.UUID) error

	// FireMinuteClaims answers every claim on the minute, one of no runner for a
	// skip. An error is UNKNOWN.
	FireMinuteClaims(ctx context.Context, minute string) ([]coord.FireClaim, error)
}

// ErrNoFireClaims is a SharedClaimer built without the shared half.
var ErrNoFireClaims = errors.New("schedule: no fleet claim store")

// SharedClaimer is the [Claimer] the engine actually wires.
type SharedClaimer struct {
	fires   FireClaims
	history Ledger
}

var _ Claimer = (*SharedClaimer)(nil)

// NewSharedClaimer joins the fleet's claim to this node's audit ledger.
//
// history may be nil: a node with no local store still has to be refused a
// fire a peer has claimed, and losing the audit row is a gap in the schedule's
// history rather than a duplicated turn. The shared half is required, because without
// it there is no guard at all.
func NewSharedClaimer(fires FireClaims, history Ledger) (*SharedClaimer, error) {
	if fires == nil {
		return nil, ErrNoFireClaims
	}
	return &SharedClaimer{fires: fires, history: history}, nil
}

// Claim takes the fire on the fleet, which alone decides it.
func (c *SharedClaimer) Claim(ctx context.Context, run Run) (bool, error) {
	// The instant on the shared record is the fire's DUE time, never the
	// wall clock: this package has exactly one clock and it is not here
	// (see clock_guard_test.go), and the due time is the more useful
	// answer anyway — a catchup claim stamped "now" says when the node
	// woke up, while the schedule stamp says which minute was made up.
	// Nothing branches on it; it is what an operator reads out of the
	// bucket when asking which fire a key belongs to.
	at := run.ScheduledAt
	if at.IsZero() {
		at = run.FiredAt.Shown()
	}
	minute := FireMinuteKey(run.FireMinute)
	claim := coord.FireClaim{Runner: run.TargetHandle, ID: run.ClaimID, At: at}
	if run.Open {
		claim.Open = &coord.OpenFire{Outcome: string(run.Outcome), TraceID: run.TraceID, SpanID: run.SpanID}
	}
	won, err := c.fires.ClaimFire(ctx, minute, claim)
	if err != nil {
		return false, fmt.Errorf("schedule: claim %s for runner %q on the fleet: %w",
			minute, run.TargetHandle, err)
	}
	return won, nil
}

// Record writes the fire to this node's audit ledger, where it has one.
func (c *SharedClaimer) Record(ctx context.Context, run Run) error {
	if c.history == nil {
		return nil
	}
	return c.history.Record(ctx, run)
}

// Finish says on the fleet that the fire of run's claim is dealt with.
func (c *SharedClaimer) Finish(ctx context.Context, run Run) error {
	minute := FireMinuteKey(run.FireMinute)
	if err := c.fires.FinishFire(ctx, minute, run.TargetHandle, run.ClaimID); err != nil {
		return fmt.Errorf("schedule: finish %s for runner %q on the fleet: %w", minute, run.TargetHandle, err)
	}
	return nil
}

// MinuteClaims asks the FLEET who holds the minute, and never this node's
// ledger.
//
// The scheduler is a singleton duty, so it MOVES: a lease lapse, a drain, a
// rolling upgrade. The node holding it after a move has none of its
// predecessor's audit rows, and a read of its own ledger would call a minute
// the last holder fired a missed one, so the first tick would record a skip
// beside the fire. The fleet holds every claim the scheduler made, whichever
// node made it, which is why it answers [Claimer.Claim] too.
func (c *SharedClaimer) MinuteClaims(ctx context.Context, minute FireMinute) ([]Run, error) {
	key := FireMinuteKey(minute)
	claims, err := c.fires.FireMinuteClaims(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("schedule: read %s on the fleet: %w", key, err)
	}
	held := make([]Run, 0, len(claims))
	for _, claim := range claims {
		run := Run{FireKey: FireKey{FireMinute: minute, TargetHandle: claim.Runner}}
		if claim.Open != nil {
			run.ClaimID, run.Open, run.Outcome = claim.ID, true, Outcome(claim.Open.Outcome)
			run.TraceID, run.SpanID = claim.Open.TraceID, claim.Open.SpanID
		}
		held = append(held, run)
	}
	return held, nil
}

// FireMinuteKey renders a fire's minute as one key, injectively.
//
// [FireMinute] is a struct because a delimiter-joined identity COLLIDES when a
// delimiter appears in a name: unit "Q3|Launch" with schedule "Launch" joins
// like unit "Q3" with schedule "|Launch", and one fire would be silently
// suppressed by the other. A coordination store has only keys, so the join
// happens here, once, with each component escaped to stay injective (as in
// internal/coord/kv's resource-name escaping).
//
// THE RUNNER IS NOT PART OF IT. The store keeps a minute's claims together, one
// per runner, so [FireClaims.FireMinuteClaims] is one question about one
// minute, not a scan of every claim.
func FireMinuteKey(m FireMinute) string {
	return strings.Join([]string{
		escapeFireComponent(string(m.Scope)),
		escapeFireComponent(m.ScopeID),
		escapeFireComponent(m.ScheduleName),
		escapeFireComponent(m.FireLabel),
	}, "|")
}

// escapeFireComponent makes '|' impossible inside a component.
//
// The backslash escapes ITSELF first. Without that step `a\` + `b` and `a` +
// `\b` would both render `a\|b` — the escape character is just another
// delimiter, and an unescaped one reintroduces the collision this exists to
// remove one level down.
func escapeFireComponent(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, "|", `\p`)
}
