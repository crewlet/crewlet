package livestate

import (
	"cmp"
	"slices"

	"github.com/crewlet/crewlet/internal/events/types"
)

// The turns a seat is on, and the last one it ended.
//
// A LIVE CALL IS NOT A TURN: it is cleared when its phase completes, so a seat
// between phases or waiting on a detached executor would show nothing, and a
// parked turn's suspension publishes a completion that read as the turn's end.
// A turn is held on its own, from `agent_turn_started` to the event that ends
// it, and its stage says where in it the seat is.

// SEVERAL AT ONCE: a seat runs up to its sandbox.max_concurrent_runs turns, at
// most one per conversation, so a turn is held by its id beside the others and
// no event of one turn is read against another's. An event of a turn the seat
// does not hold opens it, however old, unless its end was seen.
//
// ORDERING is the package doc's: a turn's events apply as they arrive, and an
// ENDED turn is remembered by id, so a straggler cannot put it back on the
// seat until the turn's own start reopens it (a parked turn's resumed segment).

// heldTurn is a turn the seat is on.
type heldTurn struct {
	turn *LiveTurn
	// live is whether a live event moved the turn since the last feed gap:
	// a seed leaves such a turn as the stream left it.
	live bool
	// epoch is the seat lease epoch the turn's newest step named, zero until
	// one names any: a spawn under a newer epoch takes the turn as the
	// previous holder's. See [agentLive.superseded].
	epoch int64
	// resumed is whether a resumed segment's start was seen: the launch it
	// resumed from is settled, so until the set holds a new launch of the
	// turn, the turn is on none ([LiveState.endLostRun]).
	resumed bool
}

// turnList is the seat's turns for a reader, oldest first by start, `[]` for
// none: copies, so the list handed out cannot change under it.
func (a *agentLive) turnList() []LiveTurn {
	out := make([]LiveTurn, 0, len(a.turns))
	for _, held := range a.turns {
		out = append(out, *held.turn.clone())
	}
	slices.SortFunc(out, func(x, y LiveTurn) int {
		return cmp.Or(newStamp(x.StartedAt).chronological(newStamp(y.StartedAt)),
			cmp.Compare(x.TurnID, y.TurnID))
	})
	return out
}

// touchTurn records that a step of turn `turnID` happened on this seat, at
// `stage`.
//
// It opens the turn when the seat does not hold it — the start may have been
// missed or overtaken — beside any other turn the seat is on.
func (s *LiveState) touchTurn(agent *agentLive, env Envelope, payload map[string]any, stage Stage) {
	s.markTurn(agent, env, payload, stage, true)
}

// noteTurn records an event that names turn `turnID` without being one of its
// own steps — see [phaseStage] — and so MOVES NO STAGE: it opens the turn at
// `stage` on a seat that does not hold it, as [LiveState.touchTurn] does, and leaves
// the stage of a turn the seat holds, and the instant that stage was set,
// where the turn's own steps put them. What it still states is what every
// event of the turn states: the node that published it, the item the turn is
// on, and a failure.
func (s *LiveState) noteTurn(agent *agentLive, env Envelope, payload map[string]any, stage Stage) {
	s.markTurn(agent, env, payload, stage, false)
}

// phaseStage is the stage a phase record puts its turn in, and whether it
// MOVES the stage of a turn the seat already holds. ONLY THE TURN'S OWN PHASES MOVE IT: onboarding, execute and review. A NESTED
// record (`host_phase` set) is a delegated worker or the round-cap judge,
// running while its calling phase waits; that phase's events stage the turn.
//
// EVERY WORKER RUNS WHILE ITS TURN IS PARKED (`delegate` is the executor's
// alone, called after the turn parked). Read as a phase, a worker's record
// un-parked the turn, and the next spawn took it off the seat (the spawn arm of
// [LiveState.applyTurnEvent] spares a parked turn alone). Such a record still
// OPENS the turn on a seat holding none: parked under the executor's run, in a
// phase under any other host.
func phaseStage(payload map[string]any) (stage Stage, moves bool) {
	host := str(payload, "host_phase")
	switch {
	case host == string(types.PhaseExecute):
		return StageParked, false
	case host != "":
		return StagePhase, false
	}
	return StagePhase, true
}

