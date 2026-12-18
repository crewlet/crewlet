package engine

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// boxCurve is what a run on member in cell is weighed by against this node's
// box line: its harness's measured peak with what the cell holds for a job
// beside it ([executor.ResidentPeakOn]), and the line;
// ok false where the cell holds none of the node's memory, or the node keeps
// no line, and the run is weighed at nothing.
func (l *agentLauncher) boxCurve(company *config.Company, member *harness.Provider,
	cell sandbox.Placement) (peak executor.ResidentPeak, line int64, ok bool) {

	kept := l.engine.boxMemory.Load()
	if kept == nil || kept.line == 0 || member == nil || !company.OnHost(config.Placement(cell)) {
		return executor.ResidentPeak{}, 0, false
	}
	peak, ok = executor.ResidentPeakOn(member.Harness(), cell)
	return peak, kept.line, ok
}

// tooHeavy is req less each session it offers whose run, counted, would hold
// more than this node's whole box line ([agentLauncher.boxCurve]): no release
// would ever admit it, so it is not continued ([executorkeep.LossNodeMemory])
// and its run starts a session of its own, as the budget's floor drops one
// ([agentLauncher.continuedFloor]). A session nobody counted is never dropped
// for it ([agentLauncher.boxWeight]).
func (l *agentLauncher) tooHeavy(ctx context.Context, req runner.AgentRunRequest, company *config.Company,
	member *harness.Provider, cell sandbox.Placement, inBox bool) runner.AgentRunRequest {

	peak, line, ok := l.boxCurve(company, member, cell)
	if !ok {
		return req
	}
	heavy := func(plain int64) string {
		if plain <= 0 || peak.Resuming(plain) <= line {
			return ""
		}
		return fmt.Sprintf("the session is %d MiB of text, which %s resumes at about %d MiB of the node's "+
			"memory, and the node keeps %d MiB for all its boxes' harness runs", plain>>20, member.Harness(),
			peak.Resuming(plain)>>20, line>>20)
	}
	var keptWhy, inPlaceWhy string
	if s := req.Session; s != nil {
		keptWhy = heavy(s.Basis.PlainBytes)
	}
	if c := req.Continue; c != nil && c.SessionID != "" && inBox {
		inPlaceWhy = heavy(c.PlainBytes)
	}
	offered := req.Session
	if keptWhy != "" {
		req.Session = nil
	}
	if inPlaceWhy != "" {
		fresh := *req.Continue
		fresh.SessionID = ""
		req.Continue = &fresh
	}
	switch {
	case keptWhy != "":
		req.NotContinued = droppedVerdict(offered, executorkeep.LossNodeMemory, keptWhy)
	case inPlaceWhy != "" && req.Session == nil:
		req.NotContinued = droppedVerdict(nil, executorkeep.LossNodeMemory, inPlaceWhy)
	default:
		return req
	}
	outcome := "the run starts a session of its own"
	if req.Session != nil || (req.Continue != nil && req.Continue.SessionID != "" && inBox) {
		outcome = "the launch offers its run the other session it may continue"
	}
	sayNotContinued(ctx, l.seat.Handle(), l.turn.RunID, *req.NotContinued, "outcome", outcome)
	return toldAgain(req, inBox)
}

// boxWeight is what req's run holds of this node's box line
// ([sandbox.LaunchRequest.BoxWeight]): its harness's peak at the largest
// session the launch still offers it, its base where it offers none. A
// session nobody counted is weighed at the largest its harness resumes. HELD
// TO THE LINE: that weight, or a base past a line a later revision outgrew
// ([Engine.boxesWanted]), runs alone rather than never. Zero where
// [agentLauncher.boxCurve] weighs nothing.
func (l *agentLauncher) boxWeight(req runner.AgentRunRequest, company *config.Company, member *harness.Provider,
	cell sandbox.Placement, inBox bool) int64 {

	peak, line, ok := l.boxCurve(company, member, cell)
	if !ok {
		return 0
	}
	weight := peak.Base()
	if s := req.Session; s != nil {
		weight = max(weight, peak.Resuming(s.Basis.PlainBytes))
	}
	if c := req.Continue; c != nil && c.SessionID != "" && inBox {
		weight = max(weight, peak.Resuming(c.PlainBytes))
	}
	return min(weight, line)
}
