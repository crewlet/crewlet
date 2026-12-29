package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
)

// gatePass blocks until released, so a second Start can be attempted while
// the first is genuinely mid-flight.
type gatePass struct {
	kind     integration.Kind
	entered  chan struct{}
	release  chan struct{}
	findings []integration.Finding
	err      error

	mu   sync.Mutex
	runs int
	once sync.Once
}

func (p *gatePass) Kind() integration.Kind { return p.kind }

func (p *gatePass) Run(context.Context, PassInput) ([]integration.Finding, error) {
	p.mu.Lock()
	p.runs++
	p.mu.Unlock()
	if p.entered != nil {
		// Once: the release case below runs this pass twice.
		p.once.Do(func() { close(p.entered) })
	}
	if p.release != nil {
		<-p.release
	}
	return p.findings, p.err
}

func (p *gatePass) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.runs
}

func newGate(kind integration.Kind) *gatePass {
	return &gatePass{kind: kind, entered: make(chan struct{}), release: make(chan struct{})}
}

var pinnedNow = func() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) }

// runPass mirrors exactly what every caller of this package does: take the
// surface's guard, run the pass on the context it hands back, and give the
// guard back only once the outcome has been recorded.
//
// A HELPER RATHER THAN A METHOD, deliberately. It used to be [Runner.Start],
// which took the guard and released it the instant the pass returned — and
// that put the caller's status write outside the lease, which is the lost
// update the whole guard exists to prevent. Making the caller hold is what
// fixed it, so a test that wants a pass has to do what a caller does.
func runPass(
	t *testing.T, r *Runner, kind integration.Kind, in PassInput, id string,
) (*Run, error) {
	t.Helper()
	ctx, release, held, err := r.Hold(context.Background(), kind)
	switch {
	case err != nil:
		return nil, err
	case !held:
		return nil, ErrPassInFlight
	}
	defer release()
	return r.Execute(ctx, kind, in, id)
}

// TWO OPERATORS MUST NOT MINT AT ONE VENDOR AT ONCE, and the in-process half
// of that guard is this one: the fleet lease stops two NODES, and nothing
// about it stops two goroutines on the same node racing each other.
func TestASecondPassForOneVendorIsRefusedWhileTheFirstRuns(t *testing.T) {
	pass := newGate(integration.KindSSH)
	r := NewRunner([]Pass{pass}, nil, pinnedNow)

	first := make(chan error, 1)
	go func() {
		_, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-1")
		first <- err
	}()
	<-pass.entered

	if _, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-2"); !errors.Is(err, ErrPassInFlight) {
		t.Fatalf("second Start returned %v, want ErrPassInFlight", err)
	}
	if got := pass.count(); got != 1 {
		t.Errorf("the pass ran %d times; the second call must not reach the third-party app", got)
	}

	close(pass.release)
	if err := <-first; err != nil {
		t.Fatalf("the first pass failed: %v", err)
	}

	// AND THE GUARD IS RELEASED. A claim that outlived its pass would lock
	// the third-party app out of every later attempt until the process
	// restarted.
	done := newGate(integration.KindSSH)
	close(done.release)
	r2 := NewRunner([]Pass{done}, nil, pinnedNow)
	if _, err := runPass(t, r2, integration.KindSSH, PassInput{}, "a"); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := runPass(t, r2, integration.KindSSH, PassInput{}, "b"); err != nil {
		t.Fatalf("a second pass after the first finished was refused: %v", err)
	}
}

// UNKNOWN IS NOT "SOMEBODY ELSE HOLDS IT". A coordination store that could
// not answer is not evidence of a competing minter, and collapsing the two
// would make a two-second store blip look like a conflict — the single most
// incident-hardened rule in this engine (see internal/coord).
func TestALeaseThatCannotBeReadIsNotReportedAsInFlight(t *testing.T) {
	pass := newGate(integration.KindSSH)
	close(pass.release)
	blip := errors.New("coordination store unreachable")
	r := NewRunner([]Pass{pass}, func(integration.Kind) Duty {
		return func(context.Context) (func(), bool, error) { return nil, false, blip }
	}, pinnedNow)

	_, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-1")
	if errors.Is(err, ErrPassInFlight) {
		t.Fatal("an unreadable lease was reported as a pass already running")
	}
	if !errors.Is(err, blip) {
		t.Fatalf("err = %v, want it to wrap the store's own failure", err)
	}
	if got := pass.count(); got != 0 {
		t.Errorf("the pass ran %d times without holding its lease", got)
	}
}

