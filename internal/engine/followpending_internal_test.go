package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// errUsageUnknown is the refusal a broker stall gives a write: one that clears
// on the node by itself, with nothing appended.
var errUsageUnknown = fmt.Errorf("chatlet: %w",
	&statelog.Unavailable{Reason: statelog.ReasonUsageUnknown})

// followEngine is an engine holding only what the pending set uses, with a
// recorder its gauge is read from.
func followEngine(t *testing.T) (*Engine, *metrics.Recorder) {
	t.Helper()
	rec, err := metrics.New()
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	return &Engine{metrics: rec}, rec
}

// pendingGauge is what the engine last said of its pending steps.
func pendingGauge(t *testing.T, rec *metrics.Recorder) float64 {
	t.Helper()
	for _, s := range rec.Read() {
		if s.Name == metrics.FollowStepsPending {
			return s.Value
		}
	}
	t.Fatalf("no %s series", metrics.FollowStepsPending)
	return -1
}

// followTick is one reconciler tick a reconcile interval after the last, on the
// bubble's clock.
//
//fixedwait:bubble
func followTick(ctx context.Context, e *Engine) {
	time.Sleep(configplane.ReconcileInterval)
	e.retryFollowSteps(ctx, true)
}

// refusedStep is a follow step whose first refuse runs meet err.
type refusedStep struct {
	refuse int
	err    error
	runs   int
}

func (s *refusedStep) step(_ context.Context, run *followRun) {
	if s.runs++; s.runs <= s.refuse {
		_ = run.note(fmt.Errorf("a write: %w", s.err))
	}
}

// A STEP REFUSED FOR NOW FOR MINUTES STILL LANDS: it is pending, counted, and
// run again on every tick until no write in it is refused, however long that
// is. A broker stall can outlast any window (crewlet/crewlet#2037), and a
// step dropped would wait for the next apply or restart.
//
// Mutation: drop a step pending past a fixed window, or never lower the count,
// and this goes red.
func TestAFollowStepRefusedForMinutesLandsOnALaterTick(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, rec := followEngine(t)
		s := &refusedStep{refuse: 20, err: errUsageUnknown}
		e.followStep(t.Context(), "step", nil, s.step)
		for range 19 {
			if got := pendingGauge(t, rec); got != 1 {
				t.Fatalf("after %d run(s) the gauge reads %v pending, want 1", s.runs, got)
			}
			followTick(t.Context(), e)
		}
		followTick(t.Context(), e)
		if s.runs != 21 || len(e.followPending) != 0 {
			t.Errorf("the step ran %d times and %d step(s) are pending, want 21 "+
				"runs and none: one per tick until the refusal cleared", s.runs,
				len(e.followPending))
		}
		if got := pendingGauge(t, rec); got != 0 {
			t.Errorf("the gauge reads %v pending after the step landed, want 0", got)
		}
		followTick(t.Context(), e)
		if s.runs != 21 {
			t.Errorf("a landed step ran again, %d runs", s.runs)
		}
	})
}

// A NEWER PASS SUPERSEDES: once a newer apply has run a step, no tick runs an
// older apply's copy of it, which would write the older company back.
//
// Mutation: keep the older pass's steps, and this goes red.
func TestANewerPassSupersedesAPendingStep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, rec := followEngine(t)
		older := &refusedStep{refuse: 1000, err: errUsageUnknown}
		e.followStep(t.Context(), "step", e.supersedeFollowSteps(), older.step)

		newer := &refusedStep{refuse: 1, err: errUsageUnknown}
		e.followStep(t.Context(), "step", e.supersedeFollowSteps(), newer.step)
		followTick(t.Context(), e)
		followTick(t.Context(), e)
		if older.runs != 1 || newer.runs != 2 {
			t.Errorf("the older apply's step ran %d times and the newer's %d, "+
				"want once and twice", older.runs, newer.runs)
		}
		if got := pendingGauge(t, rec); got != 0 {
			t.Errorf("the gauge reads %v pending, want 0", got)
		}
	})
}

