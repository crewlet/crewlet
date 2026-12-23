package schedule

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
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
	ClaimFire(ctx context.Context, minute, runner string, claim uuid.UUID, at time.Time) (bool, error)

	// FireMinuteClaimed reports whether any claim on the minute is held,
	// for any runner or for none. An error is UNKNOWN.
	FireMinuteClaimed(ctx context.Context, minute string) (bool, error)

	// FireHeldBy reports whether claim holds the runner's fire of the minute,
	// and claims nothing. An error is UNKNOWN.
	FireHeldBy(ctx context.Context, minute, runner string, claim uuid.UUID) (bool, error)
}

// ErrNoFireClaims is a SharedClaimer built without the shared half.
var ErrNoFireClaims = errors.New("schedule: no fleet claim store")

// SharedClaimer is the [Claimer] the engine actually wires.
type SharedClaimer struct {
	fires   FireClaims
	history Ledger

	// mu guards unrecorded: each fire the fleet granted whose history row could
	// not be written, by its claim, so that [SharedClaimer.SettleLeft] writes
	// what happened rather than what a claim left behind stands for.
	mu         sync.Mutex
	unrecorded map[uuid.UUID]Run
}

var (
	_ Claimer    = (*SharedClaimer)(nil)
	_ LeftClaims = (*SharedClaimer)(nil)
)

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
	return &SharedClaimer{fires: fires, history: history, unrecorded: map[uuid.UUID]Run{}}, nil
}

// Claim takes the fire on the fleet, then records it locally.
//
// THE ORDER CARRIES THE GUARANTEE. The fleet's answer decides, and the local
// write happens only after it says yes — the other order would record a
// dispatch this node is about to be refused, and an operator reading the
// dashboard would see a fire that never happened.
//
// The local writes are BEST EFFORT and their own answers are discarded. They are
// audit rows: failing the claim because one could not be written would turn
// a full disk into a company whose crons stop, and a `false` from the history
// means the row is already there, which is not a reason to skip a fire the fleet
// has just granted.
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
	kept := c.history != nil && run.LeftAs != ""
	if kept {
		if err := c.history.OpenClaim(ctx, run); err != nil {
			log.WarnContext(ctx, "schedule_claim_not_kept", "error", err,
				"schedule", run.ScheduleName, "scope_id", run.ScopeID, "fire", run.FireLabel,
				"detail", "the fire is claimed all the same; if this node stops before the claim is "+
					"answered, the schedule's history does not say that the fire was skipped")
		}
	}
	won, err := c.fires.ClaimFire(ctx, minute, run.TargetHandle, run.ClaimID, at)
	if err != nil {
		return false, fmt.Errorf("schedule: claim %s for runner %q on the fleet: %w",
			minute, run.TargetHandle, err)
	}
	if c.history == nil {
		return won, nil
	}
	if won {
		if _, err := c.history.Claim(ctx, run); err != nil {
			log.WarnContext(ctx, "scheduled_run_not_recorded", "error", err,
				"schedule", run.ScheduleName, "scope_id", run.ScopeID,
				"fire", run.FireLabel,
				"detail", "the fire was claimed and dispatched; only this node's audit row is missing")
			if kept {
				c.owe(run)
				return true, nil
			}
		}
	}
	if kept {
		c.closeClaim(ctx, run)
	}
	return won, nil
}

// owe keeps a granted fire whose history row is still to be written.
func (c *SharedClaimer) owe(run Run) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unrecorded[run.ClaimID] = run
}

// closeClaim forgets a claim whose answer is recorded. One it could not forget is
// settled later, and finds that record.
func (c *SharedClaimer) closeClaim(ctx context.Context, run Run) {
	if err := c.history.CloseClaim(ctx, run.ClaimID); err != nil {
		log.WarnContext(ctx, "schedule_claim_not_closed", "error", err,
			"schedule", run.ScheduleName, "scope_id", run.ScopeID, "fire", run.FireLabel,
			"detail", "the next tick closes it")
	}
}