// A lease another node holds IS in-flight, which is the answer the first test
// exercises in-process and this one over the fleet.
func TestALeaseHeldElsewhereIsInFlight(t *testing.T) {
	pass := newGate(integration.KindSSH)
	close(pass.release)
	r := NewRunner([]Pass{pass}, func(integration.Kind) Duty {
		return func(context.Context) (func(), bool, error) { return nil, false, nil }
	}, pinnedNow)

	if _, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-1"); !errors.Is(err, ErrPassInFlight) {
		t.Fatalf("err = %v, want ErrPassInFlight", err)
	}
	if got := pass.count(); got != 0 {
		t.Errorf("the pass ran %d times while another node held the lease", got)
	}
}

// A third-party app this build cannot provision is refused by name rather
// than reported as a pass that did nothing.
func TestAVendorWithNoPassIsRefused(t *testing.T) {
	r := NewRunner(nil, nil, pinnedNow)
	if _, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-1"); !errors.Is(err, ErrNoPass) {
		t.Fatalf("err = %v, want ErrNoPass", err)
	}
	if r.Serves(integration.KindSSH) {
		t.Error("Serves says a third-party app with no pass is servable")
	}
}

// modulePass is a connection's, which says what module it is of.
type modulePass struct{ *gatePass }

func (modulePass) Module() string { return "tracker" }

func (modulePass) Ingress() integration.Ingress { return integration.IngressEngine }

// A CONNECTION IS CONVERGED LIKE A SURFACE THIS BUILD HAS ITSELF, found when it
// is asked for: the company adds one under a running engine. It never stands in
// for one of the build's own, whatever a document calls it.
func TestARunnerServesTheCompanysConnections(t *testing.T) {
	own, connected := &gatePass{kind: integration.KindSSH}, &gatePass{kind: "tracker"}
	made := false
	r := NewRunner([]Pass{own}, nil, pinnedNow).WithConnections(func(kind integration.Kind) (Pass, bool) {
		return modulePass{connected}, made && (kind == "tracker" || kind == integration.KindSSH)
	})
	if _, err := runPass(t, r, "tracker", PassInput{}, "run-1"); !errors.Is(err, ErrNoPass) {
		t.Errorf("before it was made, its pass says %v, want ErrNoPass", err)
	}
	made = true
	run, err := runPass(t, r, "tracker", PassInput{}, "run-2")
	if err != nil || run.State != RunDone || connected.count() != 1 {
		t.Errorf("it was converged %d times: %+v, %v", connected.count(), run, err)
	}
	if !r.Serves("tracker") || r.Module("tracker") != "tracker" {
		t.Errorf("the runner serves it: %t, for the module %q", r.Serves("tracker"), r.Module("tracker"))
	}
	if _, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-3"); err != nil || own.count() != 1 || connected.count() != 1 {
		t.Errorf("the engine's own was converged %d times, %v", own.count(), err)
	}
	if of := r.Module(integration.KindSSH); of != "" {
		t.Errorf("the engine's own is said to be of the module %q", of)
	}
	if by, own := r.Ingress("tracker"), r.Ingress(integration.KindSSH); by != integration.IngressEngine || own != integration.IngressNone {
		t.Errorf("its address is kept by %q, and SSH's by %q", by, own)
	}
	if r = nil; r.Module("tracker") != "" || r.Ingress(integration.KindSSH) != integration.IngressNone {
		t.Error("no runner names a module, or knows nothing of the engine's own")
	}
}

// A FAILED PASS IS REMEMBERED AS FAILED, with the fault on the run, because
// the screen polls this row after the request that started it has returned.
func TestAFailedPassIsRecordedRatherThanForgotten(t *testing.T) {
	boom := errors.New("third-party app refused")
	pass := &gatePass{kind: integration.KindSSH, err: boom}
	r := NewRunner([]Pass{pass}, nil, pinnedNow)

	run, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-1")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the third-party app's own failure", err)
	}
	if run == nil {
		t.Fatal("a failed pass returned no run, so nothing can be polled for it")
	}
	if run.State != RunFailed {
		t.Errorf("state = %q, want %q", run.State, RunFailed)
	}
	if run.EndedAt == nil {
		t.Error("a finished run carries no end time")
	}
	got, ok := r.Get(integration.KindSSH, "run-1")
	if !ok || got.State != RunFailed {
		t.Error("the failed run is not retrievable by id")
	}
}

