package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
)

// unaskedFleet names the store's contract so the field is not called Fleet, which
// would shadow the contract's own method of that name. Nil: what a case doesn't
// answer is asked of nothing.
type unaskedFleet = coord.Fleet

// removedFleet is a coordination store that keeps one record of each kind for
// what the company no longer has, and is silent where a case says so. It hears
// which reads and deletes it is asked for, in order.
type removedFleet struct {
	unaskedFleet
	at     time.Time // the activation the pointer names
	silent map[string]bool
	asked  []string
	// heard runs before the answer to what.
	heard func(what string)
}

func (f *removedFleet) ask(what string) error {
	f.asked = append(f.asked, what)
	if f.heard != nil {
		f.heard(what)
	}
	if f.silent[what] {
		return fmt.Errorf("%w: %s", coord.ErrUnavailable, what)
	}
	return nil
}

// gone is ask of a delete, which finds its record moved.
func (f *removedFleet) gone(what string) (bool, error) { return false, f.ask(what) }

// askPointer is the read of the activation pointer.
const askPointer = "pointer"

func (f *removedFleet) Target(context.Context) (coord.Activation, bool, error) {
	err := f.ask(askPointer)
	return coord.Activation{Epoch: 1, At: f.at}, err == nil, err
}

func (f *removedFleet) DeleteSeatPause(_ context.Context, seat uuid.UUID, _ uint64) (bool, error) {
	if seat == ceoSeat {
		return f.gone("lift failure pause")
	}
	return f.gone("delete pause")
}

func (f *removedFleet) ListConversationHolds(context.Context) ([]coord.ConversationHold, error) {
	return []coord.ConversationHold{{Seat: seatOf("ghost"), Conversation: "c", Revision: 1}}, f.ask("list holds")
}

func (f *removedFleet) DeleteConversationHold(context.Context, uuid.UUID, string, uint64) (bool, error) {
	return f.gone("delete hold")
}

func (f *removedFleet) ListBoxReadings(context.Context) ([]coord.BoxReading, error) {
	return []coord.BoxReading{{Seat: seatOf("ghost"), Cell: "container"}}, f.ask("list box readings")
}

func (f *removedFleet) DeleteBoxReading(context.Context, uuid.UUID, string) error {
	return f.ask("delete box reading")
}

func (f *removedFleet) ListSeatBoxUses(context.Context) ([]coord.SeatBoxUse, error) {
	return []coord.SeatBoxUse{{Seat: seatOf("ghost")}}, f.ask("list box uses")
}

func (f *removedFleet) DeleteSeatBoxUse(context.Context, uuid.UUID) error {
	return f.ask("delete box use")
}

func (f *removedFleet) AccessReviewRevisions(context.Context) (map[string]uint64, error) {
	return map[string]uint64{"ghost": 1}, f.ask("list reviews")
}

func (f *removedFleet) DeleteAccessReview(context.Context, string, uint64) (bool, error) {
	return f.gone("delete review")
}

func (f *removedFleet) ListModelRetries(context.Context) ([]coord.ModelRetry, error) {
	return []coord.ModelRetry{{Key: "ghost", Version: 1}}, f.ask("list model retries")
}

func (f *removedFleet) DeleteModelRetry(context.Context, string, uint64) (bool, error) {
	return f.gone("delete model retry")
}

func (f *removedFleet) ListMCPRestarts(context.Context) ([]coord.MCPRestart, error) {
	return []coord.MCPRestart{{Server: "ghost", Version: 1}}, f.ask("list restarts")
}

func (f *removedFleet) DeleteMCPRestart(context.Context, string, uint64) (bool, error) {
	return f.gone("delete restart")
}

func (f *removedFleet) ListMCPChecks(context.Context) ([]coord.MCPCheck, error) {
	return []coord.MCPCheck{{Server: "ghost", Version: 1}}, f.ask("list server tests")
}

func (f *removedFleet) DeleteMCPCheck(context.Context, string, uint64) (bool, error) {
	return f.gone("delete server test")
}

func (f *removedFleet) ListSSHTests(context.Context) ([]coord.SSHTest, error) {
	return []coord.SSHTest{{Host: "ghost", Version: 1}}, f.ask("list ssh tests")
}

func (f *removedFleet) DeleteSSHTest(context.Context, string, string, uint64) (bool, error) {
	return f.gone("delete ssh test")
}

func (f *removedFleet) ListModelChecks(context.Context) ([]coord.ModelCheck, error) {
	return []coord.ModelCheck{{Entry: "ghost", Version: 1}}, f.ask("list model checks")
}

func (f *removedFleet) DeleteModelCheck(context.Context, string, uint64) (bool, error) {
	return f.gone("delete model check")
}

func (f *removedFleet) ListDeviceSignIns(context.Context) ([]coord.DeviceSignIn, error) {
	return []coord.DeviceSignIn{{Entry: "ghost", Status: coord.DeviceExpired, Version: 1}}, f.ask("list sign-ins")
}

