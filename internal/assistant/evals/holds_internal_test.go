package evals

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// THE TWIN'S NOMINATION IS PROPOSAL.LAPSED, for every scope and state at
// every instant, on one reading of a clock unmeasured, measured within
// fleettime.WindowClockErr, or measured past it, and on one reading of the
// assistant log's clock or none: a proposal holds its parked turn
// exactly when Lapsed says it can still move it. A twin that held a turn on a
// settled proposal (an earlier browser read already applied, its expiry
// fifteen minutes out) would let an eval pass that the backstop fails.
// Mutation: drop the settled case from holds and the applied rows go red;
// compare a browser stamp at or before its cutoff and an edge goes red.
func TestTheTwinHoldsATurnExactlyWhileLapsedSaysItWaits(t *testing.T) {
	t.Parallel()
	made := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	claimed := made.Add(5 * time.Second)
	read := wire.BrowserActionPath + string(wire.BrowserRead)
	handoff := wire.BrowserActionPath + string(wire.BrowserHandoff)
	var shapes []assistantdomain.Proposal
	for _, scope := range []wire.ProposalScope{wire.ScopeServer, wire.ScopePage, wire.ScopeBrowser} {
		for _, path := range []string{read, handoff} {
			for _, state := range wire.ProposalStates {
				p := assistantdomain.Proposal{Scope: scope, State: state, Path: path,
					CreatedAt: made, ExpiresAt: fleettime.StoredLapse(made.Add(proposal.TTL))}
				if state != wire.ProposalProposed {
					p.DecidedAt = claimed
				}
				shapes = append(shapes, p)
			}
		}
	}
	// AND AT EVERY WINDOW'S EDGE, inside its microsecond and just past it,
	// where the stored stamp's floor decides (ADR-0210).
	var edges []time.Duration
	for _, edge := range []time.Duration{
		proposal.BrowserClaimWindow + proposal.BrowserLapseGrace,
		5*time.Second + proposal.UnknownAfter,
		5*time.Second + proposal.BrowserStepWindow + proposal.BrowserLapseGrace,
		5*time.Second + proposal.BrowserHandoffWindow + proposal.BrowserLapseGrace,
	} {
		edges = append(edges, edge, edge+time.Microsecond-time.Nanosecond, edge+time.Microsecond)
	}
	for _, within := range []time.Duration{0, fleettime.WindowClockErr, 3 * fleettime.WindowClockErr} {
		for _, p := range shapes {
			for _, after := range append([]time.Duration{time.Second, 44 * time.Second, 46 * time.Second,
				3 * time.Minute, 4 * time.Minute, 15*time.Minute - 2*within, 15 * time.Minute,
				16 * time.Minute, time.Hour}, edges...) {
				now := made.Add(after)
				fleet := aheadBy(now, within).Pinned()
				for _, onLog := range []coord.LogReading{coord.LogAt(now), {}} {
					got := holds(p, proposal.ExpiredBy(fleet), proposal.BrowserCutoffs(onLog))
					if want := !proposal.Lapsed([]assistantdomain.Proposal{p}, fleet, onLog); got != want {
						t.Errorf("a %s %s proposal on %s, %s after it was made, measured within %s, "+
							"log read %v: holds %v, Lapsed says %v", p.Scope, p.State, p.Path, after,
							within, onLog.Read(), got, want)
					}
				}
			}
		}
	}
}

// aheadBy is a clock reading at now whose measure of the fleet's time puts it
// within ahead of this node's own, known within as much; zero is unmeasured.
func aheadBy(now time.Time, within time.Duration) fleettime.Clock {
	if within == 0 {
		return fleettime.New(func() time.Time { return now }, nil)
	}
	return fleettime.New(func() time.Time { return now },
		func() (time.Duration, time.Duration, bool) { return -within, within, true })
}
