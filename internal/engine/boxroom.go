package engine

import (
	"cmp"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// firstRunCPU is what a run is taken to use of the processors, in thousandths of a
// core, where none of its agent's last runs says: half of one, what the
// documentation asks for an agent's first box on Kubernetes. A harness waits on its
// model for most of a run, and what it builds and tests is known from its agent's
// first run on.
const firstRunCPU = 500

// hostRun is what a run in a box on this node's machine is judged by.
type hostRun struct {
	// peak is its harness's measured memory, with what the cell holds for a job
	// beside it ([executor.ResidentPeakOn]).
	peak executor.ResidentPeak
	// room is what the node has for all its boxes, and most the most memory this
	// one may have: all of the room's, or its container's own limit.
	room sandbox.BoxRoom
	most int64
}

// hostRun is what a run on member in cell is judged by; false for a box that is not
// on this node's machine, and on a node that keeps no room for any.
func (e *Engine) hostRun(company *config.Company, member *harness.Provider,
	cell sandbox.Placement) (hostRun, bool) {

	kept := e.boxMemory.Load()
	if kept == nil || kept.room.Memory == 0 || member == nil || !config.OnHost(config.Placement(cell)) {
		return hostRun{}, false
	}
	peak, ok := executor.ResidentPeakOn(member.Harness(), cell)
	run := company.HostRun(member.Harness(), config.Placement(cell))
	return hostRun{peak: peak, room: kept.room, most: run.Holds(kept.room.Memory)}, ok
}

// needs is the room a run is given that its harness's figures have holding memory bytes
// at most, its agent's last runs having used used.
//
// HELD TO ALL IT MAY HAVE: a run that needs more, or one past a room a later
// revision outgrew ([Engine.boxesWanted]), runs alone rather than never.
func (r hostRun) needs(memory int64, used coord.BoxUse) sandbox.BoxRoom {
	needs := sandbox.BoxRoom{Memory: min(max(memory, used.MemoryMiB<<20), r.most),
		CPU: cmp.Or(used.CPUAverageMillicores, firstRunCPU)}
	return needs.Within(r.room)
}

// tooHeavy is req less each session it offers whose run, counted, would hold
// more memory than it may ever have here ([hostRun.most]): no release would
// admit it, or its container would end it, so it is not continued
// ([executorkeep.LossNodeMemory]) and its run starts a session of its own, as
// the budget's floor drops one ([agentLauncher.continuedFloor]). A session
// nobody counted is never dropped for it ([agentLauncher.needs]).
func (l *agentLauncher) tooHeavy(ctx context.Context, req runner.AgentRunRequest, company *config.Company,
	member *harness.Provider, cell sandbox.Placement, inBox bool) runner.AgentRunRequest {

	run, ok := l.engine.hostRun(company, member, cell)
	if !ok {
		return req
	}
	heavy := func(plain int64) string {
		if plain <= 0 || run.peak.Resuming(plain) <= run.most {
			return ""
		}
		may := fmt.Sprintf("the node has %d MiB for all its boxes' runs", run.most>>20)
		if run.most < run.room.Memory {
			may = fmt.Sprintf("its container may have %d MiB", run.most>>20)
		}
		return fmt.Sprintf("the session is %d MiB of text, which %s resumes at about %d MiB of memory, and %s",
			plain>>20, member.Harness(), run.peak.Resuming(plain)>>20, may)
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

// needs is the room req's run is admitted for on this node
// ([sandbox.LaunchRequest.BoxRoom]), nothing for one that is not on its machine.
//
// ITS MEMORY is the most it may need: what its agent's last runs held at most, with
// everything they started, or its harness's peak at the largest session the launch
// still offers where that is more, since a conversation grown longer holds more than
// it did. A session nobody counted is taken at the largest its harness resumes. ITS
// PROCESSORS are what those runs used on average ([sandbox.BoxRoom]).
func (l *agentLauncher) needs(ctx context.Context, req runner.AgentRunRequest, company *Company,
	member *harness.Provider, cell sandbox.Placement, inBox bool) sandbox.BoxRoom {

	run, ok := l.engine.hostRun(company.Config, member, cell)
	if !ok {
		return sandbox.BoxRoom{}
	}
	memory := run.peak.Base()
	if s := req.Session; s != nil {
		memory = max(memory, run.peak.Resuming(s.Basis.PlainBytes))
	}
	if c := req.Continue; c != nil && c.SessionID != "" && inBox {
		memory = max(memory, run.peak.Resuming(c.PlainBytes))
	}
	return run.needs(memory, l.engine.lastRuns(ctx, company, l.seat.Handle()))
}

// runsUsed is what each seat's last runs used, by handle, as this node last read it
// ([Engine.lastRuns]).
type runsUsed struct {
	mu   sync.Mutex
	read map[string]coord.BoxUse
}

func (r *runsUsed) last(handle string) coord.BoxUse {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.read[handle]
}

func (r *runsUsed) keep(handle string, used coord.BoxUse) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.read == nil {
		r.read = map[string]coord.BoxUse{}
	}
	r.read[handle] = used
}

// lastRuns is what the last runs of company's seat handle used, as far as it speaks
// for its next ([sandbox.SeatUse]). A STORE THAT DOES NOT ANSWER is answered for by
// what this node read of them last: the launch goes on, on its harness's own figures
// where it read nothing.
func (e *Engine) lastRuns(ctx context.Context, company *Company, handle string) coord.BoxUse {
	uses := e.kubeUses()
	if uses == nil || company.Org == nil {
		return coord.BoxUse{}
	}
	seat, is := company.Org.AgentIDFor(company.Org.AgentSeatByHandle(handle))
	if !is {
		return coord.BoxUse{}
	}
	kept, _, err := uses.SeatBoxUse(ctx, seat)
	if err != nil {
		log.WarnContext(ctx, "run_use_unread", "agent", handle, "error", err.Error(),
			"detail", "the run is given room by what this node last read of its agent's runs, or by what "+
				"its harness takes")
		return e.runsUsed.last(handle)
	}
	used, _ := sandbox.SeatUse(kept.Boxes, time.Now())
	e.runsUsed.keep(handle, used)
	return used
}
