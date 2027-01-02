package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	seatpkg "github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/workkey"
)

// storeSays is how a store answers: no read of a run while silent, the run as stands where
// that is set, and no park where refuses names why.
type storeSays struct {
	silent  bool
	stands  *sandbox.PendingRun
	refuses error
	unheard bool // it takes the park it refuses, its answer alone lost
}

// silencedRuns is a run store that answers as says has it. Swapped whole, since a retry of the
// coordinator's reads it beside the test.
type silencedRuns struct {
	sandbox.PendingStore
	says atomic.Pointer[storeSays]
}

func silenced(inner sandbox.PendingStore) *silencedRuns {
	s := &silencedRuns{PendingStore: inner}
	s.says.Store(&storeSays{})
	return s
}

func (s *silencedRuns) Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error) {
	switch says := s.says.Load(); {
	case says.silent:
		return sandbox.PendingRun{}, false, errors.New("the coordination store did not answer")
	case says.stands != nil:
		return *says.stands, true, nil
	}
	return s.PendingStore.Get(ctx, turnID)
}

func (s *silencedRuns) MarkSuspended(ctx context.Context, turnID string, sus sandbox.Suspension) (bool, error) {
	if says := s.says.Load(); says.refuses != nil {
		if says.unheard {
			if landed, err := s.PendingStore.MarkSuspended(ctx, turnID, sus); err != nil || !landed {
				return landed, err
			}
		}
		return false, says.refuses
	}
	return s.PendingStore.MarkSuspended(ctx, turnID, sus)
}

// parkingQueue runs parks, once, as a turn announces that it parks, which it does before the
// park is written.
type parkingQueue struct {
	queue.EventQueue
	parks func(turnID string)
}

func (q *parkingQueue) Publish(ctx context.Context, topic string, ev *events.Event) error {
	err := q.EventQueue.Publish(ctx, topic, ev)
	if done, ok := events.DataAs[*types.AgentTurnCompleted](ev); ok && done.Suspended && q.parks != nil {
		parks := q.parks
		q.parks = nil
		parks(done.TurnID)
	}
	return err
}

// seatClaim is what a node may say of its seat: the epoch of the lease it has, 0 for none, and
// whether it can still prove it.
type seatClaim struct {
	epoch  int64
	proven bool
}

// seatStands is a claim that moves while a coordinator's retry may be reading it.
type seatStands struct{ atomic.Pointer[seatClaim] }

func claimed(at seatClaim) *seatStands {
	s := &seatStands{}
	s.Store(&at)
	return s
}

// coordinatorOf is a coordinator of e's over pending, on a node whose seat stands as at says.
func coordinatorOf(t *testing.T, e *Engine, pending sandbox.PendingStore, node string, at *seatStands,
	with ...func(*sandbox.CoordinatorOptions)) *sandbox.Coordinator {
	t.Helper()
	opts := sandbox.CoordinatorOptions{
		Fleet: sandboxtest.Fleet(nil), Answers: testAnswers(), Audience: noAudience{}, Queue: e.backends.Queue,
		Pending: pending, Manager: e.Company().catalogue, Resume: &resumer{engine: e}, Node: node, Pushes: noPushes{},
		Lease: func(string) (sandbox.Fence, bool) {
			epoch := at.Load().epoch
			return sandbox.Fence{Owner: node + ":1", Epoch: epoch}, epoch != 0
		},
		Provable: func(string) bool { return at.Load().proven },
	}
	for _, set := range with {
		set(&opts)
	}
	c, err := sandbox.NewCoordinator(opts)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(c.Stop)
	return c
}

// seatMoves plays one message of swe's on node-a, whose seat moves to node-b as its turn parks.
type seatMoves struct {
	e       *Engine
	store   *silencedRuns
	inner   sandbox.PendingStore
	a       *seatStands
	next    *sandbox.Coordinator
	d       *Dispatcher
	wake    *events.Event
	logs    *stopLineBuffer
	ledger  *ledgerstore.MemoryCompletions
	turns   []string
	broke   error
	skipped int
}

