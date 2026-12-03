package cache

import (
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/gitlet/cache/internal/seam"
)

func init() { seam.Settle = func(c any) []string { return c.(*Cache).settle() } }

// settle is cachetest.Settle: the maintainer's passes run now, as they would
// once every copy's packs had stood still for MidxDebounce, so a suite outside
// the package waits on the maintenance rather than the debounce and the tick.
// Each round takes every pack as settled (debounced), waits out every run in
// flight (one the running maintainer started too, which a pass skips), and
// runs a pass. It ends at a pass that starts nothing with nothing in flight, or
// none of whose runs ran every step (refused a slot, or failed: the next tick
// asks again). It answers, sorted, the repositories whose runs it waited out
// ran every step.
func (c *Cache) settle() []string {
	ran := map[string]bool{}
	wait := func(runs []*maintRun) (maintained bool) {
		for _, m := range runs {
			<-m.done
			if m.maintained {
				ran[m.e.id], maintained = true, true
			}
		}
		return maintained
	}
	for {
		wait(c.inFlight())
		c.debounced()
		if !c.enter() {
			break
		}
		started := c.maintainerPass(c.life)
		c.leave()
		if len(started) > 0 && !wait(started) || len(started) == 0 && len(c.inFlight()) == 0 {
			break
		}
	}
	return slices.Sorted(maps.Keys(ran))
}

// inFlight is every maintenance run in flight.
func (c *Cache) inFlight() []*maintRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	var runs []*maintRun
	for _, e := range c.entries {
		e.mu.Lock()
		if e.maint != nil {
			runs = append(runs, e.maint)
		}
		e.mu.Unlock()
	}
	return runs
}

// debounced takes every copy's packs to have stood still for MidxDebounce,
// the one wait of due's that settle skips.
func (c *Cache) debounced() {
	settled := c.now().Add(-MidxDebounce)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		e.mu.Lock()
		if e.lastAdded.After(settled) {
			e.lastAdded = settled
		}
		e.mu.Unlock()
	}
}