// A REFUSAL NO WAIT CLEARS KEEPS NOTHING PENDING: it is logged by its step as
// before, and the next apply or restart writes it again.
//
// Mutation: keep a step pending on any refusal, and this goes red.
func TestAFollowStepRefusedForGoodIsNotRunAgain(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"a full log":       &statelog.Unavailable{Reason: statelog.ReasonLogFull},
		"a record too big": &statelog.Unavailable{Reason: statelog.ReasonRecordTooLarge},
		"a write only another node serves": &statelog.Unavailable{
			Reason: statelog.ReasonDeferred},
		"an error that is no refusal": errors.New("store closed"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, _ := followEngine(t)
				s := &refusedStep{refuse: 1000, err: err}
				e.followStep(t.Context(), "step", nil, s.step)
				followTick(t.Context(), e)
				if s.runs != 1 || len(e.followPending) != 0 {
					t.Errorf("the step ran %d times with %d pending, want once "+
						"with none", s.runs, len(e.followPending))
				}
			})
		})
	}
}

// A PENDING STEP WAITS AS LONG AS ITS REFUSAL ASKS, at least until the next
// tick: a tick sooner than the refusal's hint leaves it.
//
// Mutation: run every pending step at every tick, and this goes red.
func TestAPendingStepWaitsForItsRefusalsHint(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, _ := followEngine(t)
		s := &refusedStep{refuse: 1, err: &statelog.Unavailable{
			Reason: statelog.ReasonUsageUnknown, RetryAfter: time.Minute}}
		e.followStep(t.Context(), "step", nil, s.step)
		followTick(t.Context(), e)
		if s.runs != 1 {
			t.Errorf("a tick %v into a %v hint ran the step again",
				configplane.ReconcileInterval, time.Minute)
		}
		for range 3 {
			followTick(t.Context(), e)
		}
		if s.runs != 2 {
			t.Errorf("the step ran %d times a minute on, want twice", s.runs)
		}
	})
}

// A DRAIN ENDS THE RETRIES: once it has begun, no tick runs a pending step, as
// no apply runs ([Engine.Apply]).
//
// Mutation: run pending steps whatever the drain, and this goes red.
func TestADrainedEngineRunsNoPendingStep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, _ := followEngine(t)
		s := &refusedStep{refuse: 1000, err: errUsageUnknown}
		e.followStep(t.Context(), "step", nil, s.step)
		e.applying.Lock()
		e.stopped = true
		e.applying.Unlock()
		followTick(t.Context(), e)
		if s.runs != 1 {
			t.Errorf("a drained engine ran a pending step, %d runs", s.runs)
		}
	})
}

// stalledStep is a follow step under a broker stall: refused for now at once
// on its first run, and on every later run while stalled only after a write's
// whole barrier wait ([statelog.ElectionBarrierBudget]).
type stalledStep struct {
	stalled *bool
	runs    int
}

// stalledRun is one run of the step.
//
//fixedwait:bubble
func (s *stalledStep) stalledRun(_ context.Context, run *followRun) {
	s.runs++
	if s.runs == 1 {
		_ = run.note(errUsageUnknown)
		return
	}
	if *s.stalled {
		time.Sleep(statelog.ElectionBarrierBudget)
		_ = run.note(errUsageUnknown)
	}
}

// A TICK STOPS AT THE FIRST STEP REFUSED AGAIN: the stall has not cleared, so
// every step after it would wait out the same barrier to be refused the same
// way, holding the tick five waits long. The rest stay due, and the next tick
// starts with another step, so none always shadows the others.
//
// Mutation: go on after a refusal for now, or run the due steps in the pass's
// order rather than the longest due first, and this goes red.
func TestATickStopsAtTheFirstStepRefusedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, rec := followEngine(t)
		stalled := true
		steps := make([]*stalledStep, 5)
		for i := range steps {
			steps[i] = &stalledStep{stalled: &stalled}
			e.followStep(t.Context(), fmt.Sprint("step ", i), nil, steps[i].stalledRun)
		}
		runs := func() []int {
			out := make([]int, len(steps))
			for i, s := range steps {
				out[i] = s.runs
			}
			return out
		}

		time.Sleep(configplane.ReconcileInterval)
		start := time.Now()
		e.retryFollowSteps(t.Context(), true)
		if took := time.Since(start); took != statelog.ElectionBarrierBudget {
			t.Errorf("the tick took %v, want one barrier wait (%v)", took,
				statelog.ElectionBarrierBudget)
		}
		if got := runs(); !slices.Equal(got, []int{2, 1, 1, 1, 1}) {
			t.Errorf("the steps ran %v times after one stalled tick, want only "+
				"the first again", got)
		}
		if got := pendingGauge(t, rec); got != 5 {
			t.Errorf("the gauge reads %v pending, want all 5", got)
		}

		followTick(t.Context(), e)
		if got := runs(); !slices.Equal(got, []int{2, 2, 1, 1, 1}) {
			t.Errorf("the steps ran %v times after a second stalled tick, want "+
				"the second step next", got)
		}

		stalled = false
		followTick(t.Context(), e)
		if got := runs(); !slices.Equal(got, []int{3, 3, 2, 2, 2}) ||
			len(e.followPending) != 0 {
			t.Errorf("the steps ran %v times with %d pending once the stall "+
				"cleared, want every one once more and none", got, len(e.followPending))
		}
	})
}