// countingDuty is a lease that records how often it was taken and given back.
type countingDuty struct {
	mu       sync.Mutex
	held     int
	released int
}

func (d *countingDuty) duty(integration.Kind) Duty {
	return func(context.Context) (func(), bool, error) {
		d.mu.Lock()
		d.held++
		d.mu.Unlock()
		return func() {
			d.mu.Lock()
			d.released++
			d.mu.Unlock()
		}, true, nil
	}
}

func (d *countingDuty) counts() (int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.held, d.released
}

// THE LEASE IS GIVEN BACK WHEN THE PASS ENDS.
//
// Held to its TTL instead, this lock is indistinguishable from an outage to
// every other caller. The reconcile loop takes the SAME lease for the same
// surface every few seconds, so a five-minute lease kept after a
// three-second pass would refuse every tick on every other node — and refuse
// an operator's next press of the button too.
func TestTheProvisioningLeaseIsGivenBack(t *testing.T) {
	pass := newGate(integration.KindSSH)
	close(pass.release)
	lease := new(countingDuty)
	r := NewRunner([]Pass{pass}, lease.duty, pinnedNow)

	if _, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if held, released := lease.counts(); held != 1 || released != 1 {
		t.Errorf("lease taken %d times and given back %d, want 1 and 1", held, released)
	}
}

// AND GIVEN BACK WHEN THE PASS FAILS, which is when holding it hurts most: a
// surface that just refused is the one an operator retries immediately.
func TestAFailedPassStillGivesTheLeaseBack(t *testing.T) {
	pass := newGate(integration.KindSSH)
	close(pass.release)
	pass.err = errors.New("the vendor refused")
	lease := new(countingDuty)
	r := NewRunner([]Pass{pass}, lease.duty, pinnedNow)

	if _, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-1"); err == nil {
		t.Fatal("a failing pass reported success")
	}
	if _, released := lease.counts(); released != 1 {
		t.Errorf("the lease was given back %d times after a failure, want 1", released)
	}
}

// AND A HOLD GIVES IT BACK TOO. The loop's tick and a disconnect's teardown
// reach the surface through Hold rather than Start, and a lease kept after
// they finish locks a peer out for the full TTL exactly as one kept after a
// pass would.
func TestAHoldGivesTheLeaseBack(t *testing.T) {
	lease := new(countingDuty)
	r := NewRunner([]Pass{newGate(integration.KindSSH)}, lease.duty, pinnedNow)

	_, release, held, err := r.Hold(context.Background(), integration.KindSSH)
	if err != nil || !held {
		t.Fatalf("Hold = (%v, %v), want held", held, err)
	}
	release()
	if got, released := lease.counts(); got != 1 || released != 1 {
		t.Errorf("lease taken %d times and given back %d, want 1 and 1", got, released)
	}
}

// THE FLEET LEASE ALONE DOES NOT STOP TWO WRITERS IN ONE PROCESS.
//
// coord's TryAcquire doubles as a renew for the owner that already holds the
// record, so a loop tick and an operator's button on ONE node are both told
// yes by it — which is what countingDuty reproduces. The in-process claim is
// what refuses the second, and without it the two run the same pass at one
// third-party app: both see a seat with no account, both create one.
func TestAHoldIsRefusedWhileAPassRunsOnThisNode(t *testing.T) {
	pass := newGate(integration.KindSSH)
	r := NewRunner([]Pass{pass}, new(countingDuty).duty, pinnedNow)

	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		_, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-1")
		done <- err
	}()
	<-started
	<-pass.entered

	_, release, held, err := r.Hold(context.Background(), integration.KindSSH)
	switch {
	case err != nil:
		t.Fatalf("Hold reported a fault rather than a busy surface: %v", err)
	case held:
		release()
		t.Fatal("a hold was granted while a pass was writing at the same surface")
	}

	close(pass.release)
	if err := <-done; err != nil {
		t.Fatalf("Start: %v", err)
	}
	// AND THE SURFACE IS FREE AGAIN once the pass ends, or the refusal
	// above would be a deadlock rather than a guard.
	_, release, held, err = r.Hold(context.Background(), integration.KindSSH)
	if err != nil || !held {
		t.Fatalf("Hold after the pass ended = (%v, %v), want held", held, err)
	}
	release()
}

