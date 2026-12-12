package proposal_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// brokerStamped are a browser call made at noon and still unclaimed, one
// claimed five seconds later, a hand-off claimed then, and a server write
// executing since noon: every instant the assistant log's applier stamps
// that a window ages.
func brokerStamped() (unclaimed, step, handoff, write assistantdomain.Proposal) {
	claimed := noon.Add(5 * time.Second)
	expires := lapseAt(noon.Add(proposal.TTL))
	unclaimed = assistantdomain.Proposal{Scope: wire.ScopeBrowser, State: wire.ProposalApproved,
		Path: wire.BrowserActionPath + string(wire.BrowserRead), CreatedAt: noon, ExpiresAt: expires}
	step = assistantdomain.Proposal{Scope: wire.ScopeBrowser, State: wire.ProposalApplying,
		Path: wire.BrowserActionPath + string(wire.BrowserAct), CreatedAt: noon, DecidedAt: claimed,
		ExpiresAt: expires}
	handoff = step
	handoff.Path = wire.BrowserActionPath + string(wire.BrowserHandoff)
	write = assistantdomain.Proposal{Scope: wire.ScopeServer, State: wire.ProposalExecuting,
		CreatedAt: noon, DecidedAt: noon, ExpiresAt: expires}
	return unclaimed, step, handoff, write
}

// A WINDOW THAT AGES WHAT THE ASSISTANT LOG STAMPED FIRES EXACTLY AT ITS EDGE ON
// THAT LOG'S CLOCK, on a node an hour ahead of it and on one an hour behind
// (ADR-0210): the claim, a step's and a hand-off's report, the cutoffs the
// backstop nominates by, and a write's unknown, each a nanosecond before its
// edge and at it. The node's clock, unmeasured, is its fleet time too, so a
// judge that read either goes red by an hour. Mutation: judge any window on
// the fleet clock, the raw node clock or time.Now.
func TestABrokerStampedWindowFiresAtItsEdgeOnTheLogsClockWhateverTheNodeReads(t *testing.T) {
	t.Parallel()
	unclaimed, step, handoff, write := brokerStamped()
	claimed := step.DecidedAt
	grace := proposal.BrowserLapseGrace
	for _, skew := range []time.Duration{time.Hour, -time.Hour} {
		// A window's fires is whether a judgment on a node's clock and one
		// reading of the log's finds it passed.
		type window struct {
			name  string
			edge  time.Time
			fires func(node fleettime.Clock, onLog proposal.LogReading) bool
		}
		lapsed := func(p assistantdomain.Proposal) func(fleettime.Clock, proposal.LogReading) bool {
			return func(node fleettime.Clock, onLog proposal.LogReading) bool {
				return proposal.Lapsed([]assistantdomain.Proposal{p}, node, onLog)
			}
		}
		windows := []window{
			{"the claim", noon.Add(proposal.BrowserClaimWindow),
				func(_ fleettime.Clock, onLog proposal.LogReading) bool { return !proposal.ClaimOpen(unclaimed, onLog) }},
			{"an unclaimed call's lapse", noon.Add(proposal.BrowserClaimWindow + grace), lapsed(unclaimed)},
			{"a step's report", claimed.Add(proposal.BrowserStepWindow + grace), lapsed(step)},
			{"a hand-off's report", claimed.Add(proposal.BrowserHandoffWindow + grace), lapsed(handoff)},
			{"a write's unknown", noon.Add(proposal.UnknownAfter),
				func(node fleettime.Clock, onLog proposal.LogReading) bool {
					return proposal.StateNow(write, node, onLog) == wire.ProposalUnknown
				}},
		}
		for _, w := range windows {
			before := w.edge.Add(-time.Nanosecond)
			if w.fires(fixedAt(before.Add(skew)), proposal.LogAt(before)) {
				t.Errorf("on a node %s off the log, %s fired a nanosecond before its edge", skew, w.name)
			}
			if !w.fires(fixedAt(w.edge.Add(skew)), proposal.LogAt(w.edge)) {
				t.Errorf("on a node %s off the log, %s did not fire at its edge", skew, w.name)
			}
		}
		// THE CUTOFFS the backstop's SQL nominates by are the very stamps at
		// each window's edge, and a stamp is nominated when it is at or
		// before its cutoff.
		cuts := []struct {
			name       string
			edge, want time.Time
			cut        func(assistantdomain.BrowserCutoffs) time.Time
		}{
			{"unclaimed", noon.Add(proposal.BrowserClaimWindow + grace), unclaimed.CreatedAt,
				func(c assistantdomain.BrowserCutoffs) time.Time { return c.Unclaimed }},
			{"step", claimed.Add(proposal.BrowserStepWindow + grace), claimed,
				func(c assistantdomain.BrowserCutoffs) time.Time { return c.Step }},
			{"hand-off", claimed.Add(proposal.BrowserHandoffWindow + grace), claimed,
				func(c assistantdomain.BrowserCutoffs) time.Time { return c.Handoff }},
		}
		for _, c := range cuts {
			if got := c.cut(proposal.BrowserCutoffs(proposal.LogAt(c.edge))); !got.Equal(c.want) {
				t.Errorf("at its edge on the log the %s cutoff is %v, want the stamp %v", c.name, got, c.want)
			}
		}
	}
}

// AN UNREAD LOG CLOCK PASSES NO WINDOW THE LOG STAMPED, however long past every
// edge the node's own clock reads (ADR-0210): a browser call stays claimable
// and holds its turn, a write is never read unknown, and the backstop's
// cutoffs are the zero instants, which no stamp is at or before. A judgment
// waits for a clock that reads. Mutation: read an unread log as passed, or
// fall back to another clock, and each goes red.
func TestAnUnreadLogClockPassesNoWindowTheLogStamped(t *testing.T) {
	t.Parallel()
	unclaimed, step, handoff, write := brokerStamped()
	node := fixedAt(noon.Add(24 * time.Hour))
	var unread proposal.LogReading
	if unread.Read() {
		t.Fatal("the zero reading reads as a clock that answered")
	}
	if !proposal.ClaimOpen(unclaimed, unread) {
		t.Error("an unread log closed a browser call's claim window")
	}
	for _, p := range []assistantdomain.Proposal{unclaimed, step, handoff} {
		if proposal.Lapsed([]assistantdomain.Proposal{p}, node, unread) {
			t.Errorf("an unread log lapsed a %s browser call on %s", p.State, p.Path)
		}
	}
	if got := proposal.StateNow(write, node, unread); got != wire.ProposalExecuting {
		t.Errorf("on an unread log an executing write reads %s, want executing", got)
	}
	cut := proposal.BrowserCutoffs(unread)
	if !cut.Unclaimed.IsZero() || !cut.Step.IsZero() || !cut.Handoff.IsZero() {
		t.Errorf("an unread log's cutoffs are %+v, want the zero instants", cut)
	}
	if proposal.LogAt(time.Time{}).Read() {
		t.Error("a read of the zero instant reads as a clock that answered")
	}
}
