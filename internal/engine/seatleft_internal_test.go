package engine

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	seatpkg "github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/workkey"
)

// silencedRuns is a run store that stops answering a read of a run once gone says so, and
// takes no park where refuses names why.
type silencedRuns struct {
	sandbox.PendingStore
	gone    *atomic.Bool
	refuses error
}

func (s *silencedRuns) Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error) {
	if s.gone.Load() {
		return sandbox.PendingRun{}, false, errors.New("the coordination store did not answer")
	}
	return s.PendingStore.Get(ctx, turnID)
}

func (s *silencedRuns) MarkSuspended(ctx context.Context, turnID string, sus sandbox.Suspension) (bool, error) {
	if s.refuses != nil {
		return false, s.refuses
	}
	return s.PendingStore.MarkSuspended(ctx, turnID, sus)
}

// seatGoesWith is the process log, on which a refused park sets gone: the engine says that a
// park is refused before it ends the run.
type seatGoesWith struct {
	*stopLineBuffer
	gone *atomic.Bool
}

func (w seatGoesWith) Write(p []byte) (int, error) {
	if strings.Contains(string(p), `"sandbox_suspension_`) {
		w.gone.Store(true)
	}
	return w.stopLineBuffer.Write(p)
}

// coordinatorOf is a coordinator of e's over pending, whose node has the seat while has says so.
func coordinatorOf(t *testing.T, e *Engine, pending sandbox.PendingStore, node string, epoch int64, has func() bool) *sandbox.Coordinator {
	t.Helper()
	c, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet: sandboxtest.Fleet(nil), Answers: testAnswers(), Audience: noAudience{}, Queue: e.backends.Queue,
		Pending: pending, Manager: e.Company().catalogue, Resume: &resumer{engine: e}, Node: node, Pushes: noPushes{},
		Lease: func(string) (sandbox.Fence, bool) {
			return sandbox.Fence{Owner: node + ":1", Epoch: epoch}, has()
		},
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(c.Stop)
	return c
}

// A NODE THAT LOST THE SEAT HANDS THE TURN ON where its park is refused: it says nothing in
// the conversation and gives no message up, and none counts as worked or as failed. The
// seat's next holder ends the run and works the messages, or tells the conversation, once.
// While the seat is still this node's, a store that doesn't answer changes nothing.
//
// Mutations, each red: take an unread run of a lost seat for this frame's to end, and the
// conversation is told twice; drop the error, and the messages count as worked; answer a
// park that a newer lease refused with none, and so do they.
func TestARefusedParkOfASeatThatMovedIsItsNextHolders(t *testing.T) {
	for name, tc := range map[string]struct {
		long    bool  // the turn is too long to park
		refuses error // what the store says to its park
		held    bool  // the seat is still this node's
	}{
		"too long":                            {long: true},
		"too long, and the seat still held":   {long: true, held: true},
		"a state no row takes":                {refuses: sandbox.ErrStateTooLarge},
		"a run that has a newer lease by now": {refuses: sandbox.ErrSeatNotHeld},
	} {
		t.Run(name, func(t *testing.T) {
			logs, gone := captureLogs(t), &atomic.Bool{}
			logging.Configure(slog.LevelInfo, logging.FormatJSON, seatGoesWith{logs, gone})
			e, _ := spendingEngine(t)
			inner := sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)
			store := &silencedRuns{PendingStore: inner, gone: gone, refuses: tc.refuses}
			rigRunsOn(t, e, store, modelPlayer(t, billingRun))
			e.useSandbox(store, coordinatorOf(t, e, store, "node-a", 3, func() bool { return tc.held || !gone.Load() }))
			e.Company().Config.Providers.LLM = map[string]config.LLMProvider{runnerKey: {RunIn: config.Placements[0]}}
			wake := wakeSaying(t, "short")
			if tc.long {
				wake = tooLongToPark(t)
			}
			ledger, skipped := ledgerstore.NewMemoryCompletions(), 0
			var turns []string
			d := &Dispatcher{Prompts: e.notifyPrompts, Completions: ledger, Ledgered: inbox.Ledgered,
				Observe: func(_ context.Context, ev *events.Event) {
					if _, ok := events.DataAs[*types.TurnTriggerSkipped](ev); ok {
						skipped++
					}
				},
				Conditions: func(string) inbox.Conditions {
					return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true, Held: false}
				},
				Turn: func(ctx context.Context, req Request) (turn.Result, error) {
					req.ConversationKey = chatlet.Source + ":room-1:msg-0"
					turns = append(turns, req.RunID)
					return e.runTurn(ctx, req)
				},
			}
			key := workkey.Derive([]string{wake.ID.String()})
			worked := func() bool { return len(ledger.Worked(t.Context(), "swe", []string{key})) == 1 }
			told := func() (n int) {
				for _, line := range logs.records(t) {
					if detail, _ := line["detail"].(string); line["msg"] == "conversation_notice_unsaid" &&
						strings.Contains(detail, tooLongNotice.what) {
						n++
					}
				}
				return n
			}

			got := d.Dispatch(t.Context(), "swe", []*events.Event{wake})
			if tc.held {
				if got.Outcome != queue.OutcomeAck || !worked() || told() != 1 || skipped != 1 {
					t.Fatalf("the delivery ended %+v, worked %v, told %d times, given up %d times; want it given up and told once",
						got, worked(), told(), skipped)
				}
				return
			}
			if got.Outcome != queue.OutcomeDefer || got.Cause != queue.DeferSeatMoved || worked() || told() != 0 || skipped != 0 {
				t.Fatalf("the delivery ended %+v, worked %v, told %d times, given up %d times; want it handed on and nothing said",
					got, worked(), told(), skipped)
			}

			// THE NEXT HOLDER, on a store that answers again.
			gone.Store(false)
			store.refuses = nil
			next := coordinatorOf(t, e, inner, "node-b", 7, func() bool { return true })
			if err := next.RecoverSeat(t.Context(), "swe", "node-b:1", 7, noSeatInbox, nil); err != nil {
				t.Fatalf("the next holder's recovery: %v", err)
			}
			if run, found, err := inner.Get(t.Context(), turns[0]); err != nil || found {
				t.Fatalf("the run the seat moved from is %s (found %v, %v), want it ended", run.Status, found, err)
			}
			e.useSandbox(inner, next)
			if got := d.Dispatch(t.Context(), "swe", []*events.Event{wake}); got.Outcome != queue.OutcomeAck || !worked() {
				t.Errorf("the next holder's delivery ended %+v, worked %v; want it settled", got, worked())
			}
			want := 0
			if tc.long {
				want = 1
			}
			if len(turns) != 2 || told() != want || skipped != want {
				t.Errorf("%d turns ran, the conversation was told %d times and %d messages were given up; want 2, %d and %d",
					len(turns), told(), skipped, want, want)
			}
		})
	}
}