// A LOST LOCAL RACE TAKES NO FLEET LEASE. Claiming the remote one first and
// discovering the local claim second would leave a peer locked out for the
// full TTL by a caller that never wrote anything.
func TestARefusedHoldTakesNoLease(t *testing.T) {
	pass := newGate(integration.KindSSH)
	lease := new(countingDuty)
	r := NewRunner([]Pass{pass}, lease.duty, pinnedNow)

	done := make(chan error, 1)
	go func() {
		_, err := runPass(t, r, integration.KindSSH, PassInput{}, "run-1")
		done <- err
	}()
	<-pass.entered

	// The live pass holds one, so the assertion is that the refused hold
	// took NONE — not that nothing is held at all.
	beforeHeld, beforeReleased := lease.counts()
	if _, _, held, _ := r.Hold(context.Background(), integration.KindSSH); held {
		t.Fatal("a hold was granted while a pass was writing at the same surface")
	}
	afterHeld, afterReleased := lease.counts()
	if afterHeld != beforeHeld || afterReleased != beforeReleased {
		t.Errorf("a refused hold moved the lease counts from (%d held, %d given back) "+
			"to (%d, %d); it reached the store at all",
			beforeHeld, beforeReleased, afterHeld, afterReleased)
	}

	close(pass.release)
	if err := <-done; err != nil {
		t.Fatalf("Start: %v", err)
	}
}

// restingPass is a connection's that rests on another.
type restingPass struct {
	*gatePass
	base integration.Kind
}

func (p restingPass) RestsOn() integration.Kind { return p.base }

// WHAT RESTS ON ONE CONNECTION IS HELD ONE AT A TIME, that one among them, on this node and
// in the fleet: two of them may share an account at the vendor. Whoever is refused has
// given back what it took.
func TestWhatRestsOnOneConnectionIsHeldTogether(t *testing.T) {
	passes := map[integration.Kind]Pass{
		"suite": newGate("suite"), "mail": restingPass{newGate("mail"), "suite"}, "ads": restingPass{newGate("ads"), "suite"},
		"another": newGate("another"),
	}
	var elsewhere integration.Kind // what another node holds
	leases := map[integration.Kind]int{}
	duty := func(kind integration.Kind) Duty {
		return func(context.Context) (func(), bool, error) {
			if kind == elsewhere {
				return nil, false, nil
			}
			leases[kind]++
			return func() { leases[kind]-- }, true, nil
		}
	}
	r := NewRunner(nil, duty, pinnedNow).WithConnections(func(kind integration.Kind) (Pass, bool) {
		pass, ok := passes[kind]
		return pass, ok
	})
	hold := func(kind integration.Kind) (func(), bool) {
		t.Helper()
		_, release, held, err := r.Hold(t.Context(), kind)
		if err != nil {
			t.Fatal(err)
		}
		return release, held
	}
	for _, first := range []integration.Kind{"suite", "mail"} {
		release, held := hold(first)
		if !held || leases["suite"] != 1 || leases[first] != 1 {
			t.Fatalf("%s is held: %t, with the leases %v", first, held, leases)
		}
		for _, second := range []integration.Kind{"suite", "mail", "ads"} {
			if _, held := hold(second); held {
				t.Errorf("%s is held beside %s", second, first)
			}
		}
		if free, held := hold("another"); held {
			free()
		} else {
			t.Errorf("what rests on nothing waits for %s", first)
		}
		release()
	}
	elsewhere = "suite"
	if _, held := hold("ads"); held {
		t.Error("a product is held while another node holds its module")
	}
	for kind, taken := range leases {
		if taken != 0 {
			t.Errorf("the lease of %s is still held %d times", kind, taken)
		}
	}
	elsewhere = ""
	if release, held := hold("ads"); held {
		release()
	} else {
		t.Error("what was refused once is never held again")
	}
}

// visited is a surface as the loop visits it.
type visited struct {
	kind integration.Kind
	pass func(context.Context) error
}

func (v visited) Kind() integration.Kind { return v.kind }