// ownFailure reports whether an event is a failure of its turn's own work. A nested record's
// failure (`host_phase` set: a worker, or a round-cap judge) is that record's alone: the phase
// that called it reads it as an answer, so it fails neither the turn nor the seat.
func ownFailure(env Envelope, payload map[string]any) bool {
	return env.Failed && str(payload, "host_phase") == ""
}

// superseded reports whether an event is a turn's step stamped with a seat
// lease epoch below the newest the seat has shown: a SUPERSEDED HOLDER's
// straggler, published before the seat changed hands and arriving after its
// next tenure began. Applied, it would draw the turn back on the old node,
// replace the new holder's call, or end the turn while it runs. The epoch
// rises with every tenure, a holder's return included (A, B, then A again), so
// the key is exact. A step naming no epoch and a nested record (a worker's,
// published by the node driving the run's box, see [phaseStage]) pass.
func (a *agentLive) superseded(eventType string, payload map[string]any) bool {
	if a == nil || !tenureStep(eventType, payload) {
		return false
	}
	epoch := epochOf(payload)
	return epoch > 0 && epoch < a.epoch
}

// noteEpoch raises the seat's newest epoch to an accepted step's or spawn's.
func (a *agentLive) noteEpoch(eventType string, payload map[string]any) {
	if eventType != "agent_spawned" && !tenureStep(eventType, payload) {
		return
	}
	if epoch := epochOf(payload); epoch > a.epoch {
		a.epoch = epoch
	}
}

// tenureStep reports whether an event is a turn's own step, published by the
// node holding the seat under the epoch it names.
func tenureStep(eventType string, payload map[string]any) bool {
	switch eventType {
	case "agent_turn_started", "agent_turn_progress", "agent_phase_started",
		"agent_phase_completed", "agent_turn_completed":
		return str(payload, "host_phase") == ""
	}
	return false
}

// epochOf is an event's seat lease epoch ([types.AgentTurnStarted.SeatEpoch]),
// zero for none.
func epochOf(payload map[string]any) int64 {
	switch v := payload["seat_epoch"].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}

// markTurn is [LiveState.touchTurn] and [LiveState.noteTurn]: `moves` says
// whether the event moves the turn's stage.
func (s *LiveState) markTurn(agent *agentLive, env Envelope, payload map[string]any, stage Stage, moves bool) {
	turnID := str(payload, "turn_id")
	if turnID == "" {
		return
	}
	if s.endedTurns.has(turnID) {
		return
	}
	held := agent.turns[turnID]
	if held == nil {
		// OPENED BY ANY EVENT OF IT: the seat's other turns say nothing
		// about this one, which may be a second turn running beside them.
		held = &heldTurn{turn: &LiveTurn{TurnID: turnID, StartedAt: env.Timestamp, Stage: stage}}
		if agent.turns == nil {
			agent.turns = map[string]*heldTurn{}
		}
		agent.turns[turnID] = held
	}
	held.live = true
	cur := held.turn
	if moves {
		cur.Stage = stage
	}
	if node := str(payload, "node"); node != "" {
		cur.Node = node
	}
	if epoch := epochOf(payload); epoch > held.epoch && tenureStep(env.Type, payload) {
		held.epoch = epoch
	}
	if item := workItemOf(payload); item != nil {
		cur.WorkItem = item
	}
	if basis := str(payload, "work_item_basis"); basis != "" {
		cur.WorkItemBasis = types.WorkItemBasis(basis)
	}
	// THE START STATES WHEN THE TURN BEGAN, and it wins over the guess the
	// first event seen made — unless it is a RESUMED segment's, whose own
	// start is the segment's, while the turn began when it first did.
	if env.Type == "agent_turn_started" && !flag(payload, "resumed") {
		if started := str(payload, "started_at"); started != "" {
			cur.StartedAt = started
		}
	}
	if ownFailure(env, payload) {
		cur.failed = true
	}
}

// endTurnRecord ends turn `turnID` on this seat: it records the seat's last
// turn and, when the seat holds that turn, takes it off.
//
// `failed` is whether the ending event itself was a failure; any earlier
// failure of the same turn is already on the held turn. `stopped` is whether a
// person ended it, which is the outcome whatever else went wrong in it: the
// turn ended because somebody meant it to, and a stop is never a failure.
func (s *LiveState) endTurnRecord(agent *agentLive, env Envelope, turnID string, failed, stopped bool) {
	if turnID == "" {
		return
	}
	s.endedTurns.put(turnID)
	if held := agent.turns[turnID]; held != nil {
		failed = failed || held.turn.failed
		delete(agent.turns, turnID)
	}
	outcome := OutcomeCompleted
	switch {
	case stopped:
		outcome = OutcomeStopped
	case failed:
		outcome = OutcomeFailed
	}
	agent.lastTurn = &LastTurn{TurnID: turnID, EndedAt: env.Timestamp, Outcome: outcome}
	agent.lastTurnLive = true
}