func (f *removedFleet) DeleteDeviceSignIn(context.Context, string, uint64) (bool, error) {
	return f.gone("delete sign-in")
}

func (f *removedFleet) ListRepoConfigTrusts(context.Context) ([]coord.RepoConfigTrust, error) {
	return []coord.RepoConfigTrust{{Seat: seatOf("ghost"), Version: 1}}, f.ask("list trusts")
}

func (f *removedFleet) DeleteRepoConfigTrust(context.Context, coord.RepoConfigTrustRef, uint64) (bool, error) {
	return f.gone("delete trust")
}

// removing is an engine whose company, the one the pointer names, has a CEO
// alone, and whose store keeps a ghost's records of every kind: its pause, and
// the CEO's for a failure whose settings changed, in the node's own copy.
func removing(t *testing.T, silent ...string) (*Engine, *removedFleet, *Company) {
	t.Helper()
	e, _ := followEngine(t)
	next := companyFor(t, "name: Acme\nroles:\n  - name: CEO\n    handle: ceo\n")
	next.ActivatedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	fleet := &removedFleet{at: next.ActivatedAt, silent: map[string]bool{}}
	for _, what := range silent {
		fleet.silent[what] = true
	}
	e.backends = &Backends{Fleet: fleet}
	e.pauses.pauses = map[uuid.UUID]coord.SeatPause{
		seatOf("ghost"): {Seat: seatOf("ghost"), Version: 1},
		ceoSeat: {Seat: ceoSeat, Version: 1,
			Failure: &coord.SeatFailure{Kind: string(failureSandboxSettings), Basis: "before"}},
	}
	return e, fleet, next
}

// clearAsApplied runs the cleanups as an apply of next does.
func clearAsApplied(ctx context.Context, e *Engine, next *Company) {
	e.followStep(ctx, "removed_state", e.supersedeFollowSteps(),
		func(ctx context.Context, run *followRun) { e.clearRemoved(ctx, next, run) })
}

// wholePass is everything a pass asks of a store that answers.
func wholePass(t *testing.T) []string {
	t.Helper()
	e, fleet, next := removing(t)
	clearAsApplied(t.Context(), e, next)
	if len(e.followPending) != 0 {
		t.Fatalf("the premise: a store that answers leaves %d step(s) pending", len(e.followPending))
	}
	if n := len(fleet.asked); n != 37 {
		t.Fatalf("the premise: a pass asked %d things, want the pointer 13 times, 11 listings and 13 deletes:\n%q",
			n, fleet.asked)
	}
	return fleet.asked
}

// THE FIRST READ OR DELETE THE STORE DOESN'T ANSWER ENDS THE PASS, whichever
// it is, and the whole pass runs again: thirteen cleanups each waited until the
// same stream without a leader had said nothing
// (crewlet/crewlet#4572). Left to the next apply, which can be days away, a
// removed seat's pause would be there for whoever has its handle next.
//
// Mutation: go on after any one of them, or keep nothing pending, and this goes
// red.
func TestTheFirstSilenceEndsACleanupPassAndKeepsItPending(t *testing.T) {
	t.Parallel()
	whole := wholePass(t)
	seen := map[string]bool{}
	for i, what := range whole {
		if seen[what] {
			continue
		}
		seen[what] = true
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, fleet, next := removing(t, what)
				clearAsApplied(t.Context(), e, next)
				if !slices.Equal(fleet.asked, whole[:i+1]) {
					t.Errorf("a pass whose %q isn't answered asked\n%q, want it to end there:\n%q",
						what, fleet.asked, whole[:i+1])
				}
				if len(e.followPending) != 1 {
					t.Fatalf("%d step(s) are pending, want the pass", len(e.followPending))
				}
				fleet.asked, fleet.silent = nil, nil
				time.Sleep(clearAgainIn)
				e.retryFollowSteps(t.Context(), true)
				if !slices.Equal(fleet.asked, whole) || len(e.followPending) != 0 {
					t.Errorf("once the store answers, the tick asked\n%q with %d pending, want the whole "+
						"pass and none", fleet.asked, len(e.followPending))
				}
			})
		})
	}
}

// A PASS THE POINTER'S SILENCE ENDED WAITS FOR A TICK THAT READ THE POINTER,
// and for no other apply: the tick reads it first, and a step that read it again
// would wait for the same silent leader with the engine's applies locked out.
//
// Mutation: run the step whatever the tick's own read said, or don't keep it
// pending, and this goes red.
func TestASilentPointersCleanupsRunOnTheTickThatReadsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, fleet, next := removing(t, askPointer)
		clearAsApplied(t.Context(), e, next)
		plane := &targetPlane{err: coord.ErrUnavailable}
		r := &Reconciler{engine: e, plane: plane}
		for range 3 {
			time.Sleep(configplane.ReconcileInterval)
			_ = r.Tick(t.Context())
		}
		if len(fleet.asked) != 1 || len(e.followPending) != 1 {
			t.Fatalf("three ticks that can't read the pointer had the step ask %q with %d pending, want "+
				"nothing more than the apply's one read, and the step", fleet.asked[1:], len(e.followPending))
		}
		plane.err, fleet.silent = nil, nil
		time.Sleep(configplane.ReconcileInterval)
		if err := r.Tick(t.Context()); err != nil {
			t.Fatalf("Tick: %v", err)
		}
		if !slices.Contains(fleet.asked, "delete pause") || len(e.followPending) != 0 {
			t.Errorf("the tick that read the pointer left the removed seat's pause: asked %q, %d pending",
				fleet.asked, len(e.followPending))
		}
	})
}

