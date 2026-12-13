package observe

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/org"
)

// BootSeed is one read that fills the live projection with what happened
// before this process started: the fleet's history ([Seed]), the paused seats,
// the executors in their boxes.
//
// A SEED IS READ UNTIL IT LANDS. A boot used to give every seed one attempt
// inside one budget, so a seed that missed it, a slow store or a peer that did
// not answer, left the screens it fills starting at the boot for the life of
// the process, and `/health` said `seeded_from.complete: false` until the next
// restart. [Seeding.Start] reads each one again until it completes.
type BootSeed struct {
	// Name is what the seed fills, for a person reading the log.
	Name string

	// NotSeeded and Seeded are the log events: a WARN for an attempt that
	// did not complete, and an INFO once it lands after the node began to
	// serve without it.
	NotSeeded, Seeded string

	// Hint is what an operator reads beside NotSeeded: what the screens
	// show until the seed lands.
	Hint string

	// Attempt reads the seed once and lands what it read, returning an
	// error when what it landed is not complete. It may land part of the
	// seed and fail, and is called again: so landing must be idempotent,
	// which every projection seed is ([livestate.LiveState.Seed]).
	Attempt func(ctx context.Context) error
}

// HistorySeed is [Seed] as a boot seed: the fleet's history, complete once
// every read was answered by every node the roster names, which is what
// `/health` reports as `seeded_from`.
//
// The ORG IS ASKED AT EVERY ATTEMPT, so a company applied while a seed was
// still being read again has its seats' turns read.
func HistorySeed(history FleetHistory, organization func() *org.Organization, live Seeded) BootSeed {
	return BootSeed{
		Name:      "the live projection's history",
		NotSeeded: "live_projection_not_seeded", Seeded: "live_projection_seeded",
		Hint: "the activity feed, the spend rollup and each seat's last turn start at " +
			"this process's boot until the seed lands; older history is answered by " +
			"the events, turns and tokens queries meanwhile",
		Attempt: func(ctx context.Context) error {
			coverage, err := Seed(ctx, history, organization(), live)
			if err != nil {
				return err
			}
			if !coverage.Complete {
				return incomplete(coverage)
			}
			return nil
		},
	}
}

// incomplete says which nodes a seed that read without an error still missed.
func incomplete(c eventfan.Coverage) error {
	missing := c.Missing()
	if len(missing) == 0 {
		return fmt.Errorf("observe: the seed could not read the fleet's roster")
	}
	return fmt.Errorf("observe: the seed did not hear from %s", strings.Join(missing, ", "))
}

// Seeding is the boot seeds, read side by side, each until it lands, and read
// again from the start whenever the live feed they back missed events the
// stream no longer holds ([Seeding.Again]).
//
// SIDE BY SIDE, for [Seed]'s own reason one level up: read one after another
// under one budget, the history seed on a large store spent the whole budget
// and handed the pauses and the executors an expired context, so two reads of
// milliseconds failed every boot behind one slow one.
type Seeding struct {
	seeds []BootSeed
	// landed holds one channel per seed, closed when it first lands or the
	// seeding stops.
	landed []chan struct{}
	// serving is set once the node serves without every seed landed,
	// which is when a seed's landing is worth a line of its own.
	serving atomic.Bool
	wg      sync.WaitGroup

	mu sync.Mutex
	// run is the seeds' context once [Seeding.Start] began them, cancelled
	// by [Seeding.Stop]; stopped is Stop having begun.
	run     context.Context
	cancel  context.CancelFunc
	stopped bool
	// reading says a goroutine reads seed i, again that a read was asked for
	// after it began, and closed that landed[i] is closed.
	reading, again, closed []bool
}

// The retry of a seed that did not land: doubling from the fleet read budget,
// the longest a silent peer is waited for inside one attempt, so a peer is
// never asked again sooner than it was just given, up to the interval the
// projection re-reads its other durable record at
// ([livestate.ReconcileInterval]), so a seed that stays incomplete costs at
// most one attempt per interval. Spread by a fifth, as every interval a fleet
// shares is ([backoff.Jitter]), so nodes that booted together do not retry
// against one peer on the same second.
const (
	seedRetryBase    = eventfan.FleetReadBudget
	seedRetryCeiling = livestate.ReconcileInterval
	seedRetryJitter  = 0.2
)

