package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// unreadRows is a run store that answers no read of one row while refused.
type unreadRows struct {
	sandbox.PendingStore
	refused atomic.Bool
}

func (s *unreadRows) Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error) {
	if s.refused.Load() {
		return sandbox.PendingRun{}, false, errors.New("the store didn't answer")
	}
	return s.PendingStore.Get(ctx, turnID)
}

// triesAgain holds what a coordinator scheduled until a case fires it, on a clock of its own.
type triesAgain struct {
	mu  sync.Mutex
	now time.Time
	due []*func()
}

func (a *triesAgain) clock() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.now
}

func (a *triesAgain) after(_ time.Duration, f func()) func() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.due = append(a.due, &f)
	return func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		at := slices.Index(a.due, &f)
		if at >= 0 {
			a.due = slices.Delete(a.due, at, at+1)
		}
		return at >= 0
	}
}

// fire moves the clock on by d and runs what was due, answering how many.
func (a *triesAgain) fire(d time.Duration) int {
	a.mu.Lock()
	a.now = a.now.Add(d)
	due := a.due
	a.due = nil
	a.mu.Unlock()
	for _, f := range due {
		(*f)()
	}
	return len(due)
}

// EVERY FINISHED RUN THAT CAN'T BE CLOSED AND KEEPS MAIL WAITING IS SAID. The store leaves undecided
// whether its box is kept, so the seat owes it nothing, and with a slot to spare another conversation's
// message is worked. One in the run's own conversation waits, whether the run holds a slot or none, but
// where it was parked on a person: its message starts a turn, so that run holds nothing up, and isn't said.
//
// Mutations: say only a run that takes a slot, or every one; or free the conversation of a run that
// can't be closed.
func TestAMessageWaitsForEveryRunSaidThatCannotBeClosed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		asks      *sandbox.RunWait // the run it parks on
		parks     bool             // it's parked as its ending is decided
		finishing bool             // its harness ran its passes then
		holding   int              // the slots it holds
		waits     bool             // its conversation's message waits, and it is said
	}{
		"with its slot":           {holding: 1, waits: true},
		"finishing, with no slot": {finishing: true, waits: true},
		"parked on another run": {asks: &sandbox.RunWait{Turn: "run-2", Seat: "swe", Reason: "its branch goes first"},
			parks: true, waits: true},
		"parked on a person": {parks: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store, tries := &unreadRows{}, &triesAgain{now: time.Now()}
			r, coordinator := besideRigCapped(t, 2, func(r *routerRig, opts *sandbox.CoordinatorOptions) {
				manager, err := sandbox.NewManager(sandbox.ManagerOptions{
					Providers: map[sandbox.Placement]sandbox.Provider{
						sandbox.Direct: clusterHomes{FakeProvider: sandbox.NewFakeProvider()}},
					Runners: map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")}})
				if err != nil {
					t.Fatalf("NewManager: %v", err)
				}
				store.PendingStore = opts.Pending
				opts.Manager, opts.Node, opts.Pending = manager, "node-b", store
				opts.Now, opts.After = tries.clock, tries.after
			})
			ran := subscribeBeside(t, r)
			if err := r.store.AttachSandbox(ctx, "run-1", sandbox.BoxRef{SandboxID: "box-1", CommandID: "cmd-1",
				Placement: string(sandbox.Direct), Node: "node-b", Harness: "claude-code"}, sandbox.Fence{}); err != nil {
				t.Fatal(err)
			}
			if tc.asks != nil {
				if got, err := r.store.RecordAsk(ctx, "run-1", r.job, sandbox.Ask{
					Question: sandbox.RunWaitQuestion(tc.asks.Reason), Wait: tc.asks}); err != nil || got != sandbox.AskRecorded {
					t.Fatalf("RecordAsk of run-1's wait = %v, %v", got, err)
				}
			}
			if tc.parks {
				runLeaves(t, r, coordinator)
			}
			if tc.finishing {
				if _, won, err := r.store.MarkFinishing(ctx, "run-1", r.job, []sandbox.HarnessPass{sandbox.PassMemory},
					passesOwnBound); err != nil || !won {
					t.Fatalf("MarkFinishing = %v, %v", won, err)
				}
			}
			run, decided, err := r.store.DecideEnding(ctx, "run-1", sandbox.Decision{Reclaim: true,
				License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
			if err != nil || !decided {
				t.Fatalf("DecideEnding = %v, %v", decided, err)
			}
			if tc.finishing {
				if won, err := r.store.MoveToFinishing(ctx, "run-1", run.Ending.ID); err != nil || !won {
					t.Fatalf("MoveToFinishing = %v, %v", won, err)
				}
				if won, err := r.store.EndPasses(ctx, "run-1", r.job, sandbox.PassDone, ""); err != nil || !won {
					t.Fatalf("EndPasses = %v, %v", won, err)
				}
			}
			store.refused.Store(true)
			if err := coordinator.RecoverSeat(ctx, "swe", "node-b:1", 7, noSeatInbox, nil); err != nil {
				t.Fatalf("RecoverSeat: %v", err)
			}
			for _, wait := range []time.Duration{0, sandbox.EndingStuckAfter, 0} {
				if tries.fire(wait) == 0 {
					t.Fatal("premise: nothing tries the ending again")
				}
			}
			if count := coordinator.SeatCount("swe"); count.Holding != tc.holding {
				t.Fatalf("premise: the seat counts %+v, want the run holding %d slots", count, tc.holding)
			}

			other := r.post(t, "lead", "chat:C7", "and the other matter", 7)
			if got := ran(); len(got) != 1 || !slices.Contains(got[0], other.ID.String()) {
				t.Fatalf("turns ran on %v, want one on another conversation's message: the inbox is free", got)
			}
			r.post(t, "lead", "chat:C1", "use staging, not production", 8)
			if waits := len(ran()) == 1; waits != tc.waits {
				t.Errorf("the message in the run's conversation waits %v, want %v", waits, tc.waits)
			}
			stuck := coordinator.EndingsStuck()
			if said := len(stuck) == 1; said != tc.waits || said && stuck[0].HoldsInbox {
				t.Errorf("the seat's stuck runs are %+v, want run-1 there %v, and the inbox free", stuck, tc.waits)
			}
		})
	}
}