// SettleLeft settles each claim kept open that waits does not name: the fire is
// recorded at at as [Run.LeftAs] where the fleet holds it under that claim, and
// left alone where it does not, since then somebody else has it or nobody does.
// Either way the claim is closed. One the fleet did not answer for stays open.
//
// A FIRE GRANTED AND NOT YET RECORDED comes first, as what it was, and while
// that row cannot be written nothing is settled: its claim is open too, and would
// be recorded as skipped beside a fire that was sent.
func (c *SharedClaimer) SettleLeft(ctx context.Context, waits map[uuid.UUID]bool, at fleettime.Started) error {
	if c.history == nil {
		return nil
	}
	if err := c.recordOwed(ctx); err != nil {
		return err
	}
	open, err := c.history.OpenClaims(ctx)
	if err != nil {
		return fmt.Errorf("schedule: read the claims left open: %w", err)
	}
	var failed []error
	for _, run := range open {
		if waits[run.ClaimID] {
			continue
		}
		if err := c.settleOne(ctx, run, at); err != nil {
			failed = append(failed, err)
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(failed...)
}

func (c *SharedClaimer) settleOne(ctx context.Context, run Run, at fleettime.Started) error {
	minute := FireMinuteKey(run.FireMinute)
	held, err := c.fires.FireHeldBy(ctx, minute, run.TargetHandle, run.ClaimID)
	if err != nil {
		return fmt.Errorf("schedule: ask the fleet whether the claim left on %s for runner %q landed: %w",
			minute, run.TargetHandle, err)
	}
	if held {
		run.FiredAt, run.Outcome = at, run.LeftAs
		recorded, err := c.history.Claim(ctx, run)
		if err != nil {
			return fmt.Errorf("schedule: record the fire left on %s for runner %q: %w", minute, run.TargetHandle, err)
		}
		if recorded {
			log.InfoContext(ctx, "schedule_fire_left", "schedule", run.ScheduleName, "scope_type", run.Scope,
				"scope_id", run.ScopeID, "handle", run.TargetHandle, "fire_label", run.FireLabel,
				"scheduled_at", run.ScheduledAt.Format(time.RFC3339), "outcome", run.Outcome,
				"detail", "this node had claimed the fire and stopped asking before the claim was answered, "+
					"so nobody sends it, and it is recorded as skipped")
		}
	}
	if err := c.history.CloseClaim(ctx, run.ClaimID); err != nil {
		return fmt.Errorf("schedule: close the claim left on %s for runner %q: %w", minute, run.TargetHandle, err)
	}
	return nil
}

// recordOwed writes the history rows [SharedClaimer.Claim] could not.
func (c *SharedClaimer) recordOwed(ctx context.Context) error {
	c.mu.Lock()
	owed := slices.Collect(maps.Values(c.unrecorded))
	c.mu.Unlock()
	for _, run := range owed {
		if _, err := c.history.Claim(ctx, run); err != nil {
			return fmt.Errorf("schedule: record the fire %q sent on %s: %w", run.ScheduleName, run.FireLabel, err)
		}
		c.mu.Lock()
		delete(c.unrecorded, run.ClaimID)
		c.mu.Unlock()
	}
	return nil
}

// MinuteClaimed asks the FLEET whether any claim holds the minute, and never
// this node's ledger.
//
// The scheduler is a singleton duty, so it MOVES: a lease lapse, a drain, a
// rolling upgrade. The node holding it after a move has none of its
// predecessor's audit rows, and a read of its own ledger would call a minute
// the last holder fired a missed one, so the first tick would record a skip
// beside the fire. The fleet holds every claim the scheduler made, whichever
// node made it, which is why it answers [Claimer.Claim] too.
func (c *SharedClaimer) MinuteClaimed(ctx context.Context, minute FireMinute) (bool, error) {
	key := FireMinuteKey(minute)
	held, err := c.fires.FireMinuteClaimed(ctx, key)
	if err != nil {
		return false, fmt.Errorf("schedule: read %s on the fleet: %w", key, err)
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
// per runner, so [FireClaims.FireMinuteClaimed] is one question about one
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
