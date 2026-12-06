package redeliver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/logging"
)

var log = logging.Get("redeliver")

// Target is one hook whose vendor holds deliveries for this engine.
type Target interface {
	// Name names the hook in logs and in its fleet claim.
	Name() string
	// Pace is the least time between two asks of the hook's vendor.
	Pace() time.Duration
	// Synchronous reports a vendor that answers a redelivery only once the
	// engine has, so the memory says whether it was taken.
	Synchronous() bool
	// Wake switches the hook back on where its vendor switched it off,
	// reporting whether it was off; a hook no vendor switches off is never.
	Wake(ctx context.Context) (bool, error)
	// Failed lists what the vendor holds as failed and may still send.
	Failed(ctx context.Context) ([]Failure, error)
	// Redeliver asks the vendor to send the failure's delivery again.
	Redeliver(ctx context.Context, f Failure) error
}

// Memory is what a catch-up asks of the delivery memory.
type Memory interface {
	DeliveryTaken(ctx context.Context, key string) (time.Time, bool, error)
}

// Claims is the fleet claim a hook is drained under ([coord.Claims]).
type Claims interface {
	Claim(ctx context.Context, key string, ttl time.Duration, now time.Time) (bool, error)
	Release(ctx context.Context, key string) error
}

// CatchUp drains the hooks a node's integrations name, once it serves.
type CatchUp struct {
	// Targets lists the hooks to drain, read at each round from the
	// company as it is then.
	Targets func(ctx context.Context) []Target
	Memory  Memory
	Claims  Claims
}

const (
	// SecondRound is how long after the first round ends the second begins:
	// a claim's life and a minute, so a redelivery the first round sent into
	// a claim a stopped node held is asked again once the claim lapsed.
	SecondRound = coord.ClaimTTL + time.Minute

	// roundBudget bounds one hook's drain inside its claim, so no other node
	// takes the hook over while this one still asks.
	roundBudget = coord.MaxClaimTTL - 2*time.Minute

	// maxAsksPerRound bounds one hook's asks in a round, which at GitLab's
	// pace of five a minute fits inside [roundBudget].
	maxAsksPerRound = 100
)

// Run is the two rounds, returning when both are done or ctx ends.
func (c *CatchUp) Run(ctx context.Context) {
	c.round(ctx)
	timer := time.NewTimer(SecondRound)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	c.round(ctx)
}

func (c *CatchUp) round(ctx context.Context) {
	for _, t := range c.Targets(ctx) {
		if ctx.Err() != nil {
			return
		}
		c.drain(ctx, t)
	}
}

// Outcome is what one hook's drain did, as logged.
type Outcome struct {
	Woke                   bool
	Failed, Asked, Skipped int
	Stopped                error
}

// claimPrefix keeps a drain's claim apart from every delivery's.
const claimPrefix = "redeliver|"

func (c *CatchUp) drain(ctx context.Context, t Target) {
	key := claimPrefix + t.Name()
	won, err := c.Claims.Claim(ctx, key, coord.MaxClaimTTL, time.Now())
	switch {
	case err != nil:
		// FAILS CLOSED, unlike the edge's claim: a skipped drain costs a
		// start's catch-up, while two nodes draining spend one rate limit.
		log.Warn("webhook_catchup_claim_unavailable", "hook", t.Name(), "error", err)
		return
	case !won:
		log.Debug("webhook_catchup_held_elsewhere", "hook", t.Name())
		return
	}
	defer func() {
		if err := c.Claims.Release(context.WithoutCancel(ctx), key); err != nil {
			log.Warn("webhook_catchup_release_failed", "hook", t.Name(), "error", err)
		}
	}()
	bounded, cancel := context.WithTimeout(ctx, roundBudget)
	defer cancel()
	out := c.Drain(bounded, t)
	attrs := []any{"hook", t.Name(), "woke", out.Woke, "failed", out.Failed,
		"asked", out.Asked, "skipped", out.Skipped}
	if out.Stopped != nil {
		log.Warn("webhook_catchup_stopped", append(attrs, "error", out.Stopped)...)
		return
	}
	if out.Woke || out.Asked > 0 {
		log.Info("webhook_catchup_done", attrs...)
	}
}

// Drain is one hook's round without its claim: wake, list, then ask for
// each failure the fleet did not take, at the hook's pace, stopping at the
// first ask that fails.
func (c *CatchUp) Drain(ctx context.Context, t Target) Outcome {
	var out Outcome
	pace := newPacer(t.Pace())
	defer pace.stop()
	woke, err := t.Wake(ctx)
	out.Woke = woke
	if err != nil {
		out.Stopped = fmt.Errorf("the hook is switched off and could not be switched on: %w", err)
		return out
	}
	if woke {
		pace.asked()
	}
	failures, err := t.Failed(ctx)
	if err != nil {
		out.Stopped = fmt.Errorf("list the failed deliveries: %w", err)
		return out
	}
	out.Failed = len(failures)
	for _, f := range failures {
		if f.Asked >= MaxAsks || c.taken(ctx, f.Key) {
			out.Skipped++
			continue
		}
		if out.Asked >= maxAsksPerRound {
			out.Stopped = errRoundFull
			return out
		}
		if err := pace.wait(ctx); err != nil {
			out.Stopped = err
			return out
		}
		err := t.Redeliver(ctx, f)
		pace.asked()
		if err != nil {
			out.Stopped = fmt.Errorf("ask for %s again: %w", f.Key, err)
			return out
		}
		out.Asked++
		if t.Synchronous() && !c.taken(ctx, f.Key) {
			out.Stopped = fmt.Errorf("%s was sent again and not taken: %w", f.Key, ErrStillFailing)
			return out
		}
	}
	return out
}

// ErrStillFailing is a synchronous redelivery the fleet did not take: the
// hook still fails, and asking on would count toward switching it off.
var ErrStillFailing = errors.New("the hook still fails")

var errRoundFull = errors.New("the round asked its limit; the next start asks for the rest")

// taken reports a delivery the memory holds. An unreadable memory reads as
// taken: an ask the memory cannot clear could send a delivery twice.
func (c *CatchUp) taken(ctx context.Context, key string) bool {
	_, ok, err := c.Memory.DeliveryTaken(ctx, key)
	if err != nil {
		log.Warn("webhook_catchup_memory_unavailable", "key", key, "error", err)
		return true
	}
	return ok
}

// pacer spaces a hook's asks at least its pace apart.
type pacer struct {
	every time.Duration
	timer *time.Timer
}

func newPacer(every time.Duration) *pacer { return &pacer{every: every} }

// asked starts the interval the next ask waits out.
func (p *pacer) asked() {
	if p.every <= 0 {
		return
	}
	p.stop()
	p.timer = time.NewTimer(p.every)
}

// wait returns once the interval since the last ask has passed.
func (p *pacer) wait(ctx context.Context) error {
	if p.timer == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.timer.C:
		p.timer = nil
		return nil
	}
}

func (p *pacer) stop() {
	if p.timer != nil {
		p.timer.Stop()
	}
}
