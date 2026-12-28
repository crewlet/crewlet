package engine

import (
	"context"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/issuereport"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/store"
)

// stopSteps is what is left of a stop that waits for no turn, git request or peer any more may
// take, beside the allowance its leases are given back on. The steps that need neither store
// come to 130 s with each at its bound: the listeners and the assistant 25, the sandbox
// coordinator 90, Gitlet 15. What publishes the last records waits out its bound only where the
// event stream takes none, and then has nothing to lose by being cut.
const stopSteps = 135 * time.Second

// StopLimit is how long a stop may take from there where seats are leased for ttl: 150 s at the
// shipped TTL, WHICH IS WHAT A HOST IS TOLD TO ALLOW, so that the engine ends no stop that its
// host would have let go on.
func StopLimit(ttl time.Duration) time.Duration { return seat.StopAllowance(ttl) + stopSteps }

// Closing says that the node has waited for all it waits for as it goes, and now closes what it
// serves on and stops ([Engine.Stop], which says it where nothing else has). Until that is over
// the process ends itself once it takes longer than [StopLimit]: a step that hangs would leave
// the node neither up nor down until somebody killed it.
func (e *Engine) Closing(ctx context.Context) {
	// The store as it is now: the teardown lets go of it as it closes it.
	var db *store.DB
	if e.backends != nil {
		db = e.backends.Store
	}
	e.stopGuard.begin(ctx, StopLimit(e.LeaseTTL()), func() bool { return e.awaitsCopy.Load() || db.Copying() },
		e.leaveWedged(issuereport.WedgedStop))
	if e.closes != nil {
		e.closes(e.stopGuard.watches)
	}
}

// stopGuard watches one stop, from [Engine.Closing] until it is over.
type stopGuard struct {
	mu       sync.Mutex
	over     bool
	watchdog *seat.Watchdog
}

// begin has the process end unless [stopGuard.end] comes within limit, counted from the last
// moment held was true: while a database is copied, which nothing can cut. wedged is told as
// it ends ([seat.Watchdog.OnWedge]). Once.
func (g *stopGuard) begin(ctx context.Context, limit time.Duration, held func() bool, wedged func(seat.Stall)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.over || g.watchdog != nil {
		return
	}
	g.watchdog = seat.NewStopWatchdog(limit)
	g.watchdog.Watch("the node's stop", &stopPulse{held: held, last: time.Now()})
	g.watchdog.OnWedge(wedged)
	g.watchdog.Start(context.WithoutCancel(ctx))
}

// watches reports whether a stop is being watched.
func (g *stopGuard) watches() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.watchdog != nil && !g.over
}

// end is the stop being over, and none is watched after it.
func (g *stopGuard) end() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.over = true
	if g.watchdog != nil {
		g.watchdog.Stop()
	}
}

// stopPulse is a stop as its watchdog sees it: it turns only while held is true.
type stopPulse struct {
	held func() bool
	mu   sync.Mutex
	last time.Time
}

// Beat is [seat.Pulse].
func (p *stopPulse) Beat() (last time.Time, live bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held() {
		p.last = time.Now()
	}
	return p.last, true
}

var _ seat.Pulse = (*stopPulse)(nil)
