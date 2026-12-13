package livestate

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// ONE SEAT-STATE VOCABULARY, computed HERE, served on every `agents` row:
//	working — a turn is running (a parked turn's work is its run's), or an
//	          executor it launched is launching or running;
//	needs   — an executor it launched awaits a person (awaiting_clarification,
//	          or reseed: the box is gone, only the question survives);
//	stopped — the seat cannot take work; `stopped_reason` says why;
//	idle    — held somewhere, waiting for work.
//
// IN THAT ORDER: a running turn is working even while a pause or an older run's
// question waits. A FAILED LAST TURN IS NOT A STOP (`last_error`). Runs come from
// the DURABLE running-runs set ([ReconcileInterval]; sandbox.go), which nothing
// ages out, not the turn's stage: only it says whether a run stopped to ask.

// Activity is what a seat is doing, in the one vocabulary every surface reads.
//
// A NAMED STRING WITH Valid, the engine's enum idiom. The dashboard's copy is
// `SeatActivity` in `contract/wire.ts`, held to [Activities] by
// TestTheDashboardKnowsExactlyTheSeatStatesTheEngineSends.
type Activity string

const (
	// ActivityWorking — a turn is running on the seat, or an executor it
	// launched is launching or running.
	ActivityWorking Activity = "working"
	// ActivityNeeds — an executor the seat launched is waiting on a
	// person.
	ActivityNeeds Activity = "needs"
	// ActivityStopped — the seat cannot take work; [StoppedReason] says
	// why.
	ActivityStopped Activity = "stopped"
	// ActivityIdle — the seat is held and waiting for work.
	ActivityIdle Activity = "idle"
)

// Activities is the closed set, in precedence order.
var Activities = []Activity{ActivityWorking, ActivityNeeds, ActivityStopped, ActivityIdle}

// Valid reports whether a is an activity this build knows.
func (a Activity) Valid() bool { return slices.Contains(Activities, a) }

// StoppedReason is why a stopped seat cannot take work.
//
// The dashboard's copy is `StoppedReason` in `contract/wire.ts`, held to
// [StoppedReasons] by the same gate as [Activity].
type StoppedReason string

const (
	// StoppedPaused — a person paused the seat (coord.SeatPause). Its mail
	// waits on its inbox until somebody resumes it.
	StoppedPaused StoppedReason = "paused"
	// StoppedUnplaced — no node in the fleet holds the seat, so nothing
	// will run it however much mail it has. Read from the seat leases
	// (coord.ListLive of the seat class), never from which seats THIS node
	// runs: a seat a peer holds is placed.
	StoppedUnplaced StoppedReason = "unplaced"
	// StoppedBudget — a capped token window the seat is charged against,
	// its own or the company's, is refusing: the engine has parked the
	// seat until the window resets or the ceiling is raised.
	StoppedBudget StoppedReason = "budget"
	// StoppedProvider is a seat every model of whose chain is at its usage
	// limit, and the engine has parked the seat until the first is tried
	// again (`seat_provider_parked`). It lifts when a call through the
	// chain answers. A chain that merely FAILED (`llm_unavailable`) is not
	// a stop: nothing says the failure lasts, and the seat's failed turn is
	// its `last_error`.
	StoppedProvider StoppedReason = "provider"
)

// StoppedReasons is the closed set, in precedence order: when more than one
// holds, the first is the one stated. A PAUSE FIRST, because it is a person's
// decision and nothing else moves until they reverse it; then PLACEMENT,
// because a seat no node holds runs nothing whatever its budget; then the
// BUDGET park, which lifts on its own at the window's end; then the PROVIDER
// park, which lifts when a call through the seat's models answers.
var StoppedReasons = []StoppedReason{StoppedPaused, StoppedUnplaced, StoppedBudget, StoppedProvider}

// Valid reports whether r is a reason this build knows.
func (r StoppedReason) Valid() bool { return slices.Contains(StoppedReasons, r) }

