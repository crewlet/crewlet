package evals

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// THE TWIN'S NOMINATION IS PROPOSAL.LAPSED, for every scope and state at
// every instant: a proposal holds its parked turn exactly when Lapsed says it
// can still move it. A twin that held a turn on a settled proposal (an
// earlier browser read already applied, its expiry fifteen minutes out) would
// let an eval pass that the backstop fails. Mutation: drop the settled case
// from holds and the applied rows go red.
func TestTheTwinHoldsATurnExactlyWhileLapsedSaysItWaits(t *testing.T) {
	t.Parallel()
	made := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	claimed := made.Add(5 * time.Second)
	read := proposal.BrowserActionPath + string(wire.BrowserRead)
	handoff := proposal.BrowserActionPath + string(wire.BrowserHandoff)
	var shapes []assistantdomain.Proposal
	for _, scope := range []wire.ProposalScope{wire.ScopeServer, wire.ScopePage, wire.ScopeBrowser} {
		for _, path := range []string{read, handoff} {
			for _, state := range wire.ProposalStates {
				p := assistantdomain.Proposal{Scope: scope, State: state, Path: path,
					CreatedAt: made, ExpiresAt: made.Add(proposal.TTL)}
				if state != wire.ProposalProposed {
					p.DecidedAt = claimed
				}
				shapes = append(shapes, p)
			}
		}
	}
	for _, p := range shapes {
		for _, after := range []time.Duration{time.Second, 44 * time.Second, 46 * time.Second,
			3 * time.Minute, 4 * time.Minute, 15 * time.Minute, 16 * time.Minute, time.Hour} {
			now := made.Add(after)
			got := holds(p, now, proposal.BrowserCutoffs(now))
			if want := !proposal.Lapsed([]assistantdomain.Proposal{p}, now); got != want {
				t.Errorf("a %s %s proposal on %s, %s after it was made: holds %v, Lapsed says %v",
					p.Scope, p.State, p.Path, after, got, want)
			}
		}
	}
}