// targetPlane is the coordination store's activation pointer, read through
// Target alone, counting its reads.
type targetPlane struct {
	ReconcilePlane
	err   error
	reads int
}

func (p *targetPlane) Target(context.Context) (coord.Activation, bool, error) {
	p.reads++
	return coord.Activation{}, false, p.err
}

// A TICK RUNS ITS PENDING STEPS AFTER ITS OWN WORK, on each way out of it: a
// pending step's wait under a stall must not hold the pointer's read, and a
// node whose pointer is unreadable or never set still runs its steps.
//
// Mutation: run the pending steps before the pointer's read, or only past it,
// and this goes red.
func TestATickRunsItsPendingStepsAfterItsOwnWork(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"nothing activated":     nil,
		"an unreadable pointer": errors.New("coordination store unreachable"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, _ := followEngine(t)
				plane := &targetPlane{err: err}
				readsSeen := -1
				e.followStep(t.Context(), "step", nil, func(_ context.Context, run *followRun) {
					if readsSeen == -1 {
						readsSeen = 0
						_ = run.note(errUsageUnknown)
						return
					}
					readsSeen = plane.reads
				})
				time.Sleep(configplane.ReconcileInterval)
				_ = (&Reconciler{engine: e, plane: plane}).Tick(t.Context())
				if readsSeen != 1 || len(e.followPending) != 0 {
					t.Errorf("the pending step ran having seen %d pointer read(s), "+
						"with %d pending, want after the tick's one read and none",
						readsSeen, len(e.followPending))
				}
			})
		})
	}
}

// attemptingPlane names an activation this node has not applied, whose body
// is gone, so a tick reaches the apply and the apply fails at its first read;
// with activation nil, nothing is activated.
type attemptingPlane struct {
	ReconcilePlane
	activation *coord.Activation
	bodies     int
}

func (p *attemptingPlane) Target(context.Context) (coord.Activation, bool, error) {
	if p.activation == nil {
		return coord.Activation{}, false, nil
	}
	return *p.activation, true, nil
}

func (p *attemptingPlane) Body(context.Context, coord.Activation) (json.RawMessage, bool, error) {
	p.bodies++
	return nil, false, nil
}

func (p *attemptingPlane) RecordApply(context.Context, coord.NodeApply) error { return nil }

// A TICK THAT ATTEMPTS AN APPLY RUNS NO PENDING STEP, even one that is due and
// even when the apply fails: the next tick that attempts none runs it.
//
// Mutation: drop the attempt's mark or the guard on it, and this goes red.
func TestATickThatAttemptsAnApplyLeavesPendingStepsToTheNext(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	e, _ := followEngine(t)
	plane := &attemptingPlane{activation: &coord.Activation{Epoch: 1, RevisionID: "r1"}}
	r := &Reconciler{engine: e, configs: db.Configs(), plane: plane,
		log: slog.New(slog.DiscardHandler), now: time.Now}
	runs := 0
	e.followStep(t.Context(), "step", nil, func(_ context.Context, run *followRun) {
		if runs++; runs == 1 {
			_ = run.note(errUsageUnknown)
		}
	})
	e.followPending[0].due = time.Time{} // due now, whatever its refusal's hint

	if err := r.Tick(t.Context()); !errors.Is(err, store.ErrNoRevision) || plane.bodies != 1 {
		t.Fatalf("the tick answered %v after %d body read(s), want an apply "+
			"attempted and failed on the missing body", err, plane.bodies)
	}
	if runs != 1 || len(e.followPending) != 1 {
		t.Errorf("a tick that attempted an apply ran the pending step: %d run(s), "+
			"%d pending, want 1 and 1", runs, len(e.followPending))
	}
	plane.activation = nil
	if err := r.Tick(t.Context()); err != nil {
		t.Fatalf("a tick with nothing activated: %v", err)
	}
	if runs != 2 || len(e.followPending) != 0 {
		t.Errorf("the next tick, which attempted no apply, left the step at %d "+
			"run(s) with %d pending, want 2 and none", runs, len(e.followPending))
	}
}

