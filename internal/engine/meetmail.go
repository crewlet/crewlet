package engine

import (
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// carriedMail is the mail that carried each run parked in a meet on. What waits for a run is
// handed back at each of its parks, so a message that no job of it takes (its record refuses
// it, or its harness reads none) would carry it on at every one, a job each. SO A MESSAGE
// CARRIES A RUN ON ONCE, and again only once the run's record took one of those that waited
// with it: that job may have had no room for more, or not have read it. What the
// meet says is never held to it.
//
// THIS NODE ALONE KNOWS, and a seat that moves is read afresh: its next holder has each
// message that waits carry the run on once more, at worst a job opened for nothing.
type carriedMail struct {
	mu sync.Mutex
	by map[string]map[string]*runCarried // By seat, then turn.
}

// runCarried is one run's: the messages that carried it on since its record last took one,
// and those it took, each of which counts once.
type runCarried struct{ by, took []string }

// carries reports whether ids, mail for run that waits for it, carry it on, and remembers
// them; before says that they did already, every one.
func (c *carriedMail) carries(run sandbox.PendingRun, ids []string) (carries, before bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	had := c.by[run.AgentHandle][run.TurnID]
	if had == nil {
		if len(ids) == 0 {
			return false, false
		}
		if c.by == nil {
			c.by = map[string]map[string]*runCarried{}
		}
		if c.by[run.AgentHandle] == nil {
			c.by[run.AgentHandle] = map[string]*runCarried{}
		}
		had = &runCarried{}
		c.by[run.AgentHandle][run.TurnID] = had
	}
	took := slices.DeleteFunc(slices.Clone(had.by), func(id string) bool {
		return !run.HoldsWake(id) || slices.Contains(had.took, id)
	})
	if len(took) > 0 {
		had.by, had.took = nil, append(had.took, took...)
	}
	for _, id := range ids {
		if !slices.Contains(had.by, id) {
			had.by, carries = append(had.by, id), true
		}
	}
	return carries, len(ids) > 0 && !carries
}

// forget takes back that ids carried run on: the write that says so did not answer.
func (c *carriedMail) forget(run sandbox.PendingRun, ids []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if had := c.by[run.AgentHandle][run.TurnID]; had != nil {
		had.by = slices.DeleteFunc(had.by, func(id string) bool { return slices.Contains(ids, id) })
	}
}

// prune forgets handle's runs that are not in listed, every one the seat has: they are over.
func (c *carriedMail) prune(handle string, listed []sandbox.PendingRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for turn := range c.by[handle] {
		if !slices.ContainsFunc(listed, func(run sandbox.PendingRun) bool { return run.TurnID == turn }) {
			delete(c.by[handle], turn)
		}
	}
}

// forgetSeat drops what carried handle's runs on: its next holder keeps its own.
func (c *carriedMail) forgetSeat(handle string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.by, handle)
}
