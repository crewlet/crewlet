package sandbox

import (
	"context"
	"errors"
	"maps"
	"time"
)

// # Passes nobody can read
//
// The collection at OVER asks a box that may never answer: its host died after
// the passes' end was recorded, or the read fails here each time. It is given up
// as a stop's and a collection's reads are, by one node's clock: a host silent
// for the host grace ([Coordinator.hostSilence]'s rule), any other failure after
// [MinConnectFailures] attempts spanning [ConnectGiveUp]. The passes are then
// collected unread, the launch's record saying what the answer's read found.
// Kept here and not on the ending's retry series: an ending waiting in
// [StatusFinishing] keeps none, and its attempts are the announcements'.

// passesUnread is how long the box of one job's passes has gone unread by this
// node: its host silent, or the reads that failed since the first of them.
type passesUnread struct {
	handle   string
	launch   string
	silent   silence
	failures int
	first    time.Time
}

// passesGivenUp reports whether the passes of run's job are past asking again,
// the read started at asked having failed with err: never for a read that did
// not start, nor for a silence of this node's own store, which say nothing of
// the box.
func (c *Coordinator) passesGivenUp(run PendingRun, asked time.Time, err error) bool {
	here, m, now := c.hosts(run), c.mgr(), c.now()
	silent := errors.Is(err, ErrBoxHostSilent) || errors.Is(err, ErrStoreSilent)
	if errors.Is(err, errReadUnstarted) || here && errors.Is(err, ErrStoreSilent) {
		return false
	}
	c.mu.Lock()
	u := c.unreadPasses[run.TurnID]
	if u == nil || u.launch != run.LaunchID {
		u = &passesUnread{handle: run.AgentHandle, launch: run.LaunchID}
		if c.unreadPasses == nil {
			c.unreadPasses = map[string]*passesUnread{}
		}
		c.unreadPasses[run.TurnID] = u
	}
	var since time.Time
	if silent {
		since = u.silent.after(run.LaunchID, asked, err)
	} else {
		u.failures++
		if u.first.IsZero() {
			u.first = now
		}
	}
	failing := u.failures >= MinConnectFailures && now.Sub(u.first) >= ConnectGiveUp
	c.mu.Unlock()
	switch {
	case !silent:
		return failing
	case run.Ending != nil:
		return c.hostGivenUp(run, since)
	}
	// A RELAUNCH'S FRAME, whose run has no ending to date the wait by.
	return m != nil && !since.IsZero() && now.Sub(since) >= m.HostGrace()
}

// passesSettled forgets how long the box of turnID's passes went unread: they
// are collected, or the run is gone.
func (c *Coordinator) passesSettled(turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.unreadPasses, turnID)
}

// releaseUnreadPassesLocked forgets it for every run of handle's seat: its next
// holder counts from its own first ask. Under mu.
func (c *Coordinator) releaseUnreadPassesLocked(handle string) {
	maps.DeleteFunc(c.unreadPasses, func(_ string, u *passesUnread) bool { return u.handle == handle })
}

// sayPassesGivenUp logs that run's passes are collected with their box unread.
func sayPassesGivenUp(ctx context.Context, run PendingRun, err error) {
	log.WarnContext(ctx, "sandbox_passes_given_up", "turn_id", run.TurnID, "launch_id", run.LaunchID,
		"sandbox_id", run.SandboxID, "node", run.LaunchNode, "error", err.Error(),
		"detail", "the box the run's harness's passes ran in could not be read within the bound a read is "+
			"given; the run goes on, its record saying what the answer's read found spent")
}