func (v visited) Reconcile(ctx context.Context) ([]integration.Finding, error) {
	return nil, v.pass(ctx)
}

// THE LOOP'S OWN VISITS NEVER TURN EACH OTHER AWAY AT THIS GUARD: what rests on one
// connection is visited in one place, so one sweep sees to all of it, that connection first,
// and beside whatever rests on nothing.
//
// Mutation: give each connection a place of its own in the loop, and this goes red.
func TestTheLoopVisitsWhatRestsOnOneConnectionInOneSweep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rests := map[integration.Kind]integration.Kind{"ads": "suite", "docs": "suite", "mail": "suite"}
		r := NewRunner(nil, nil, nil).WithConnections(func(kind integration.Kind) (Pass, bool) {
			return restingPass{&gatePass{kind: kind}, rests[kind]}, true
		})
		store, err := integration.NewCoordStore(memory.NewFleet())
		if err != nil {
			t.Fatal(err)
		}
		var (
			mu    sync.Mutex
			order []integration.Kind
			met   = make(chan struct{})
		)
		pass := func(kind integration.Kind) func(context.Context) error {
			return func(ctx context.Context) error {
				switch kind {
				case "suite":
					close(met)
				case "another":
					select {
					case <-met:
					case <-ctx.Done():
						t.Error("what rests on nothing was not visited beside the rest")
					}
					return nil
				}
				mu.Lock()
				defer mu.Unlock()
				order = append(order, kind)
				return nil
			}
		}
		w, err := integration.New(integration.Options{
			Store: store, Guard: r.Hold,
			Connections: func([]integration.State) (out []integration.Registration) {
				for _, kind := range []integration.Kind{"ads", "another", "docs", "mail", "suite"} {
					out = append(out, integration.Registration{
						Reconciler: visited{kind, pass(kind)}, Module: "app", RestsOn: rests[kind],
					})
				}
				return out
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		w.Tick(t.Context())
		if want := []integration.Kind{"suite", "ads", "docs", "mail"}; !slices.Equal(order, want) {
			t.Errorf("one sweep visited %v, want %v", order, want)
		}
	})
}

// THE PASS MUST FINISH INSIDE THE LEASE THAT PROTECTS IT.
//
// The lease is taken once and never renewed, so a pass allowed to outlive it
// would go on creating accounts at a third-party app with nothing left
// excluding a peer — two nodes creating an identity for one seat, which no
// later pass can detect or repair. That is the entire argument for a deadline,
// and it holds only while these two numbers stand in this relationship.
//
// Pinned rather than remembered: they were in two packages, one of which did
// not apply a deadline at all, and nothing anywhere compared them.
func TestThePassDeadlineFitsInsideTheLease(t *testing.T) {
	t.Parallel()
	if PassDeadline >= LeaseTTL {
		t.Fatalf("PassDeadline is %s against a LeaseTTL of %s, so a pass that "+
			"runs to its deadline is writing at a third-party app with no lease "+
			"left to exclude a peer", PassDeadline, LeaseTTL)
	}
	if RecordDeadline <= 0 {
		t.Fatalf("RecordDeadline is %s, so the write that records a pass has no "+
			"room inside the lease the pass ran under", RecordDeadline)
	}
}

// AND THE HOLD IS WHAT APPLIES IT, so no caller can forget.
//
// The deadline used to be the caller's to remember, and one of the two callers
// did not: every reconcile-loop pass ran unbounded against a lease it could
// outlive, while the dashboard's identical pass had been bounded for exactly
// this reason since the day it was written.
func TestAHoldBoundsTheWorkItAdmits(t *testing.T) {
	t.Parallel()
	r := NewRunner([]Pass{&gatePass{kind: integration.KindSSH}}, nil, nil)

	ctx, release, held, err := r.Hold(context.Background(), integration.KindSSH)
	if err != nil || !held {
		t.Fatalf("Hold: held=%v err=%v", held, err)
	}
	defer release()

	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("the context a hold returns carries no deadline, so a pass can " +
			"outlive the lease protecting it")
	}
	if left := time.Until(deadline); left > PassDeadline {
		t.Fatalf("the deadline is %s away, which is more than PassDeadline (%s)",
			left, PassDeadline)
	}
}