// A SILENT REGISTER IS LEFT ALONE FOR TWO MINUTES, where a tick comes every
// fifteen seconds: each try holds the tick while it waits, and a new activation
// with it ([clearAgainIn]).
//
// Mutation: try at every tick, and this goes red.
func TestASilentRegisterIsTriedAgainAfterTwoMinutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, fleet, next := removing(t, "list holds")
		clearAsApplied(t.Context(), e, next)
		lists := func() (n int) {
			for _, what := range fleet.asked {
				if what == "list holds" {
					n++
				}
			}
			return n
		}
		for range int(clearAgainIn/configplane.ReconcileInterval) - 1 {
			followTick(t.Context(), e)
		}
		if got := lists(); got != 1 {
			t.Errorf("within two minutes the register was asked %d times, want once", got)
		}
		followTick(t.Context(), e)
		if got := lists(); got != 2 {
			t.Errorf("two minutes on the register was asked %d times, want twice", got)
		}
	})
}

// A COMPANY THE FLEET HAS MOVED PAST CLEARS NOTHING MORE, between two cleanups
// too, and leaves nothing pending: a seat the newer one added would lose what a
// person just gave it, and that company's own apply clears.
//
// Mutation: take the first yes for the whole pass, or keep the step pending,
// and this goes red.
func TestACleanupPassEndsWhereThePointerMovesOn(t *testing.T) {
	t.Parallel()
	e, fleet, next := removing(t)
	fleet.heard = func(what string) {
		if what == "delete hold" {
			fleet.at = next.ActivatedAt.Add(time.Minute)
		}
	}
	clearAsApplied(t.Context(), e, next)
	if last := fleet.asked[len(fleet.asked)-2:]; !slices.Equal(last, []string{"delete hold", askPointer}) {
		t.Errorf("once the pointer named a newer company the pass went on: %q", fleet.asked)
	}
	if len(e.followPending) != 0 {
		t.Errorf("%d step(s) are pending, want none: the newer company's apply brings its own", len(e.followPending))
	}
}

// AN ERROR OF ONE RECORD'S OWN ENDS ONE CLEANUP, and the others go on.
//
// Mutation: end the pass at any error, and this goes red.
func TestARecordThatCantBeReadEndsItsOwnCleanupAlone(t *testing.T) {
	t.Parallel()
	pass := (&Engine{}).clearing(nil)
	if pass.unanswered(errors.New("decode the conversation hold")) || pass.no != nil {
		t.Errorf("a record that can't be decoded ended the pass: %v", pass.no)
	}
	if pass.unanswered(nil) || pass.no != nil {
		t.Errorf("an answer ended the pass: %v", pass.no)
	}
}

// NEITHER KIND OF PENDING STEP HOLDS THE OTHER UP: the state log and the
// coordination store are different streams, so a stall of one says nothing of
// the other, whichever step is due first.
//
// Mutation: end the tick's run at the first step that isn't done, of either
// kind, and this goes red.
func TestAStallOfOneStoreLeavesTheOthersStepsToTheirTick(t *testing.T) {
	t.Parallel()
	for _, silentFirst := range []bool{true, false} {
		t.Run(fmt.Sprint("the silent store first: ", silentFirst), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, _ := followEngine(t)
				silent, refused := 0, 0
				steps := []func(context.Context, *followRun){
					func(_ context.Context, run *followRun) { silent++; run.unheard(coord.ErrUnavailable, 0) },
					func(_ context.Context, run *followRun) { refused++; _ = run.note(errUsageUnknown) },
				}
				if !silentFirst {
					slices.Reverse(steps)
				}
				for i, step := range steps {
					e.followStep(t.Context(), fmt.Sprint("step ", i), nil, step)
					time.Sleep(configplane.ReconcileInterval)
				}
				e.retryFollowSteps(t.Context(), true)
				if silent != 2 || refused != 2 || len(e.followPending) != 2 {
					t.Errorf("one tick ran the silent store's step %d times and the state log's %d, with %d "+
						"pending, want each once more and both pending", silent-1, refused-1, len(e.followPending))
				}
				e.retryFollowSteps(t.Context(), false)
				if silent != 2 {
					t.Error("a tick that couldn't read the pointer ran the silent store's step")
				}
			})
		})
	}
}
