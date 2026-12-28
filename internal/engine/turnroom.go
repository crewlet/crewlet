package engine

import (
	"context"
	"errors"
	"math"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE ENGINE'S HALF OF A TURN'S ROOM (internal/sandbox's roomline.go): what the run of
// a turn about to start needs and where, which seats could start one, and what else the
// node's machine is doing.

// asideRoomLine is why a wake whose turn finds no room on the node waits, as its writer
// is told it, and asideQuotaLine one whose run's box finds none in its namespace's quota.
const (
	asideRoomLine  = "has no room on its machine to start yet; this runs as soon as there is some"
	asideQuotaLine = "has no room in the company's quota to start yet; this runs as soon as there is some"
)

// takeRoom is [Dispatcher.Room]: the room the run of evs' turn needs, held for it, or
// what evs wait aside under until there is some.
func (e *Engine) takeRoom(ctx context.Context, handle string, evs []*events.Event) (*sandbox.RoomClaim, besideAnswer) {
	rt := e.sandbox.Load()
	if rt == nil {
		return nil, besideAnswer{}
	}
	needs := e.turnNeeds(ctx, handle)
	claim, again, err := rt.coordinator.ClaimRoom(ctx, sandbox.RoomAsk{Handle: handle, Wakes: wakeIDsOf(evs),
		Needs: needs})
	switch {
	case errors.Is(err, sandbox.ErrNoRoom):
		at := besideAnswer{Key: sandbox.RoomKey, Rule: ruleRoom, Again: again}
		if needs.Pod {
			at.Rule = ruleQuota
		}
		return nil, at
	case err != nil:
		log.WarnContext(ctx, "turn_room_unasked", "seat", handle, "error", err.Error(),
			"detail", "the turn starts all the same, and its launch asks for its run's room")
	}
	return claim, besideAnswer{}
}

// leaveRoomLine is evs of handle's seat waiting for room no more: they are gone, or
// wait for something else.
func (e *Engine) leaveRoomLine(handle string, evs []*events.Event) {
	if rt := e.sandbox.Load(); rt != nil {
		rt.coordinator.LeaveRoomLine(handle, wakeIDsOf(evs))
	}
}

// turnNeeds is the room the run of a turn about to start on handle's seat needs, by
// what its last runs used, nothing for one that waits for none.
func (e *Engine) turnNeeds(ctx context.Context, handle string) sandbox.RunRoom {
	c := e.Company()
	if c == nil {
		return sandbox.RunRoom{}
	}
	return e.runNeeds(c, handle, e.lastRuns(ctx, c, handle))
}

// seatStart is [sandbox.CoordinatorOptions.SeatStart]: what a turn of handle's seat
// would need, its last runs taken as this node last read them, and whether something
// other than room keeps one from starting now: a pause, a hold, a limit waited out, or
// a seat this node is giving up.
func (e *Engine) seatStart(handle string) sandbox.SeatStart {
	seat, err := e.seatID(handle)
	paused, known := e.pauseOfHandle(handle)
	hold, holdKnown := e.companyHeld()
	return sandbox.SeatStart{
		Needs: e.runNeeds(e.Company(), handle, e.runsUsed.last(handle)),
		Held: err != nil || paused || !known || hold != nil || !holdKnown || !e.admits() || !e.startsTurns(handle) ||
			e.budgetParks.parking(seat) != nil || e.providerParks.parking(seat) != nil,
	}
}

// startsTurns reports whether this node starts turns on handle's seat now
// ([seat.Host.MayStart]): on one it is giving up it starts no more. An engine with no
// node has no host to ask.
func (e *Engine) startsTurns(handle string) bool {
	if e.node == nil {
		return true
	}
	_, may := e.node.Host().MayStart(handle)
	return may
}

// runNeeds is the room the next run of c's seat handle needs, its last runs having used
// used, on the member of its chain a launch would take now ([agentLauncher.member]) and
// in the cell that member's boxes are made in. At no session, since which one it goes on
// with is its launch's to say, and the runs before it held theirs. Nothing where no
// member runs here: the launch says why.
func (e *Engine) runNeeds(c *Company, handle string, used coord.BoxUse) sandbox.RunRoom {
	if c == nil || c.Org == nil || c.catalogue == nil {
		return sandbox.RunRoom{}
	}
	seat := c.Org.AgentSeatByHandle(handle)
	if seat == nil {
		return sandbox.RunRoom{}
	}
	members, err := executorRunners(c, seat, c.catalogue)
	if err != nil {
		return sandbox.RunRoom{}
	}
	member := members[0]
	for _, m := range members {
		if m.Provider.(*harness.Provider).SittingOut() == nil {
			member = m
			break
		}
	}
	cell := memberCell(c, c.catalogue, member.Key)
	if cell == sandbox.Kubernetes {
		return sandbox.RunRoom{Pod: true, Used: used}
	}
	run, ok := e.hostRun(c.Config, member.Provider.(*harness.Provider), cell)
	if !ok {
		return sandbox.RunRoom{}
	}
	return sandbox.RunRoom{Host: run.needs(run.peak.Base(), used)}
}

// tellRoom tells the node's box budget what a reading of its machine found
// ([sandbox.BoxBudget.Observe]). The memory the engine keeps for itself and has not
// taken is not free: its runs were never given it. Nor is what modules' programs take
// where no line was kept for them, which reads as the engine's own use.
func (e *Engine) tellRoom(r machine.Reading) {
	kept, rt := e.boxMemory.Load(), e.sandbox.Load()
	if kept == nil || rt == nil {
		return
	}
	crewlet := r.Crewlet
	if crewlet == nil {
		crewlet = &machine.Crewlet{}
	}
	free := sandbox.BoxRoom{Memory: math.MaxInt64, CPU: math.MaxInt64}
	if m := r.Memory; m != nil {
		free.Memory = m.Available
		if own := crewlet.Engine.Memory; own != nil {
			free.Memory -= max(0, kept.engine+e.unreserved(kept)-*own)
		}
	}
	if c := r.CPU; c != nil && c.Used != nil {
		free.CPU = int64((c.Cores - *c.Used) * 1000)
	}
	var used []sandbox.BoxUsed
	if crewlet.Runs != nil {
		used = make([]sandbox.BoxUsed, 0, len(crewlet.Boxes))
		for _, b := range crewlet.Boxes {
			uses := sandbox.BoxRoom{Memory: math.MaxInt64, CPU: math.MaxInt64}
			if b.Memory != nil {
				uses.Memory = *b.Memory
			}
			if b.Cores != nil {
				uses.CPU = int64(*b.Cores * 1000)
			}
			used = append(used, sandbox.BoxUsed{Box: b.ID, Turn: b.TurnID, Uses: uses})
		}
	}
	rt.coordinator.BoxBudget().Observe(free, used)
}