// A HOLD DERIVES FROM THE CALLER'S CONTEXT rather than replacing it.
//
// Detaching here instead would look like a tidier place for it and break two
// things at once: the shared certification suite drives a pass with an
// already-cancelled context and requires a fault rather than a clean report,
// and the reconcile loop's Stop would no longer reach a pass in flight.
func TestAHoldStillCarriesTheCallersCancellation(t *testing.T) {
	t.Parallel()
	r := NewRunner([]Pass{&gatePass{kind: integration.KindSSH}}, nil, nil)

	parent, cancel := context.WithCancel(context.Background())
	ctx, release, held, err := r.Hold(parent, integration.KindSSH)
	if err != nil || !held {
		t.Fatalf("Hold: held=%v err=%v", held, err)
	}
	defer release()

	cancel()
	if ctx.Err() == nil {
		t.Fatal("cancelling the caller's context did not reach the pass, so a " +
			"stopping worker cannot stop the work it started")
	}
}

// A NIL RUNNER IS STILL BOUNDED. It holds no lease — but a pass behind it
// still reads a third-party app, and a read that never returns wedges the loop
// just as thoroughly as one that outlived a lease would.
func TestANilRunnerStillBoundsThePass(t *testing.T) {
	t.Parallel()
	var r *Runner

	ctx, release, held, err := r.Hold(context.Background(), integration.KindSSH)
	if err != nil || !held {
		t.Fatalf("Hold on a nil runner: held=%v err=%v", held, err)
	}
	defer release()

	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("a nil runner runs its passes unbounded")
	}
}