// refusingRooms is one node's unit-room writer that hands each write's attempts
// to refuse, by the room it is for, before the node's own store decides it.
type refusingRooms struct {
	*nodeRooms
	refuse   func(attempt int) error
	attempts map[string]int
	keys     map[string][]string // the operation key each create attempt carried
}

func refusing(node *nodeRooms, refuse func(attempt int) error) *refusingRooms {
	return &refusingRooms{nodeRooms: node, refuse: refuse,
		attempts: map[string]int{}, keys: map[string][]string{}}
}

func (r *refusingRooms) refused(room string) error {
	r.attempts[room]++
	return r.refuse(r.attempts[room])
}

func (r *refusingRooms) CreateChannel(ctx context.Context, actor chatlet.Actor,
	in chatlet.NewChannel) (chatlet.Written, error) {

	name := chatlet.NormalizeName(in.Name)
	r.keys[name] = append(r.keys[name], actor.OpKey)
	if err := r.refused(name); err != nil {
		return chatlet.Written{}, err
	}
	return r.nodeRooms.CreateChannel(ctx, actor, in)
}

func (r *refusingRooms) SetUnitMembers(ctx context.Context, actor chatlet.Actor, channelID,
	unit string, members []chatlet.Member, activatedAt time.Time) (
	chatlet.Written, chatlet.MembershipWrite, error) {

	if err := r.refused(channelID); err != nil {
		return chatlet.Written{}, chatlet.MembershipUnchanged, err
	}
	return r.nodeRooms.SetUnitMembers(ctx, actor, channelID, unit, members, activatedAt)
}

func (r *refusingRooms) ReleaseUnitRoom(ctx context.Context, actor chatlet.Actor,
	channelID string, activatedAt time.Time) (chatlet.Written, chatlet.MembershipWrite, error) {

	if err := r.refused(channelID); err != nil {
		return chatlet.Written{}, chatlet.MembershipUnchanged, err
	}
	return r.nodeRooms.ReleaseUnitRoom(ctx, actor, channelID, activatedAt)
}

// firstRefused refuses each write's first attempt for now.
func firstRefused(attempt int) error {
	if attempt == 1 {
		return errUsageUnknown
	}
	return nil
}

// unitStep is the unit-room step over rooms for chart, as a company on Chatlet
// runs it.
func unitStep(rooms *refusingRooms, chart *org.Organization,
	at time.Time) func(context.Context, *followRun) {

	return func(ctx context.Context, run *followRun) {
		applyCompanyRooms(ctx, rooms, rooms,
			&Company{Config: &config.Company{}, Org: chart}, at, run)
	}
}

// oneUnit is a chart whose one staffed unit declares #mkt.
func oneUnit() *org.Organization {
	o := &org.Organization{Name: "acme", Units: []*org.Unit{{Name: "marketing",
		Channel: "mkt", Roles: []*org.Role{{Name: "ann", Kind: org.KindAgent}}}}}
	o.Normalize()
	return o
}