// NewSeeding is the seeds, not yet read: [Seeding.Start] begins them. Apart
// from Start, so a live feed can be handed [Seeding.Again] before the first
// read begins.
func NewSeeding(seeds ...BootSeed) *Seeding {
	s := &Seeding{seeds: seeds, reading: make([]bool, len(seeds)),
		again: make([]bool, len(seeds)), closed: make([]bool, len(seeds))}
	for range seeds {
		s.landed = append(s.landed, make(chan struct{}))
	}
	return s
}

// Start reads every seed, each on its own goroutine, again after every attempt
// that did not complete until it lands or ctx ends. The seeds are
// [Seeding.Stop]'s to end. Once only.
func (s *Seeding) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run != nil || s.stopped {
		return
	}
	run, cancel := context.WithCancel(ctx)
	s.run, s.cancel = run, cancel
	for i := range s.seeds {
		s.readLocked(run, i)
	}
}

// Again reads every seed again from the start, each until it lands: a seed
// still being read is read once more after it lands, since what it read may
// predate the gap. Before [Seeding.Start] it does nothing, the first reads
// being after anything already missed. Nil-safe.
func (s *Seeding) Again() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == nil || s.stopped {
		return
	}
	for i := range s.seeds {
		if s.reading[i] {
			s.again[i] = true
			continue
		}
		s.readLocked(s.run, i)
	}
}

// readLocked starts a goroutine reading seed i under run, [Seeding.Start]'s
// context, until it lands, then again for as long as [Seeding.Again] asked
// meanwhile. Under mu.
func (s *Seeding) readLocked(run context.Context, i int) {
	s.reading[i] = true
	s.wg.Go(func() {
		for {
			s.read(run, s.seeds[i])
			s.mu.Lock()
			if !s.closed[i] {
				s.closed[i] = true
				close(s.landed[i])
			}
			if !s.again[i] || run.Err() != nil {
				s.reading[i] = false
				s.mu.Unlock()
				return
			}
			s.again[i] = false
			s.mu.Unlock()
		}
	})
}

// read attempts one seed until it lands or ctx ends.
func (s *Seeding) read(ctx context.Context, seed BootSeed) {
	for attempt := 1; ; attempt++ {
		err := seed.Attempt(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			if attempt > 1 || s.serving.Load() {
				log.InfoContext(ctx, seed.Seeded, "attempts", attempt)
			}
			return
		}
		wait := backoff.Jitter(backoff.Doubling(attempt, seedRetryBase, seedRetryCeiling), seedRetryJitter)
		// THE FIRST FAILURE AND EVERY TENTH, as the custody retry logs: a
		// seed that stays incomplete is retried every interval, and a line
		// per attempt would bury what it says.
		if attempt == 1 || attempt%10 == 0 {
			log.WarnContext(ctx, seed.NotSeeded, "error", err.Error(), "attempt", attempt,
				"retry_in", wait.String(), "hint", seed.Hint)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// Wait waits up to budget for every seed to land, and logs and returns the name
// of each still being read: what the node starts serving without. Those land as
// they complete, and land on every open screen too.
func (s *Seeding) Wait(ctx context.Context, budget time.Duration) []string {
	timer := time.NewTimer(budget)
	defer timer.Stop()
	for _, landed := range s.landed {
		select {
		case <-landed:
		case <-timer.C:
			return s.pending(ctx, budget)
		case <-ctx.Done():
			return s.pending(ctx, budget)
		}
	}
	return nil
}

// pending is every seed not yet landed, said once and marked, so each logs its
// landing when it lands.
func (s *Seeding) pending(ctx context.Context, budget time.Duration) []string {
	var out []string
	for i, landed := range s.landed {
		select {
		case <-landed:
		default:
			out = append(out, s.seeds[i].Name)
		}
	}
	if len(out) > 0 {
		s.serving.Store(true)
		log.InfoContext(ctx, "boot_seeds_pending", "seeds", out, "budget", budget.String(),
			"hint", "the node serves without them; each is read until it lands, "+
				"and every open screen is sent it then")
	}
	return out
}

// Stop ends every seed still being read and waits for it: no read begins after
// it. Nil-safe.
func (s *Seeding) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stopped = true
	if s.cancel != nil {
		s.cancel()
	}
	for i, closed := range s.closed {
		if !closed {
			s.closed[i] = true
			close(s.landed[i])
		}
	}
	s.mu.Unlock()
	s.wg.Wait()
}