func newSeatMoves(t *testing.T, wake *events.Event, parks func(m *seatMoves, turnID string)) *seatMoves {
	t.Helper()
	m := &seatMoves{logs: captureLogs(t), wake: wake, a: claimed(seatClaim{3, true}), ledger: ledgerstore.NewMemoryCompletions()}
	m.e, _ = spendingEngine(t)
	m.e.backends.Queue = &parkingQueue{m.e.backends.Queue, func(turnID string) { parks(m, turnID) }}
	m.inner = sandbox.NewCoordStore(m.e.backends.Fleet, m.e.FleetTime)
	m.store = silenced(m.inner)
	rigRunsOn(t, m.e, m.store, modelPlayer(t, billingRun))
	m.e.useSandbox(m.store, coordinatorOf(t, m.e, m.store, "node-a", m.a))
	m.next = coordinatorOf(t, m.e, m.inner, "node-b", claimed(seatClaim{7, true}))
	m.e.Company().Config.Providers.LLM = map[string]config.LLMProvider{runnerKey: {RunIn: config.Placements[0]}}
	m.d = &Dispatcher{Prompts: m.e.notifyPrompts, Completions: m.ledger, Ledgered: inbox.Ledgered,
		Observe: func(_ context.Context, ev *events.Event) {
			if _, ok := events.DataAs[*types.TurnTriggerSkipped](ev); ok {
				m.skipped++
			}
		},
		Conditions: func(string) inbox.Conditions {
			return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true, Held: false}
		},
		Turn: func(ctx context.Context, req Request) (res turn.Result, err error) {
			req.ConversationKey = chatlet.Source + ":room-1:msg-0"
			m.turns = append(m.turns, req.RunID)
			res, m.broke = m.e.runTurn(ctx, req)
			return res, m.broke
		},
	}
	return m
}

func (m *seatMoves) dispatch(t *testing.T) queue.Result {
	return m.d.Dispatch(t.Context(), "swe", []*events.Event{m.wake})
}

// recovers has node-b take the seat, which ends the run it finds launching.
func (m *seatMoves) recovers(t *testing.T, turnID string) {
	t.Helper()
	if err := m.next.RecoverSeat(t.Context(), "swe", "node-b:1", 7, noSeatInbox, nil); err != nil {
		t.Errorf("the next holder's recovery: %v", err)
	}
	if run, found, err := m.inner.Get(t.Context(), turnID); err != nil || found {
		t.Errorf("the run the seat moved from is %q (found %v, %v), want it ended and gone", run.Status, found, err)
	}
}

// is what became of the message: worked, told of in its conversation, given up.
func (m *seatMoves) is(t *testing.T) (worked bool, told, skipped int) {
	t.Helper()
	for _, line := range m.logs.records(t) {
		if detail, _ := line["detail"].(string); line["msg"] == "conversation_notice_unsaid" &&
			strings.Contains(detail, tooLongNotice.what) {
			told++
		}
	}
	key := workkey.Derive([]string{m.wake.ID.String()})
	return len(m.ledger.Worked(t.Context(), "swe", []string{key})) == 1, told, m.skipped
}

// A NODE THAT LOST THE SEAT HANDS THE TURN ON where its park is refused: it says nothing in
// the conversation and gives no message up, and none counts as worked or as failed. The
// seat's next holder ends the run, before that park or after it, and works the messages, or
// tells the conversation, once. While the seat is this node's nothing changes.
//
// Mutations, each red: take an unread run of a lost seat for this frame's to end; take a run
// that is gone for one this node ended, or without asking which lease launched it, or whether
// this node can prove its own; answer a park that a newer lease refused with no error.
func TestARefusedParkOfASeatThatMovedIsItsNextHolders(t *testing.T) {
	lost := &seatClaim{}
	for name, tc := range map[string]struct {
		long    bool       // the turn is too long to park
		silent  bool       // no read of the run is answered as it parks
		refuses error      // what the store says to its park
		early   bool       // the next holder has ended the run by then
		a       *seatClaim // how the seat stands on the parking node by then
		settled bool       // the message is that node's to settle
	}{
		"too long, the run unread":                         {long: true, silent: true, a: lost},
		"too long, the run unread, the seat held":          {long: true, silent: true, a: &seatClaim{3, true}, settled: true},
		"too long, the run unread, its lease past its end": {long: true, silent: true, a: &seatClaim{3, false}},
		"too long, the run launching":                      {long: true, a: lost},
		"too long, the run ended":                          {long: true, early: true, a: lost},
		"a state no row takes":                             {silent: true, refuses: sandbox.ErrStateTooLarge, a: lost},
		"a state no row takes, its lease past its end":     {silent: true, refuses: sandbox.ErrStateTooLarge, a: &seatClaim{3, false}},
		"a run that has a newer lease":                     {refuses: sandbox.ErrSeatNotHeld, a: lost},
		"the run ended":                                    {early: true, a: lost},
		"the run ended, the seat taken again":              {early: true, a: &seatClaim{9, true}},
		"the run ended, the seat's lease past its end":     {early: true, a: &seatClaim{3, false}},
		"the run ended, the seat held":                     {early: true, a: &seatClaim{3, true}, settled: true},
	} {
		t.Run(name, func(t *testing.T) {
			wake := wakeSaying(t, "short")
			if tc.long {
				wake = tooLongToPark(t)
			}
			m := newSeatMoves(t, wake, func(m *seatMoves, turnID string) {
				m.a.Store(tc.a)
				if tc.early {
					m.recovers(t, turnID)
				}
				m.store.says.Store(&storeSays{silent: tc.silent, refuses: tc.refuses})
			})
			ends := 0
			if tc.long {
				ends = 1
			}

			got := m.dispatch(t)
			worked, told, skipped := m.is(t)
			if tc.settled {
				if got.Outcome != queue.OutcomeAck || !worked || told != ends || skipped != ends {
					t.Fatalf("the delivery ended %+v, worked %v, told %d times, given up %d times; want it settled here, told %d times",
						got, worked, told, skipped, ends)
				}
				return
			}
			if got.Outcome != queue.OutcomeDefer || got.Cause != queue.DeferSeatMoved || worked || told != 0 || skipped != 0 {
				t.Fatalf("the delivery ended %+v, worked %v, told %d times, given up %d times; want it handed on and nothing said",
					got, worked, told, skipped)
			}
			closedAsFailed(t, m.e.backends.Queue.(*parkingQueue).EventQueue.(*memory.Queue), m.turns[0], true)

			// THE NEXT HOLDER, on a store that answers.
			if !tc.early {
				m.recovers(t, m.turns[0])
			}
			m.e.useSandbox(m.inner, m.next)
			got = m.dispatch(t)
			worked, told, skipped = m.is(t)
			if got.Outcome != queue.OutcomeAck || !worked || len(m.turns) != 2 || told != ends || skipped != ends {
				t.Errorf("the next holder's delivery ended %+v, worked %v, after %d turns, told %d times and given up %d times; "+
					"want it settled after 2, and %d of each", got, worked, len(m.turns), told, skipped, ends)
			}
		})
	}
}

