package modelpass

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
)

// DeepBounds are what a run in rounds may spend: tokens, wall minutes and rounds.
type DeepBounds struct {
	Tokens  int
	Minutes int
	Rounds  int
}

// DefaultDeepBounds are a deep run's bounds where the company sets none.
var DefaultDeepBounds = DeepBounds{Tokens: 2_000_000, Minutes: 20, Rounds: 80}

// windDown is the share of a bound at which the reads tell the run to finish.
const windDown = 85

// The stops a run in rounds ends at.
const (
	StoppedDone    = "done"
	StoppedTokens  = "tokens"
	StoppedMinutes = "minutes"
	StoppedRounds  = "rounds"
)

// ran is cfg's run, what it came to beside its error: a loop that ends in one answers nothing
// else, though the rounds before it are paid for ([toolloop.Progress]).
func ran(ctx context.Context, cfg toolloop.Config) (toolloop.Result, error) {
	progress := &toolloop.Progress{}
	cfg.Progress = progress
	res, err := toolloop.Run(ctx, cfg)
	if res == nil {
		return progress.Snapshot(), err
	}
	return *res, err
}

// pace is what a run has spent of its bounds.
type pace struct {
	meter  *ceilingMeter
	bounds DeepBounds
	start  time.Time
	now    func() time.Time

	mu       sync.Mutex
	stopping string
}

func newPace(deps Deps, b DeepBounds) *pace {
	now := time.Now
	if deps.Now != nil {
		now = deps.Now
	}
	return &pace{meter: &ceilingMeter{inner: deps.Budget, ceiling: b.Tokens}, bounds: b, start: now(), now: now}
}

// winding is the bound the run is near, "" while it has room: its tokens or
// its minutes. Its rounds are the loop's own, whose last round is told to
// finish.
func (p *pace) winding() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopping != "" {
		return p.stopping
	}
	p.meter.mu.Lock()
	spent := p.meter.spent
	p.meter.mu.Unlock()
	switch {
	case spent*100 >= windDown*p.bounds.Tokens:
		p.stopping = StoppedTokens
	case p.now().Sub(p.start)*100 >= windDown*time.Duration(p.bounds.Minutes)*time.Minute:
		p.stopping = StoppedMinutes
	}
	return p.stopping
}

// woundDown is the bound the run wound down at, "" where it did not.
func (p *pace) woundDown() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopping
}

// minutes is the wall time the run has taken.
func (p *pace) minutes() float64 { return p.now().Sub(p.start).Minutes() }

// stop is the bound the loop's run ended at ([StoppedDone] for none), or why it
// failed, "" where it did not. run is the context the loop ran in, held to the
// run's minutes under ctx; finished says that it had handed over what it was to
// before err ended it.
func (p *pace) stop(ctx, run context.Context, res toolloop.Result, err error, finished bool) (by, failed string) {
	var budget *toolloop.BudgetError
	switch wound := p.woundDown(); {
	case errors.As(err, &budget) && budget.Scope == CeilingScope:
		return StoppedTokens, ""
	case errors.As(err, &budget):
		return "", "The company's token budget is spent for now, so the run stopped."
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(run.Err(), context.DeadlineExceeded):
		return StoppedMinutes, ""
	case err != nil && !finished:
		return "", "The Advisor's model did not answer: " + stopped(ctx, err).Error()
	case wound != "":
		return wound, ""
	case err == nil && res.RoundsUsed >= p.bounds.Rounds:
		return StoppedRounds, ""
	}
	return StoppedDone, ""
}