// extendLastTurn moves the last turn's end to a later event OF THAT TURN — the
// reflection pass publishes after the completion, and the turn list's `ended_at`
// is the newest event of the turn, so the two agree.
func (s *LiveState) extendLastTurn(agent *agentLive, env Envelope, turnID string) {
	last := agent.lastTurn
	if last == nil || turnID == "" || last.TurnID != turnID {
		return
	}
	dup := *last
	dup.EndedAt = env.Timestamp
	agent.lastTurn = &dup
	agent.lastTurnLive = true
}

// applyTurnStarted is `agent_turn_started`: the turn is announced before its
// prefetch, so the seat is working from here rather than from its first phase.
func (s *LiveState) applyTurnStarted(agent *agentLive, env Envelope, payload map[string]any) bool {
	turnID := str(payload, "turn_id")
	if turnID == "" {
		return false
	}
	// THE TURN'S OWN START reopens it, the one event that may: a parked
	// turn's resumed segment, on whichever node holds the seat now.
	s.endedTurns.remove(turnID)
	before := agent.overlay()
	s.touchTurn(agent, env, payload, StageContext)
	if held := agent.turns[turnID]; held != nil && flag(payload, "resumed") {
		held.resumed = true
	}
	// THE SEAT IS WORKING FROM ITS TURN'S START, not from its first phase:
	// the prefetch before it is work, and a seat that looked idle through
	// it looked idle with a wake in hand.
	agent.working()
	return !sameTurnOverlay(before, agent.overlay())
}

// endLostRun is an executor that was LOST — `executor_failed`. The turn that
// launched it was parked waiting for it, and the run's loss settles that turn
// like any other lost turn: nothing resumes it, so a turn left on the seat
// would read as parked for good.
//
// ONLY A PARKED TURN ENDS HERE. A run fails while still launching too, when the
// turn that launched it is still running and goes on to complete on its own —
// so a turn in any other stage only learns that it carried a failure.
//
// AND ONLY FROM THE LAUNCH THE TURN IS ON, which `end` says by the run the set
// held ([LiveState.applySandbox]): the package doc's LAUNCHES.
func (s *LiveState) endLostRun(env Envelope, payload map[string]any, end runEnd) bool {
	id := str(payload, "agent_id")
	turnID := str(payload, "turn_id")
	if id == "" || turnID == "" {
		return false
	}
	agent := s.agents[id]
	if agent == nil {
		return false
	}
	held := agent.turns[turnID]
	switch {
	case held == nil, end == endLeft, end == endUnheld && held.resumed:
		return false
	case held.turn.Stage == StageParked:
		s.endTurnRecord(agent, env, turnID, true, false)
		return true
	}
	held.turn.failed = true
	return false
}

// sameTurnOverlay reports whether two overlays agree on everything a turn event
// can move.
func sameTurnOverlay(a, b Overlay) bool {
	return slices.EqualFunc(a.Turns, b.Turns, turnEqual) && lastEqual(a.LastTurn, b.LastTurn)
}

func turnEqual(a, b LiveTurn) bool {
	switch {
	case (a.WorkItem == nil) != (b.WorkItem == nil):
		return false
	case a.WorkItem != nil && *a.WorkItem != *b.WorkItem:
		return false
	}
	return a.TurnID == b.TurnID && a.WorkItemBasis == b.WorkItemBasis &&
		a.StartedAt == b.StartedAt && a.Stage == b.Stage && a.Node == b.Node
}

func lastEqual(a, b *LastTurn) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// clone copies a turn for a reader, so the one handed out cannot change under
// it.
func (t *LiveTurn) clone() *LiveTurn {
	if t == nil {
		return nil
	}
	dup := *t
	dup.WorkItem = cloneItem(t.WorkItem)
	return &dup
}

func (l *LastTurn) clone() *LastTurn {
	if l == nil {
		return nil
	}
	dup := *l
	return &dup
}
