package engine

import (
	"github.com/crewlet/crewlet/internal/agent/extension"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/auxspend"
)

// The round-cap extension judge: the one [extension.Judge] implementation,
// so a phase that runs out of rounds while making progress is told apart
// from one that is thrashing.

// judgeFor builds this seat's extension judge, or nil.
//
// Per turn, because the model it asks comes from the SEAT's chain: a company
// can put a cheap judge on one role and none on another. Nil (no models for
// the seat, no epoch) is not a failure: extension.Consider reads it as "do
// not ask".
//
// use's Budget meters the judge's own call, asked immediately before it
// ([extension.LLMJudge.WithHold]).
func (e *Engine) judgeFor(c *Company, handle string, use auxspend.Use) extension.Judge {
	if c == nil || c.Org == nil || c.Models == nil {
		return nil
	}
	seat := c.Org.AgentSeatByHandle(handle)
	if seat == nil {
		return nil
	}
	// HEAD, not the chain: a failed judge call falling through to a second
	// model spends twice on a question whose refusal costs nothing, since
	// Consider turns any error into the rescue anyway.
	member, err := c.Models.Take(seat, phase.Judge)
	if err != nil {
		log.Debug("extension_judge_unavailable", "seat", handle, "error", err.Error())
		return nil
	}
	// NewLLMJudge returns nil for a nil provider, the same nil-judge path.
	key := member.Key
	inFlight := inFlightProvider{inner: member.Provider,
		begin: func() func() { return c.Models.Begin(seat, phase.Judge, key) }}
	judge := extension.NewLLMJudge(inFlight, member.Key)
	if use.Budget != nil {
		judge = judge.WithHold(use.Budget)
	}
	if judge == nil {
		return nil
	}
	return judge
}
