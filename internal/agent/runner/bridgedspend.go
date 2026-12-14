package runner

import "sync"

// meter is where a surface's delegated workers report what they cost, under
// mu.
//
// Every surface the runner builds names one, because which segment pays for a
// worker is decided where the surface is built and nowhere later. All but the
// executor's use [Runner.ownMeter], charged when this segment ends; the
// executor's uses [BridgedSpend].
type meter struct {
	spend *Spend
	mu    *sync.Mutex
}

// ownMeter is this segment's meter.
func (r *Runner) ownMeter() meter {
	return meter{spend: &r.spend, mu: &r.mu}
}

// BridgedSpend is what an executor run's BRIDGED calls cost the engine: the
// workers the harness delegated to through the seat's tools.
//
// Its own meter, because those calls happen after the launching segment has
// parked and charged its spend, often on another node: on that segment's
// spend they would go uncharged. Here, the bridge writes the running total to
// the run's row with each call it records, and the segment that resumes from
// the run pays it.
//
// Safe for concurrent use: a harness calls tools in parallel.
type BridgedSpend struct {
	mu    sync.Mutex
	spend Spend
}

// NewBridgedSpend is an empty meter.
func NewBridgedSpend() *BridgedSpend { return &BridgedSpend{} }

// NewBridgedSpendFrom is a meter that starts from what a run's bridged calls
// have already cost: the meter of an executor run a node takes over while it
// works ([Runner.ReopenAgentRun]).
//
// From the total, never from zero: the run's row keeps the larger total
// figure by figure, not a sum, so a meter restarted at zero would go
// uncharged until it had cost as much again as the run had before.
func NewBridgedSpendFrom(so Bridged) *BridgedSpend {
	b := NewBridgedSpend()
	b.spend.Workers, b.spend.WorkerInput, b.spend.WorkerOutput =
		so.Workers, so.WorkerInput, so.WorkerOutput
	return b
}

// Bridged is a [BridgedSpend]'s running total: how many delegated workers
// ran, and WorkerInput and WorkerOutput what they cost between them.
type Bridged struct {
	Workers      int
	WorkerInput  int
	WorkerOutput int
}

// Total is what the bridged calls have cost so far. Every figure only grows.
// Nil-safe: a run with no meter cost nothing it could count.
func (b *BridgedSpend) Total() Bridged {
	if b == nil {
		return Bridged{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return Bridged{Workers: b.spend.Workers, WorkerInput: b.spend.WorkerInput,
		WorkerOutput: b.spend.WorkerOutput}
}

// meterFor is the meter a bridged surface is built on: its workers counted on
// b instead of on this segment.
func (r *Runner) meterFor(b *BridgedSpend) meter {
	return meter{spend: &b.spend, mu: &b.mu}
}
