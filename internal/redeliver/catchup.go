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

// Target is one hook whose vendor holds deliveries for this engine, or several
// that bring them to one address, each named by its failures ([Failure.Hook]).
type Target interface {
	// Name names the hook in logs.
	Name() string
	// Credential names the vendor credential the hook's calls spend. Hooks
	// that share one are drained under one fleet claim, at one pace and
	// within one round's asks, since the vendor limits the credential.
	Credential() string
	// Pace is the least time between two asks spent on the credential.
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

// RateLimited is a vendor refusing a call for its rate limit. It ends the
// round of every hook its credential reaches, and the credential is not
// asked again before After has passed.
type RateLimited struct {
	// After is how long the vendor asked for, zero when it named none.
	After time.Duration
	Err   error
}

func (e *RateLimited) Error() string {
	return fmt.Sprintf("rate limited for %v: %v", e.wait(), e.Err)
}

func (e *RateLimited) Unwrap() error { return e.Err }

// wait is how long the credential rests: the vendor's word, or
// [DefaultRateLimitWait] when it named none.
func (e *RateLimited) wait() time.Duration {
	if e.After > 0 {
		return e.After
	}
	return DefaultRateLimitWait
}

// DefaultRateLimitWait is the rest after a rate limit that names no wait.
const DefaultRateLimitWait = time.Minute

// Memory is what a catch-up asks of the delivery memory.
type Memory interface {
	DeliveryTaken(ctx context.Context, key string) (coord.Stored[coord.InDeliveries], bool, error)
}

// Claims is the fleet claim a credential is drained under ([coord.Claims]).
type Claims interface {
	Claim(ctx context.Context, key string, ttl time.Duration) (bool, error)
	Release(ctx context.Context, key string) error
}

// CatchUp drains the hooks a node's integrations name, once it is ready.
type CatchUp struct {
	// Targets lists the hooks to drain, read at each round from the
	// company as it is then.
	Targets func(ctx context.Context) []Target
	Memory  Memory
	Claims  Claims
	// Edge holds when the memory began ([coord.EdgeRecord.RememberedSince]).
	Edge EdgeReader

	// rested is, by credential, when its vendor may be asked again.
	rested map[string]time.Time
}

const (
	// SecondRound is how long after the first round ends the second begins:
	// a claim's life and a minute, so a redelivery the first round sent into
	// a claim a stopped node held is asked again once the claim lapsed.
	SecondRound = coord.ClaimTTL + time.Minute

	// roundBudget bounds one credential's round inside its claim, so no
	// other node takes the credential over while this one still asks.
	roundBudget = coord.MaxClaimTTL - 2*time.Minute

	// MaxAsksPerRound bounds one credential's asks in a round, which at
	// GitLab's pace of five a minute fits inside [roundBudget].
	MaxAsksPerRound = 100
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
	since, err := c.rememberedSince(ctx)
	if err != nil {
		// FAILS CLOSED: without the instant, any failure may be one a
		// person already resent while nothing remembered it.
		log.Warn("webhook_catchup_memory_unavailable", "error", err)
		return
	}
	for _, hooks := range byCredential(c.Targets(ctx)) {
		if ctx.Err() != nil {
			return
		}
		c.drain(ctx, since, hooks)
	}
}

// rememberedSince is when the memory began, or now while no node has
// recorded it, so a round asks for nothing the memory never saw. It is an
// instant asked of a vendor's log, whose clock no measure of the fleet's
// covers, so the memory's stamp is shown as it is.
func (c *CatchUp) rememberedSince(ctx context.Context) (time.Time, error) {
	rec, err := c.Edge.EdgeServing(ctx)
	switch {
	case err != nil:
		return time.Time{}, err
	case rec.RememberedSince.IsZero():
		return time.Now(), nil
	}
	return rec.RememberedSince.Shown(), nil
}

// byCredential groups targets by credential, in the order each first appears.
func byCredential(targets []Target) [][]Target {
	var groups [][]Target
	index := map[string]int{}
	for _, t := range targets {
		i, ok := index[t.Credential()]
		if !ok {
			i = len(groups)
			index[t.Credential()] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], t)
	}
	return groups
}

// Outcome is what one hook's drain did, as logged.
type Outcome struct {
	Hook                   string
	Woke                   bool
	Failed, Asked, Skipped int
	// Older counts the failures from before the memory began, left unasked.
	Older   int
	Stopped error
}

// claimPrefix keeps a drain's claim apart from every delivery's.
const claimPrefix = "redeliver|"