// seatState is one seat's word and, when it is stopped, why.
type seatState struct {
	activity Activity
	reason   StoppedReason
}

// stoppedReason renders the reason for the wire: null unless the seat is
// stopped, ALWAYS present, because a merged overlay with the key omitted would
// leave a resumed seat wearing its old reason.
func (st seatState) stoppedReason() *StoppedReason {
	if st.activity != ActivityStopped {
		return nil
	}
	r := st.reason
	return &r
}

// stateOf computes one seat's state from everything the projection holds about
// it. `agent` may be nil: a seat the events never mentioned still has a
// placement, runs, a company budget and therefore a state.
//
// THE SEAT IS ITS AGENT ID, the key every input below is held under — the
// placement read, the runs (each names the id of the seat that launched it),
// the meters and the entry itself. A name read here would be one two seats may
// share, and each would wear the other's runs and the other's stop.
//
// Called under s.mu.
func (s *LiveState) stateOf(agentID string, agent *agentLive) seatState {
	if turnWorks(agent) {
		return seatState{activity: ActivityWorking}
	}
	running, waiting := s.runsOf(agentID)
	// A PARKED TURN IS NOT WORK OF ITS OWN: its run is, and the run's
	// record says whether that run is running, waiting on somebody or gone.
	// Reading the park as working would keep a seat busy for good over a
	// run whose loss no event reported — the turn is ended only by events,
	// and the record that stopped listing the run is the one thing that
	// noticed.
	switch {
	case running:
		return seatState{activity: ActivityWorking}
	case waiting:
		return seatState{activity: ActivityNeeds}
	}
	if reason, stopped := s.stopOf(agentID, agent); stopped {
		return seatState{activity: ActivityStopped, reason: reason}
	}
	return seatState{activity: ActivityIdle}
}

// turnWorks reports a turn the seat is working on now: any of its turns not
// parked on its run, whose work is the run's.
//
// A SEAT PARKED ON ITS MODELS' LIMIT IS NOT WORKING, even through the probe the
// engine runs when the park's alarm lifts it: until a call answers, the seat is
// waiting, and drawing each probe as work is the blink this state exists to
// stop. A person's pause still outranks it, as every stop's reason is ranked.
func turnWorks(agent *agentLive) bool {
	return len(workingTurns(agent)) > 0 && !limitParked(agent)
}

// workingTurns is the seat's turns not parked on a run.
func workingTurns(agent *agentLive) []*LiveTurn {
	if agent == nil {
		return nil
	}
	var out []*LiveTurn
	for _, held := range agent.turns {
		if held.turn.Stage != StageParked {
			out = append(out, held.turn)
		}
	}
	return out
}

func limitParked(agent *agentLive) bool {
	return agent != nil && agent.providerLimit != nil && agent.providerLimit.Parked
}

// stopOf is why the seat cannot take a turn: the first of [StoppedReasons] that
// holds, whatever the seat is doing now. The one ranking the seat's state and
// an item's flow both read (posture.go).
//
// Called under s.mu.
func (s *LiveState) stopOf(agentID string, agent *agentLive) (StoppedReason, bool) {
	switch {
	case agent != nil && agent.paused != nil:
		return StoppedPaused, true
	case s.unplaced(agentID):
		return StoppedUnplaced, true
	case agent != nil && agent.budget != nil && refusing(agent.budget.Windows, s.clock()),
		s.budget != nil && refusing(s.budget.Org.Windows, s.clock()):
		return StoppedBudget, true
	case limitParked(agent):
		return StoppedProvider, true
	}
	return "", false
}

// unplaced reports whether the last placement read LISTED the seat and found no
// node holding it. A seat the read did not list — before any read, or one the
// company no longer has — is not claimed either way: "no node holds it" is a
// fact about a seat the lease table was asked about.
func (s *LiveState) unplaced(agentID string) bool {
	held, listed := s.placement[agentID]
	return listed && !held
}