// AND SO DOES A PARK WITH NOTHING TO WRITE: a turn that recorded no conversation, or whose
// state has no encoding. Neither is refused for good, or its messages would be given up.
//
// Mutation: answer either with no error, and its messages count as worked.
func TestAParkWithNothingToWriteIsHandedOnToo(t *testing.T) {
	t.Parallel()
	for name, suspends := range map[string]bool{"no conversation": false, "a state with no encoding": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := starting(t, refusingModels(t))
			gone := &atomic.Bool{}
			store := &silencedRuns{PendingStore: sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime), gone: gone}
			rigRunsOn(t, e, store, nil)
			e.useSandbox(store, coordinatorOf(t, e, store, "node-a", 3, func() bool { return !gone.Load() }))
			opened, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-code", AgentHandle: "swe", Role: "SWE"},
				sandbox.Fence{Owner: "node-a:1", Epoch: 3})
			if err != nil {
				t.Fatalf("BeginLaunch: %v", err)
			}
			company := e.Company()
			clock := fleettime.New(nil, nil)
			r, err := company.RunnerFor(t.Context(), "swe", nil, RunnerInput{Fleet: clock,
				Reply: turn.NoReply(), Launcher: launcherStub{job: opened.LaunchID}, Sessions: e.sessions,
				Turn: runner.Turn{RunID: "run-code", Context: &turnctx.Turn{RunID: "run-code",
					Seat: company.Org.AgentSeatByHandle("swe"), Org: company.Org}},
			})
			if err != nil {
				t.Fatalf("RunnerFor: %v", err)
			}
			tel := turnTelemetry{handle: "swe", written: &turnctx.Written{}}
			if suspends {
				res, err := turn.Run(t.Context(), r, company.TurnSettings(fleettime.Deadline{}, clock),
					turn.Input{RunID: "run-code", Reply: turn.NoReply()})
				if err != nil || !res.Suspended {
					t.Fatalf("turn.Run = %+v, %v; the turn did not park", res, err)
				}
				// A YEAR PAST 9999 has no JSON.
				tel.deadline = clock.DeadlineIn(time.Hour)
				for range 40 {
					tel.deadline = tel.deadline.Plus(200 * 365 * 24 * time.Hour)
				}
			}
			gone.Store(true)
			resumable, err := e.persistSuspension(t.Context(), r, "run-code", tel, segmentCharge{})
			if resumable || !errors.Is(err, seatpkg.ErrSeatMoved) || errors.Is(err, turn.ErrPermanent) {
				t.Errorf("persistSuspension = %v, %v; want the turn handed on", resumable, err)
			}
		})
	}
}
