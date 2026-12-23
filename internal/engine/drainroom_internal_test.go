package engine

import (
	"context"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// heardTurns is what the engines of a [drainRig] said of their turns.
type heardTurns struct {
	mu     sync.Mutex
	starts []types.AgentTurnStarted
	ends   []types.AgentTurnCompleted
	lost   []types.ExecutorFailed
}

// hear is h's [drainRig.heard], telling onStart of each turn started first.
func (h *heardTurns) hear(onStart func()) func(context.Context, string, *events.Event) {
	return func(_ context.Context, _ string, ev *events.Event) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if start, ok := events.DataAs[*types.AgentTurnStarted](ev); ok {
			onStart()
			h.starts = append(h.starts, *start)
		}
		if end, ok := events.DataAs[*types.AgentTurnCompleted](ev); ok {
			h.ends = append(h.ends, *end)
		}
		if lost, ok := events.DataAs[*types.ExecutorFailed](ev); ok {
			h.lost = append(h.lost, *lost)
		}
	}
}

// told is what h heard so far.
func (h *heardTurns) told() (starts []types.AgentTurnStarted, ends []types.AgentTurnCompleted,
	lost []types.ExecutorFailed) {

	h.mu.Lock()
	defer h.mu.Unlock()
	return append(starts, h.starts...), append(ends, h.ends...), append(lost, h.lost...)
}

// A MESSAGE WHOSE LAUNCH A DRAIN ENDS IS THERE WHEN ITS ONLY NODE IS BACK. The
// company has one node, so no other takes the seat: the launch leaves its wait for
// room, the drain ends though no room came, and the message waits on the inbox. The
// node's next start runs it once. The turn let go is said to be tried again, and no
// run is told as lost.
//
// Mutations, each red: hand the launch no word of the drain; or settle the message of
// a turn a drain ended.
func TestAMessageWhoseLaunchADrainEndsIsThereWhenItsOnlyNodeIsBack(t *testing.T) {
	t.Parallel()
	peak, _ := executor.ResidentPeakOn(executor.ClaudeCodeName, sandbox.Direct)
	room := sandbox.BoxRoom{Memory: peak.Base(), CPU: firstRunCPU}
	r, turns := newDrainRig(t), &heardTurns{}
	r.room, r.entry = room, harnessProvider(t, chainMember{key: "default", agent: executor.ClaudeCodeName,
		model: "claude-golden", runIn: config.PlacementDirect})
	boots := func(onStart func()) *Engine {
		r.bridge = bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
			Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com"})
		_ = r.bridge.Handler()
		r.heard = turns.hear(onStart)
		return r.start(t)
	}
	waiting := func(e *Engine) int {
		return askStore(t, "the seat's waiting mail", func(ctx context.Context) (int, error) {
			mail, err := e.backends.Queue.Waiting(ctx, seatInbox(e, "swe"), seatInboxGroup(e, "swe"))
			return mail.Total(), err
		})
	}

	// THE RUN NEEDS MORE THAN ITS TURN WAS GIVEN: nothing as the turn asks for its
	// room, all the node has as it launches, which another run holds by then.
	var e *Engine
	e = boots(func() { e.boxMemory.Store(&boxMemory{room: room}) })
	e.boxMemory.Store(&boxMemory{})
	line := e.sandbox.Load().coordinator
	full, err := line.BoxBudget().Admit(t.Context(), room, nil, nil)
	if err != nil {
		t.Fatalf("the premise: another run has room: %v", err)
	}
	t.Cleanup(full.Release) // so that no failed case's stop waits on the launch
	if err := e.backends.Queue.Publish(t.Context(), seatInbox(e, "swe"), events.New(types.TaskAssigned{
		Description: "tidy the backlog", Schedule: "tidy"}, events.TraceContext{})); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the turn's launch to wait for room", func() bool { return line.RoomWaits().Launches == 1 })

	drained := make(chan struct{})
	go func() {
		defer close(drained)
		e.Drain(context.Background())
	}()
	eventually(t, "the drain to end with the node still full", func() bool {
		select {
		case <-drained:
			return true
		default:
			return false
		}
	})
	starts, ends, lost := turns.told()
	if len(starts) != 1 || len(ends) != 1 || !ends[0].WillRetry || len(lost) != 0 {
		t.Errorf("the drained node started turns %+v, ended %+v and lost runs %+v; want one turn, said to be tried "+
			"again, and none lost", starts, ends, lost)
	}
	if n := waiting(e); n != 1 {
		t.Errorf("%d messages wait on the drained seat's inbox, want the one it let go", n)
	}
	e.Stop(context.Background())
	if n := len(r.runner.Started()); n != 0 {
		t.Fatalf("the drained node started %d jobs, want none", n)
	}

	e = boots(func() {})
	eventually(t, "the node, back, to run the message and settle it", func() bool {
		return len(r.runner.Started()) == 1 && e.backends.Queue.InFlightCount() == 0 && waiting(e) == 0
	})
	if starts, _, _ = turns.told(); len(starts) != 2 {
		t.Errorf("the message started %d turns, want the one let go and the one that ran it", len(starts))
	}
}