// A UNIT-ROOM WRITE REFUSED FOR NOW LANDS ON THE NEXT TICK, on each of the
// step's three writes: the create, a membership set and a room's release. A
// create is sent again as the one operation, so its room keeps one id.
//
// Mutation: let any of the three writes keep its refusal from the step's run,
// and its case goes red.
func TestAUnitRoomWriteRefusedForNowLandsOnTheNextTick(t *testing.T) {
	t.Parallel()
	actor := chatlet.Actor{Handle: chatUnitActor, Kind: chatlet.AuthorSystem}
	newer := chartAt.Add(time.Minute)

	t.Run("the create", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, _ := followEngine(t)
			fleet := newFleetRooms()
			rooms := refusing(newNodeRooms("a", fleet), firstRefused)
			e.followStep(t.Context(), "unit_rooms", nil, unitStep(rooms, oneUnit(), chartAt))
			followTick(t.Context(), e)
			if _, held := fleet.byName["mkt"]; !held || len(e.followPending) != 0 {
				t.Fatalf("#mkt held=%v with %d step(s) pending after a tick, want "+
					"it created and none", held, len(e.followPending))
			}
			keys := rooms.keys["mkt"]
			if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
				t.Errorf("the create's attempts carried operation keys %q, want "+
					"one key on both", keys)
			}
		})
	})

	t.Run("a membership set", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, _ := followEngine(t)
			fleet := newFleetRooms()
			node := newNodeRooms("a", fleet)
			failuresOf(t, applyChartRooms(t.Context(), node, node, actor, oneUnit(), chartAt))
			moved := &org.Organization{Name: "acme", Units: []*org.Unit{{Name: "marketing",
				Channel: "mkt", Roles: []*org.Role{
					{Name: "ann", Kind: org.KindAgent}, {Name: "bo", Kind: org.KindAgent}}}}}
			moved.Normalize()

			e.followStep(t.Context(), "unit_rooms", nil,
				unitStep(refusing(node, firstRefused), moved, newer))
			followTick(t.Context(), e)
			if got := handlesOf(fleet.byName["mkt"].members); len(got) != 2 {
				t.Errorf("#mkt holds %v after a tick, want ann and bo", got)
			}
		})
	})

	t.Run("a release", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, _ := followEngine(t)
			fleet := newFleetRooms()
			node := newNodeRooms("a", fleet)
			failuresOf(t, applyChartRooms(t.Context(), node, node, actor, oneUnit(), chartAt))
			gone := &org.Organization{Name: "acme"}
			gone.Normalize()

			e.followStep(t.Context(), "unit_rooms", nil,
				unitStep(refusing(node, firstRefused), gone, newer))
			followTick(t.Context(), e)
			mkt := fleet.byName["mkt"]
			if len(mkt.members) != 0 || mkt.epoch != configplane.ActivationStamp(newer) {
				t.Errorf("#mkt holds %v at %d after a tick, want nobody at %d",
					mkt.members, mkt.epoch, configplane.ActivationStamp(newer))
			}
		})
	})
}

// A NEWER PASS'S CREATE IS ITS OWN OPERATION: the key is the step's, kept
// across its runs and dropped with it, so a pass superseding a stalled one
// mints afresh rather than inheriting a key from a company no longer current.
//
// Mutation: keep create keys across passes, and this goes red.
func TestANewerPassMintsItsOwnCreateKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, _ := followEngine(t)
		rooms := refusing(newNodeRooms("a", newFleetRooms()),
			func(int) error { return errUsageUnknown })
		e.followStep(t.Context(), "unit_rooms", e.supersedeFollowSteps(),
			unitStep(rooms, oneUnit(), chartAt))
		followTick(t.Context(), e)
		e.followStep(t.Context(), "unit_rooms", e.supersedeFollowSteps(),
			unitStep(rooms, oneUnit(), chartAt.Add(time.Minute)))
		keys := rooms.keys["mkt"]
		if len(keys) != 3 || keys[0] != keys[1] || keys[2] == keys[0] {
			t.Errorf("the creates carried keys %q, want the first pass's twice, "+
				"then a new one", keys)
		}
	})
}

// A CREATE KEY PAST THE LEDGER'S HORIZON IS MINTED AGAIN: an id older than the
// ledger's sweep would read `unknown` for good, and every attempt under it was
// refused for now, so nothing holds it.
//
// Mutation: keep a create key whatever its age, and this goes red.
func TestACreateKeyPastTheHorizonIsMintedAgain(t *testing.T) {
	t.Parallel()
	run := &followRun{}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	first := run.createKey("mkt", at)
	if again := run.createKey("mkt", at.Add(time.Hour)); again != first {
		t.Errorf("an hour on the key moved from %q to %q", first, again)
	}
	if late := run.createKey("mkt", at.Add(statelog.MintHorizon)); late == first {
		t.Errorf("a key %v old was sent again", statelog.MintHorizon)
	}
}