// A PASS WHOSE DEADLINE IS ALREADY SPENT IS A FAULT, NOT A CLEAN REPORT.
//
// The dashboard's pass runs detached from the HTTP request, so what expires
// its context is [PassDeadline] rather than a closing tab — and a pass started
// on a spent one is running against a lease about to lapse. Worse, several
// third-party apps conclude from the company document before their first
// network call, so they would answer with no findings and no error, which the
// fold records as a READY integration nobody actually looked at.
//
// The reconcile loop's half of this rule lives in engine.passConverger; this
// is the dashboard's, and until it existed the loop had a guard the dashboard
// did not.
func TestAPassOnASpentContextIsAFault(t *testing.T) {
	t.Parallel()
	pass := &gatePass{kind: integration.KindSSH}
	r := NewRunner([]Pass{pass}, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	run, err := r.Execute(ctx, integration.KindSSH, PassInput{}, "run-1")
	if err == nil {
		t.Fatalf("a pass on a dead context reported %+v with no error, which "+
			"the fold records as ready", run)
	}
	if pass.count() != 0 {
		t.Fatalf("the pass ran %d times on a dead context", pass.count())
	}
}

// A PASS NAMES THE KEY IT WAS HANDED, and an empty one is the key of a
// deployment with no public listener — what the zero config.API answers, and
// the only deployment a caller holding no Tier A file can describe. Held
// against config.API itself in both directions, so the default cannot drift
// from the accessor every caller holding a Tier A reads.
func TestBaseKeyIsTheKeyHandedOrTheOneWithNoPublicListener(t *testing.T) {
	t.Parallel()
	var none config.API
	if got := BaseKey(""); got != none.WebhookBaseKey() {
		t.Errorf("BaseKey(\"\") = %q, want %q, the key of a deployment with no "+
			"public listener", got, none.WebhookBaseKey())
	}
	public := config.API{Public: config.APIPublic{Port: 8443}}
	if got := BaseKey(public.WebhookBaseKey()); got != "api.public.external_url" {
		t.Errorf("BaseKey(%q) = %q: a key handed over was replaced",
			public.WebhookBaseKey(), got)
	}
}

// told is a pass that finds what it is told to.
type told struct {
	kind  integration.Kind
	found []integration.Finding
	err   error
}

func (p *told) Kind() integration.Kind { return p.kind }

func (p *told) Run(context.Context, PassInput) ([]integration.Finding, error) { return p.found, p.err }

// remembered is what the runner's memory of kind says, newest first: each run's id,
// its cause and how many things it found.
func remembered(r *Runner, kind integration.Kind) []string {
	var out []string
	for _, run := range r.Recent(kind) {
		out = append(out, fmt.Sprintf("%s %s %s %d", run.ID, run.Cause, run.State, len(run.Findings)))
	}
	return out
}

// THE LOOP'S PASSES ARE REMEMBERED BESIDE A PERSON'S, and its pass that found what
// its last one did takes that one's row: ten rows are ten changes. A person's has a
// row of its own, whatever it found, and so has the loop's first after it.
//
// Mutations: remember no pass of the loop's; give each a row; let the loop's take a
// person's row; let a person's take the loop's.
func TestTheLoopsPassTakesTheRowOfItsLastOneThatFoundTheSame(t *testing.T) {
	t.Parallel()
	now := pinnedNow()
	pass := &told{kind: "desk"}
	r := NewRunner([]Pass{pass}, nil, func() time.Time { now = now.Add(time.Second); return now })
	missing := []integration.Finding{{Kind: integration.FindingIngressBlocked, Detail: "no webhook"}}
	other := []integration.Finding{{Kind: integration.FindingIngressBlocked, Detail: "a webhook that points elsewhere"}}
	loop := func(id string, found []integration.Finding, err error) {
		t.Helper()
		pass.found, pass.err = found, err
		if got, gone := r.Converge(t.Context(), pass, PassInput{By: iam.Actor{Name: "reconcile loop"}}, id); !errors.Is(gone, err) || len(got) != len(found) {
			t.Fatalf("Converge = %v, %v, want what the pass found", got, gone)
		}
	}
	person := func(id string, cause Cause, found []integration.Finding) {
		t.Helper()
		pass.found, pass.err = found, nil
		if _, err := runPass(t, r, "desk", PassInput{Cause: cause, By: iam.Actor{Name: "jane"}}, id); err != nil {
			t.Fatal(err)
		}
	}
	refused := errors.New("the app refused this pass")

	// WHAT WAS MADE AT ONCE READS AS MADE AT ONCE, however often it is looked at
	// after: the row has the last look's times, and says since when it has been so.
	person("save", CauseSave, missing)
	loop("l1", nil, nil)
	first := r.Recent("desk")[0]
	if first.Since != nil {
		t.Errorf("one pass alone in its row says it has been so since %v", first.Since)
	}
	for _, id := range []string{"l2", "l3"} {
		loop(id, nil, nil)
		again := r.Recent("desk")[0]
		if !again.EndedAt.Equal(now) || !again.StartedAt.Equal(now.Add(-time.Second)) {
			t.Errorf("after %s the row reads %v to %v, want the last one's times, up to %v", id, again.StartedAt, again.EndedAt, now)
		}
		if again.Since == nil || !again.Since.Equal(first.StartedAt) {
			t.Errorf("after %s the row says it has been so since %v, want %v", id, again.Since, first.StartedAt)
		}
	}
	person("check", CauseCheck, nil)
	person("again", CauseCheck, nil)
	loop("l4", nil, nil)
	loop("l5", missing, nil)
	loop("l6", other, nil)
	loop("l7", nil, refused)
	loop("l8", nil, refused)
	loop("l9", nil, errors.New("the app is down"))

	want := []string{
		"l9 loop failed 0", "l7 loop failed 0", "l6 loop done 1", "l5 loop done 1", "l4 loop done 0",
		"again check done 0", "check check done 0", "l1 loop done 0", "save save done 1",
	}
	if got := remembered(r, "desk"); !slices.Equal(got, want) {
		t.Errorf("the runner remembers\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, run := range r.Recent("desk") {
		if shared := run.ID == "l1" || run.ID == "l7"; shared != (run.Since != nil) {
			t.Errorf("%s says it has been so since %v; only l1 and l7 share their rows", run.ID, run.Since)
		}
		if by := map[bool]string{false: "jane"}[run.Cause == CauseLoop]; run.By != by {
			t.Errorf("%s says it was started by %q, want %q", run.ID, run.By, by)
		}
	}

	// A LOOK AT A CONNECTION THAT IS GONE is no pass over it.
	loop("gone", nil, fmt.Errorf("desk: %w", integration.ErrNotConfigured))
	if got := remembered(r, "desk"); !slices.Equal(got, want) {
		t.Errorf("a pass that had nothing to look at is remembered: %v", got)
	}
}

// EACH CONNECTION HAS TEN OF ITS OWN: one that changes all the time pushes out none of
// another's.
//
// Mutation: bound them all together, or not at all.
func TestEachConnectionKeepsItsOwnLastTenPasses(t *testing.T) {
	t.Parallel()
	quiet, busy := &told{kind: "quiet"}, &told{kind: "busy"}
	r := NewRunner([]Pass{quiet, busy}, nil, pinnedNow)
	if _, err := runPass(t, r, "quiet", PassInput{Cause: CauseSave}, "kept"); err != nil {
		t.Fatal(err)
	}
	for n := range 5 * maxRuns {
		busy.found = []integration.Finding{{Kind: integration.FindingIngressBlocked, Detail: strconv.Itoa(n)}}
		if _, err := r.Converge(t.Context(), busy, PassInput{}, strconv.Itoa(n)); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := r.Get("quiet", "kept"); !ok {
		t.Error("one connection's passes pushed out another's")
	}
	runs := r.Recent("busy")
	if len(runs) != maxRuns || runs[0].ID != strconv.Itoa(5*maxRuns-1) || runs[maxRuns-1].ID != strconv.Itoa(4*maxRuns) {
		t.Errorf("the runner remembers %v, want the last %d", remembered(r, "busy"), maxRuns)
	}
	if _, ok := r.Get("quiet", runs[0].ID); ok {
		t.Error("a pass is answered for a connection it was not of")
	}
}

// A RUN THAT IS READ IS A COPY: the pass goes on while a reader's answer is written.
//
// Mutation: hand out the runner's own.
func TestAReadOfARunningPassStaysAsItWasRead(t *testing.T) {
	t.Parallel()
	gate := newGate("desk")
	r := NewRunner(nil, nil, pinnedNow)
	done := make(chan error, 1)
	go func() {
		_, err := r.Converge(t.Context(), gate, PassInput{}, "one")
		done <- err
	}()
	<-gate.entered
	read := r.Recent("desk")
	if len(read) != 1 || read[0].State != RunRunning {
		t.Fatalf("while it runs, the runner says %v", read)
	}
	close(gate.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if read[0].State != RunRunning || read[0].EndedAt != nil {
		t.Errorf("what was read changed to %v", read[0])
	}
	if now, ok := r.Get("desk", "one"); !ok || now.State != RunDone {
		t.Errorf("once it ended, the runner says %v", now)
	}
}

// NO RUNNER REMEMBERS NOTHING, AND THE PASS RUNS.
func TestTheLoopsPassRunsWithNoRunner(t *testing.T) {
	t.Parallel()
	var r *Runner
	pass := &told{kind: "desk", found: []integration.Finding{{Kind: integration.FindingIngressBlocked}}}
	if found, err := r.Converge(t.Context(), pass, PassInput{}, "one"); err != nil || len(found) != 1 {
		t.Errorf("Converge = %v, %v", found, err)
	}
}

// ONE FAULT READS THE SAME in the status and in the record of the pass that met it, with
// the fault itself beside it; one nobody has words for has none in either.
// Mutation: fill a run's sentence from the fault's own text, or leave it out.
func TestARunSaysOfAFaultWhatTheStatusSays(t *testing.T) {
	t.Parallel()
	refused := errors.New(`Post "http://127.0.0.1:4100/v1/look": connection refused`)
	for name, tc := range map[string]struct {
		err  error
		says string
	}{
		"one somebody has words for": {says: "Acme Desk could not be reached.",
			err: fmt.Errorf("engine: desk: %w", &integration.Plain{Says: "Acme Desk could not be reached.", Err: refused})},
		"one nobody has words for": {err: refused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pass := &told{kind: "desk", err: tc.err}
			r := NewRunner([]Pass{pass}, nil, nil)
			if _, err := r.Converge(t.Context(), pass, PassInput{}, "one"); !errors.Is(err, refused) {
				t.Fatalf("Converge = %v", err)
			}
			state, _ := integration.Observe(integration.State{}, "desk", nil, tc.err, time.Now().UTC())
			runs := r.Recent("desk")
			if len(runs) != 1 || runs[0].Problem != tc.says || runs[0].Error != tc.err.Error() {
				t.Fatalf("the runs are %+v, want one that says %q", runs, tc.says)
			}
			if state.LastProblem != runs[0].Problem {
				t.Errorf("the status says %q, the run %q", state.LastProblem, runs[0].Problem)
			}
		})
	}
}