// closedAsFailed asserts that the newest word on a turn whose seat moved as it parked is an end
// and no park: failed, and said to go back where its messages do.
func closedAsFailed(t *testing.T, q *memory.Queue, turnID string, goesBack bool) {
	t.Helper()
	rec := recordsOf(q, turnID)
	if len(rec.completions) < 2 || len(rec.ends) < 2 {
		t.Fatalf("turn %s has %d agent_turn_completed and %d turn_completed, want its park and its end",
			turnID, len(rec.completions), len(rec.ends))
	}
	end := newestOf(rec.completions).Data.(*types.AgentTurnCompleted)
	if end.Suspended || !end.Failed || end.Stopped || end.WillRetry != goesBack {
		t.Errorf("the newest agent_turn_completed of %s reads suspended %v, failed %v, stopped %v, will retry %v; "+
			"want it failed, will retry %v", turnID, end.Suspended, end.Failed, end.Stopped, end.WillRetry, goesBack)
	}
	newest := newestOf(append(rec.ends, rec.runLosses...))
	if done, ok := newest.Data.(*types.TurnCompleted); ok && done.Suspended {
		t.Errorf("the newest word on turn %s is its park's, so it reads parked for good", turnID)
	}
}

// THE END OF A TURN WHOSE SEAT MOVED IS NEWER THAN ITS PARK, though the mint steps behind between
// them, and a segment of its own on the turn's task: the park paid for what the turn did, so the
// end pays none of it again and counts no second turn.
//
// Mutation: close the turn on the parking segment's own telemetry, or without its park's instant.
func TestAMovedSeatsTurnEndsAfterItsParkAndIsChargedOnce(t *testing.T) {
	t.Parallel()
	mint := &parkMint{}
	mint.lead.Store(int64(5 * time.Second))
	e, served := spendingEngine(t, memory.Contract(queue.WithMint(mint.mint)))
	e.mint = mint.mint
	refusing := silenced(sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime))
	refusing.says.Store(&storeSays{refuses: sandbox.ErrSeatNotHeld})
	rigRunsOn(t, e, &parkStopsFirst{PendingStore: refusing, before: func() { mint.lead.Store(0) }}, halfwayPlay)

	_, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})
	if !errors.Is(err, seatpkg.ErrSeatMoved) {
		t.Fatalf("runTurn = %v, want the turn handed on", err)
	}
	endedAfterItsPark(t, recordsOf(e.backends.Queue.(*memory.Queue), "run-1"))
	turns, ops := served.recorded()
	if len(turns) != 2 || ops[0] == ops[1] || turns[1].Outcome != string(phase.Failed) {
		t.Fatalf("the task was charged %+v under %v; want the park and a failed close of its own", turns, ops)
	}
	if spent := turns[1].Spend; spent.Turns != 0 || spent.Tokens() != 0 || spent.WallMs != 0 || spent.Rounds != 0 {
		t.Errorf("the close charged %+v; the park already paid for the segment", spent)
	}
}

