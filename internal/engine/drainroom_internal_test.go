package engine

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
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
	r.doc = fmt.Sprintf(sandboxCompanyDoc, "")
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

// A TURN WHOSE MESSAGES CANNOT GO BACK WAITS FOR ITS ROOM THROUGH A DRAIN, on the path
// each such turn takes: a meet's, which runs with no delivery of its own, and one that
// resumed and launches its next run. A message's turn that began to wait after it, on
// the same node, is ended by the drain: once it is, the other had its chance to be.
//
// Mutations, each red: tell the launcher of either that its messages go back, or the
// launcher of a message's turn that they do not.
func TestATurnWhoseMessagesCannotGoBackWaitsForRoomThroughADrain(t *testing.T) {
	t.Parallel()
	for name, resumed := range map[string]bool{"a meet's turn": false, "a resumed turn": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			model := &reviewWatch{sendBack: 1}
			e, _ := indicatingWith(t, notify.StatusAlways, model)
			steerable(t, e)
			e.executorLog = &executorLogSpy{}
			e.Company().Config.TurnEngine.MaxIterations = 2
			peak, _ := executor.ResidentPeakOn(executor.ClaudeCodeName, sandbox.Direct)
			room := sandbox.BoxRoom{Memory: peak.Base(), CPU: firstRunCPU}
			e.boxMemory.Store(&boxMemory{room: room})
			rig := rigRuns(t, e, modelPlayer(t, model.run))
			line := e.sandbox.Load().coordinator
			if resumed {
				parkOnARun(t, e, rig, "run-1")
			}
			before := len(rig.started())
			// ANOTHER RUN HAS THE ROOM, or takes it as the parked turn's job gives it up.
			queued, other := make(chan struct{}), make(chan *sandbox.BoxAdmission, 1)
			go func() {
				a, _ := line.BoxBudget().Admit(t.Context(), room, nil, func() { close(queued) })
				other <- a
			}()
			var held *sandbox.BoxAdmission
			if resumed {
				<-queued
			} else {
				held = <-other
			}

			waits := make(chan error, 1)
			go func() {
				defer close(waits)
				if resumed {
					waits <- rig.collect(t, "run-1")
					return
				}
				_, err := e.runTurn(t.Context(), Request{Handle: "swe", RunID: "run-1", WorkKey: "wk-1",
					WorkSince: time.Now().UTC(), Events: []*events.Event{chatTrigger("D0ANA")}})
				waits <- err
			}()
			eventually(t, "the turn's launch to wait for room", func() bool { return line.RoomWaits().Launches == 1 })
			if held == nil {
				held = <-other
			}
			ends := make(chan queue.Result, 1)
			go func() {
				d := &Dispatcher{Ledgered: inbox.Ledgered, Turn: e.runTurn}
				ends <- d.Dispatch(t.Context(), "swe", []*events.Event{chatTrigger("D0BOB")})
			}()
			eventually(t, "a message's turn to wait behind it", func() bool { return line.RoomWaits().Launches == 2 })

			e.shuttingDown.Store(true)
			var got queue.Result
			eventually(t, "the drain to end the message's turn", func() bool {
				select {
				case got = <-ends:
					return true
				default:
					return false
				}
			})
			if got.Outcome != queue.OutcomeDefer || got.Cause != queue.DeferDraining {
				t.Errorf("the message's turn was answered %s (%q), want it deferred by the drain", got.Outcome, got.Cause)
			}
			if n := line.RoomWaits().Launches; n != 1 {
				t.Errorf("%d launches wait once the drain ended the message's, want the one whose turn it would lose", n)
			}
			held.Release()
			if err := <-waits; err != nil || len(rig.started()) != before+1 {
				t.Errorf("given its room the launch ended %v with %d jobs started, want one more than %d",
					err, len(rig.started()), before)
			}
		})
	}
}