// runsOf reports whether the seat has an executor in flight and whether it has
// one waiting on a person, from the running-runs set — matched on the agent id
// the run carries, never its `role`, which is the name the seat had when the
// run started.
func (s *LiveState) runsOf(agentID string) (running, waiting bool) {
	if agentID == "" {
		return false, false
	}
	for _, held := range s.executors {
		if held.entry.AgentID != agentID {
			continue
		}
		switch held.entry.Status {
		// AN ANSWERED RUN IS ENGINE WORK: its reply is recorded and its
		// resume is being driven, so nobody is waited on.
		case ExecutorLaunching, ExecutorRunning, ExecutorAnswered:
			running = true
		case ExecutorAwaiting, ExecutorReseed:
			waiting = true
		}
	}
	return running, waiting
}

// refusing reports whether any window is refusing NOW.
//
// THE ENGINE'S OWN JUDGEMENT, bounded by the window it judged: a frame read
// `refusing` of the window it was in, and once that window's end has passed
// the park it described has lifted whether or not the next frame has arrived
// yet. Without the bound a day window refused at 23:50 would hold the seat
// stopped past midnight until the next report, which is the same instant the
// park itself released it.
func refusing(windows []WindowMeter, now time.Time) bool {
	for _, w := range windows {
		if w.State != types.BudgetRefusing {
			continue
		}
		//fleettime:local the screen's state; the engine's hold on the window's end decides
		if ends, err := time.Parse(time.RFC3339Nano, w.ResetsAt); err == nil && !now.Before(ends) {
			continue
		}
		return true
	}
	return false
}

// knownSeats is every seat the projection can state, by agent id: the company's
// agent seats as the last placement named them, every seat an event named, and
// every seat a run in flight belongs to.
//
// Called under s.mu.
func (s *LiveState) knownSeats() map[string]struct{} {
	out := make(map[string]struct{}, len(s.agents)+len(s.placement))
	for id := range s.placement {
		out[id] = struct{}{}
	}
	for id := range s.agents {
		out[id] = struct{}{}
	}
	for _, held := range s.executors {
		if held.entry.AgentID != "" {
			out[held.entry.AgentID] = struct{}{}
		}
	}
	return out
}

// states reads every known seat's state, so a change that can move many of them
// at once — a run, a placement, the company's budget — can say which it moved.
//
// Called under s.mu.
func (s *LiveState) states() map[string]seatState {
	seats := s.knownSeats()
	out := make(map[string]seatState, len(seats))
	for id := range seats {
		out[id] = s.stateOf(id, s.agents[id])
	}
	return out
}

// noteMoved marks every seat whose state differs from `before` as moved.
//
// ONLY A SEAT THE COMPANY HAS, or one the events already gave an entry: a run
// or a meter can name a seat the last placement read did not list — a seat a
// revision removed — and minting an entry for it would push a row the client
// appends as a new card. A seat of the company's that has no entry yet is given
// one, so its row is pushed rather than skipped.
//
// Called under s.mu.
func (s *LiveState) noteMoved(before map[string]seatState, change *Change) {
	for id, now := range s.states() {
		if was, ok := before[id]; ok && was == now {
			continue
		}
		if _, ours := s.placement[id]; !ours && s.agents[id] == nil {
			continue
		}
		s.ensureAgent(id)
		change.agentMoved(id)
	}
}

// SetPlacement lands a read of which of the company's agent seats some node in
// the fleet holds, keyed by AGENT ID (what a seat lease is named by,
// coord.SeatResource; two seats sharing a role name would read as one): every
// agent seat in the company, true where a node holds it. It replaces the
// previous read whole and reports the seats whose state it moved.
//
// A READ THAT FAILED IS NOT PASSED HERE. Until the first read lands no seat is
// claimed unplaced: a lease table nobody has read says nothing either way.
func (s *LiveState) SetPlacement(placed map[string]bool) Change {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.states()
	next := make(map[string]bool, len(placed))
	for id, held := range placed {
		if id != "" {
			next[id] = held
		}
	}
	s.placement = next
	var change Change
	s.noteMoved(before, &change)
	return change
}