// A PARK THAT MAY HAVE LANDED ENDS NO TURN HERE: its answer was lost as the node stopped, and
// the seat's next holder resumes the run it finds parked.
//
// Mutation: close the turn on every seat that moved, and it reads failed while its run works.
func TestAParkLeftUnansweredIsNoEndOfItsTurn(t *testing.T) {
	m := newSeatMoves(t, wakeSaying(t, "short"), func(m *seatMoves, _ string) {
		m.store.says.Store(&storeSays{refuses: coord.ErrUnavailable, unheard: true})
		m.e.sandbox.Load().coordinator.Stop()
	})
	m.dispatch(t)
	if !errors.Is(m.broke, seatpkg.ErrSeatMoved) {
		t.Fatalf("the turn ended with %v, want it left to the seat's next holder", m.broke)
	}
	turnID := m.turns[0]
	if run, found, err := m.inner.Get(t.Context(), turnID); err != nil || !found || run.Status != sandbox.StatusRunning {
		t.Fatalf("the premise: the run is %q (found %v, %v), want it parked", run.Status, found, err)
	}
	for _, ev := range recordsOf(m.e.backends.Queue.(*parkingQueue).EventQueue.(*memory.Queue), turnID).completions {
		if !ev.Data.(*types.AgentTurnCompleted).Suspended {
			t.Errorf("turn %s has an end on the record, though its run works", turnID)
		}
	}
}

// AND A RESUMED TURN THAT PARKS AGAIN ENDS THE SAME WAY where its seat moved: as failed, and not
// to be tried again, since its messages were settled by the segment they started.
//
// Mutation: leave the resumed segment's refused park unsaid, and the turn reads parked for good.
func TestAResumedTurnWhoseSeatMovesAsItParksAgainIsEnded(t *testing.T) {
	t.Parallel()
	var store *silencedRuns
	e, rig, _ := loggingReviewCase(t, &reviewWatch{sendBack: 1}, func(s sandbox.PendingStore) sandbox.PendingStore {
		store = silenced(s)
		return store
	})
	parkOnARun(t, e, rig, "run-1")
	store.says.Store(&storeSays{refuses: sandbox.ErrSeatNotHeld})
	if err := rig.collect(t, "run-1"); err != nil {
		t.Logf("the relaunch's delivery answered %v", err)
	}
	if started := rig.started(); len(started) != 2 {
		t.Fatalf("%d runs started, want the turn's first and its relaunch", len(started))
	}
	closedAsFailed(t, e.backends.Queue.(*memory.Queue), "run-1", false)
}

// A STOP THAT CAN BE READ STAYS A STOP, whoever has the seat by then: a person ended that
// work, so its messages are not run again. Read off this node's own decision, or off the row
// another node's left.
//
// Mutation: ask for the seat first, and the messages are handed on.
func TestAStopReadAtTheParkStaysAStopThoughTheSeatMoved(t *testing.T) {
	jane := janeStops()
	for name, parks := range map[string]func(*testing.T, *seatMoves, string){
		"decided here": func(t *testing.T, m *seatMoves, _ string) {
			m.e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: jane.Seat, Pause: &jane})
		},
		"decided on another node": func(t *testing.T, m *seatMoves, turnID string) {
			run, found, err := m.inner.Get(t.Context(), turnID)
			if err != nil || !found {
				t.Fatalf("the launched run = %v, %v", found, err)
			}
			run.Ending, run.Stop = &sandbox.RecordedEnding{}, &sandbox.RunStop{By: jane.By, ByKind: string(jane.ByKind)}
			m.recovers(t, turnID)
			m.store.says.Store(&storeSays{stands: &run})
		},
	} {
		for _, long := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, too long %v", name, long), func(t *testing.T) {
				wake := wakeSaying(t, "short")
				if long {
					wake = tooLongToPark(t)
				}
				m := newSeatMoves(t, wake, func(m *seatMoves, turnID string) {
					parks(t, m, turnID)
					m.a.Store(&seatClaim{})
				})
				got := m.dispatch(t)
				worked, told, skipped := m.is(t)
				if !turn.Stopped(m.broke) || got.Outcome != queue.OutcomeAck || !worked || told != 0 || skipped != 0 {
					t.Errorf("the turn ended with %v and its delivery %+v, worked %v, told %d times, given up %d times; want it stopped",
						m.broke, got, worked, told, skipped)
				}
			})
		}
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
			at := claimed(seatClaim{3, true})
			store := silenced(sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime))
			rigRunsOn(t, e, store, nil)
			e.useSandbox(store, coordinatorOf(t, e, store, "node-a", at))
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
			at.Store(&seatClaim{})
			store.says.Store(&storeSays{silent: true})
			resumable, _, err := e.persistSuspension(t.Context(), r, "run-code", tel, segmentCharge{}, nil)
			if resumable || !errors.Is(err, seatpkg.ErrSeatMoved) || errors.Is(err, turn.ErrPermanent) {
				t.Errorf("persistSuspension = %v, %v; want the turn handed on", resumable, err)
			}
		})
	}
}