func (c *CatchUp) drain(ctx context.Context, since time.Time, hooks []Target) {
	credential := hooks[0].Credential()
	if until := c.rested[credential]; time.Now().Before(until) {
		log.Info("webhook_catchup_rate_limited", "credential", credential, "until", until,
			"detail", "the vendor asked this credential to wait past this round; the next start asks")
		return
	}
	key := claimPrefix + credential
	won, err := c.Claims.Claim(ctx, key, coord.MaxClaimTTL)
	switch {
	case err != nil:
		// FAILS CLOSED, unlike the edge's claim: a skipped drain costs a
		// start's catch-up, while two nodes draining spend one rate limit.
		log.Warn("webhook_catchup_claim_unavailable", "credential", credential, "error", err)
		return
	case !won:
		log.Debug("webhook_catchup_held_elsewhere", "credential", credential)
		return
	}
	defer func() {
		if err := c.Claims.Release(context.WithoutCancel(ctx), key); err != nil {
			log.Warn("webhook_catchup_release_failed", "credential", credential, "error", err)
		}
	}()
	bounded, cancel := context.WithTimeout(ctx, roundBudget)
	defer cancel()
	for _, out := range c.Drain(bounded, since, hooks...) {
		report(credential, out)
		var limited *RateLimited
		if errors.As(out.Stopped, &limited) {
			if c.rested == nil {
				c.rested = map[string]time.Time{}
			}
			c.rested[credential] = time.Now().Add(limited.wait())
		}
	}
}

// report logs one hook's outcome.
func report(credential string, out Outcome) {
	attrs := []any{"credential", credential, "hook", out.Hook, "woke", out.Woke,
		"failed", out.Failed, "asked", out.Asked, "skipped", out.Skipped, "older", out.Older}
	if out.Stopped != nil {
		log.Warn("webhook_catchup_stopped", append(attrs, "error", out.Stopped)...)
		return
	}
	if out.Woke || out.Asked > 0 || out.Older > 0 {
		log.Info("webhook_catchup_done", attrs...)
	}
}

// Drain is one credential's round over hooks without its claim. Each target in
// turn is woken, listed, then asked for each failure the fleet did not take,
// at one pace and within [MaxAsksPerRound]. A failed ask stops its hook, and no
// other of the target's; a rate limit, the round's last ask or the end of ctx
// stops the round. A failure whose newest attempt came before since is left:
// the memory cannot say whether it was taken.
func (c *CatchUp) Drain(ctx context.Context, since time.Time, hooks ...Target) []Outcome {
	r := &session{c: c, since: since, pace: newPacer(slowest(hooks))}
	defer r.pace.stop()
	outs := make([]Outcome, 0, len(hooks))
	for _, t := range hooks {
		if ctx.Err() != nil {
			break
		}
		out := r.drain(ctx, t)
		outs = append(outs, out)
		var limited *RateLimited
		if errors.As(out.Stopped, &limited) || errors.Is(out.Stopped, ErrRoundFull) {
			break
		}
	}
	return outs
}

// session is one credential's round: one pace and one count of asks across
// every hook the credential reaches.
type session struct {
	c     *CatchUp
	since time.Time
	pace  *pacer
	asked int
}

func (r *session) drain(ctx context.Context, t Target) Outcome {
	out := Outcome{Hook: t.Name()}
	if err := r.pace.wait(ctx); err != nil {
		out.Stopped = err
		return out
	}
	woke, err := t.Wake(ctx)
	out.Woke = woke
	if woke {
		r.pace.asked()
	}
	if err != nil {
		out.Stopped = fmt.Errorf("the hook is switched off and could not be switched on: %w", err)
		return out
	}
	failures, err := t.Failed(ctx)
	if err != nil {
		out.Stopped = fmt.Errorf("list the failed deliveries: %w", err)
		return out
	}
	out.Failed = len(failures)
	failing := map[string]bool{} // the hooks whose ask failed
	for _, f := range failures {
		switch {
		case failing[f.Hook]:
			continue
		case f.At.Before(r.since):
			out.Older++
			continue
		case f.Asked >= MaxAsks || r.c.taken(ctx, f.Key):
			out.Skipped++
			continue
		}
		if r.asked >= MaxAsksPerRound {
			out.Stopped = errors.Join(out.Stopped, ErrRoundFull)
			return out
		}
		if err := r.pace.wait(ctx); err != nil {
			out.Stopped = errors.Join(out.Stopped, err)
			return out
		}
		err := t.Redeliver(ctx, f)
		r.pace.asked()
		r.asked++
		switch {
		case err != nil:
			err = fmt.Errorf("ask for %s again: %w", f.Key, err)
		case t.Synchronous() && !r.c.taken(ctx, f.Key):
			out.Asked++
			err = fmt.Errorf("%s was sent again and not taken: %w", f.Key, ErrStillFailing)
		default:
			out.Asked++
			continue
		}
		failing[f.Hook], out.Stopped = true, errors.Join(out.Stopped, err)
		if _, limited := errors.AsType[*RateLimited](err); limited {
			return out
		}
	}
	return out
}

// ErrStillFailing is a redelivery that its vendor says the fleet did not take, or
// one of a synchronous vendor's that the memory doesn't have: the hook still
// fails, and asking on would count toward switching it off.
var ErrStillFailing = errors.New("the hook still fails")

// ErrRoundFull is a credential's round that asked [MaxAsksPerRound] times.
var ErrRoundFull = errors.New("the round asked its limit; the next start asks for the rest")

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

// slowest is the longest pace among hooks, the one their credential keeps.
func slowest(hooks []Target) time.Duration {
	var pace time.Duration
	for _, t := range hooks {
		pace = max(pace, t.Pace())
	}
	return pace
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

// wait returns once the interval since the last ask has passed, or ctx has ended.
func (p *pacer) wait(ctx context.Context) error {
	if p.timer == nil {
		return ctx.Err()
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
