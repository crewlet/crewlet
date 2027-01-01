package integration

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/provision"
)

var log = logging.Get("integration")

// Interval is how often the loop wakes to see what is due.
//
// Fifteen seconds, the FINEST CADENCE [Schedule] can ask for
// ([Schedule.AdminBase]): a slower tick would make the shortest wait a lie.
// It is also the control plane's reconcile poll interval. A tick with nothing
// due is one duty claim and a read of the activation pointer plus one status
// row per node, with nothing fetched from a third-party app.
const Interval = 15 * time.Second

// WakeSettle is how long a config apply waits before the tick it brings
// forward runs.
//
// A COALESCING WINDOW. One action is routinely several applies, each marking the
// loop stale; ticking per apply would query the third-party apps once for each
// within one Save.
//
// It is also the floor under a pass that writes the document on every run:
// that marks the loop stale from inside its own tick, so with no window the
// loop would spin against the app. A pass is expected to converge
// ([Worker.MarkStale] says why), but the failure must stay survivable.
const WakeSettle = 750 * time.Millisecond

// AtOnce is how many surfaces the loop visits at one time.
//
// ONE APP THAT DOES NOT ANSWER HOLDS ITS OWN PLACE, for as long as its pass may take
// (setup.PassDeadline), and no other's look. Four of the eight program runs a node has at
// once (internal/module/host), so that the passes leave the agents' messages and tools theirs.
const AtOnce = 4

// Reconciler is one surface's convergence step.
//
// Level triggered: asked what the world looks like now, since an event can be
// lost or arrive twice. It runs unattended, so it:
//   - MUST be idempotent.
//   - MUST NOT rotate a credential that still works: an app serves a token
//     once, and minting every pass revokes what running agents use. Check the
//     sink (provision.TokenSink.Value). Rotation is an operator gesture.
//   - MUST NOT delete anything a seat's departure implies (an operator flag).
//   - MUST NOT WRITE when nothing changed (integrationtest's "a converged
//     pass writes nothing"), though it reads enough to KNOW that; the settled
//     interval is sized against it: see [DefaultSchedule].
type Reconciler interface {
	// Kind names the surface this converges.
	Kind() Kind

	// Reconcile brings the surface in line with the company and reports
	// what it found.
	//
	// The two return values are different KINDS of answer and must not be
	// collapsed. Findings are statements about the operator's world, which
	// the loop classifies and reports. An error is the engine or the third-party app
	// failing to look at that world at all, which the loop records as a
	// fault and retries.
	//
	// [ErrNotConfigured] is the third answer, and it is neither of those.
	Reconcile(ctx context.Context) ([]Finding, error)
}

// Paced is a [Reconciler] whose surface holds something that lapses on a
// clock, such as an agent's grant with an expiry: it names when the next pass
// is due at the latest, so the lapse is taken then rather than on the settled
// interval. Zero is nothing due.
type Paced interface {
	DueBy(now time.Time) time.Time
}

// nextAttempt is when a surface is due again, sooner where its reconciler names a
// lapse before its cadence's wait is over ([Paced]).
func nextAttempt(r Reconciler, now time.Time, wait time.Duration) time.Time {
	if paced, ok := r.(Paced); ok {
		return DueAt(now, wait, paced.DueBy(now))
	}
	return now.Add(wait)
}

// DueAt is when a surface is due again: after wait, or at lapse where that is sooner,
// never in the past. The zero lapse is nothing that lapses.
func DueAt(now time.Time, wait time.Duration, lapse time.Time) time.Time {
	next := now.Add(wait)
	switch {
	case lapse.IsZero() || lapse.After(next):
		return next
	case lapse.Before(now):
		return now
	}
	return lapse
}

// ErrNotConfigured reports a surface whose block has left the company.
//
// # Why a sentinel rather than a registration the apply rebuilds
//
// The company document is edited live, so configured surfaces move under a
// running loop. Rebuilding the worker on every apply would drop its fleet
// singleton lease on an unrelated config change and hand a peer the duty
// until the TTL lapses.
//
// So registration is static, every reconciler reads the LIVE config on each
// pass, and one that finds its own block gone says so. The loop then forgets
// its status.
var ErrNotConfigured = errors.New("integration: this surface is not configured")

// ErrDisconnectUnavailable reports a node that cannot complete a disconnect
// RIGHT NOW, as distinct from one that failed to.
//
// The loop is armed when the engine is constructed, and the surface a
// disconnect removes a block through is installed later, when the API is
// wired. A tick in that window must leave the row exactly as it found it: a
// recorded attempt would back the retry off for the node that is about to be
// able to do it, and a recorded fault would put an error on the screen for a
// disconnect that is simply early.
var ErrDisconnectUnavailable = errors.New("integration: this node cannot complete a disconnect yet")

// ErrBlockNotRemoved reports a disconnect whose last step, the revision that
// removes the integration from the company document, was refused, or would be:
// a connection that others rest on is not torn down first to find that out.
//
// A DIFFERENT FAILURE FROM THE VENDOR'S, and said as one: nothing at the
// third-party app is in the way, so "the vendor has not let the disconnect
// finish" would send a person to look in the wrong place. What refused it is
// the company's own settings, and the error beneath names the setting.
var ErrBlockNotRemoved = errors.New("integration: the company's settings refused the change that removes this integration")

// Guard is the ONE claim every writer at one surface passes through, and the
// bound on the work it admits. The worker takes it, not the reconciler: freed
// when the pass returns, it would leave the status write outside, and a tick
// folding a stale row could overwrite an operator's disconnect.
//
// Three-valued: held false is knowledge (somebody else is writing, and two at
// once is one creating the account another deletes); an error is a failure to
// look, not a statement that the surface is idle.
//
// The returned context carries the pass deadline and must DERIVE from ctx, so
// a stopping worker reaches the reconciler. release is non-nil exactly when
// held. A nil Guard is unguarded.
type Guard func(ctx context.Context, kind Kind) (
	bounded context.Context, release func(), held bool, err error)

// AdmitsFunc reports whether this node's configuration is current enough to
// converge a third-party app.
//
// On a shed or stuck node the LIVE company document is an epoch the fleet has
// replaced; converging an app to it undoes the current revision.
//
// Asked here, not folded into the shared worker-duty helper, which would gate
// every fleet singleton: roles and posture come from subsystems that do not
// consult each other, so an ingress+workers fleet whose worker node fails one
// apply would run NO singleton with /ready green. Gated here, a shedding node
// declines this one duty and a peer takes it. Nil admits.
type AdmitsFunc func() bool

// kind is the surface a registration is for, in its reconciler's own answer: one
// that disagreed with a kind written beside it would converge one surface under
// another's status row.
func (r Registration) kind() Kind { return r.Reconciler.Kind() }

// Disconnector removes a surface: what it holds at the third-party app, and then its
// block in the company document.
//
// ONE CALL FOR BOTH, and the ORDER inside it is the whole reason this is a
// single seam rather than two. The block holds the credential the third-party app
// teardown authenticates with, so removing it first strands whatever the
// third-party app still has. A caller holding two seams could do them the wrong way
// round; one cannot.
//
// The implementation lives where config writes do. This package knows only
// that the surface is gone when it returns nil.
type Disconnector interface {
	// Disconnect removes what this surface holds and then its block.
	//
	// An error leaves everything in place and the surface disconnecting,
	// so it is retried. Every step must be safe to repeat.
	Disconnect(ctx context.Context, req TeardownRequest) (provision.Removed, error)
}

// TeardownRequest is what a disconnect was asked to do, as its row records it.
type TeardownRequest struct {
	// RemoveSeats is [State.RemoveSeats]: whether the accounts go too.
	RemoveSeats bool

	// By is who asked ([State.RequestedBy]), and every write the teardown
	// makes is recorded under them.
	By iam.Actor

	// Stands is nil while the disconnect is still asked for, and [ErrMoved]
	// once the connection it was asked of ended another way (somebody
	// disconnected it anyway): what stands under its name since is not its to
	// take away. A request with none is of a caller that holds the only word.
	Stands func(context.Context) error
}

// Still asks Stands.
func (r TeardownRequest) Still(ctx context.Context) error {
	if r.Stands == nil {
		return nil
	}
	return r.Stands(ctx)
}

// Registration is one reconciler and what is specific to its cadence.
type Registration struct {
	Reconciler Reconciler

	// Disconnector removes this surface, or nil for a build that cannot.
	//
	// OPTIONAL because the loop must keep running for every other surface
	// on a node that cannot tear one down: a fleet whose passes are not
	// wired still reconciles, and a disconnect asked for there waits for
	// a node that can rather than failing the tick.
	Disconnector Disconnector

	// Module names the installed module a connection is to, for a surface
	// that comes from [Options.Connections]. Its row carries it, so the row is
	// known for a connection's once the connection is gone ([State.Module]).
	Module string

	// Ingress says who keeps that connection's address current. Empty is a module
	// that can't be read now, and its row keeps the address it has.
	Ingress Ingress

	// RestsOn is the surface this one comes after and is never visited beside, "" for
	// none: what a module's product rests on, whose guard its visit takes too.
	RestsOn Kind
}

// row is the surface whose row r is visited in ([Worker.sweep]).
func (r Registration) row() Kind { return cmp.Or(r.RestsOn, r.kind()) }

// ingress is who keeps the address of the surface r is for: nobody where the
// surface is this build's own, since none of those has one.
func (r Registration) ingress() Ingress {
	if r.Module != "" {
		return r.Ingress
	}
	return IngressNone
}

// DutyFunc claims the single-owner reconcile duty for one tick.
//
// Nil means "no fleet", as in an engine that a case builds: there is nobody to
// be a singleton among. That is NOT the same as a node whose roles exclude
// worker duties, which must refuse rather than assume ownership.
type DutyFunc func(ctx context.Context) (bool, error)

// Options builds a [Worker].
type Options struct {
	// Registrations are the surfaces to converge. A kind registered twice
	// is refused by [New]: two reconcilers for one surface would each
	// overwrite the other's state every tick, and the last writer would
	// decide what an operator sees.
	Registrations []Registration

	// Connections are the company's connections to installed modules, and
	// every one a recorded row is of although the document has it no longer:
	// that one's pass answers [ErrNotConfigured], which forgets the row, or
	// its disconnect finishes.
	//
	// ASKED ON EVERY TICK, unlike Registrations: which modules a company
	// installed and connected changes under a running loop. Nil is none.
	Connections func(recorded []State) []Registration

	Store    Store
	Schedule Schedule

	// ClaimDuty gates each tick on holding the fleet's reconcile duty.
	ClaimDuty DutyFunc

	// Guard serializes every writer at one surface and bounds the pass. See
	// [Guard]; nil runs the loop unguarded.
	Guard Guard

	// Admits gates the tick on this node's config posture, BEFORE the duty
	// is claimed so a shedding node's lease lapses and a peer can take it.
	// See [AdmitsFunc]; nil admits.
	Admits AdmitsFunc

	// Interval overrides [Interval]. Zero takes it.
	Interval time.Duration

	// WakeSettle overrides [WakeSettle], the window a config apply's tick
	// waits out first. Zero takes it; a test shrinks it so a suite that
	// exercises the wake does not spend its life in timers.
	WakeSettle time.Duration

	// Endpoint reports the public base URL third-party apps reach this
	// deployment on, as the applied revision holds it right now.
	//
	// STAMPED ON EVERY ROW A PASS WRITES, so a later read can tell the
	// address a surface was registered against from the one in force. Nil
	// leaves the field empty, which reads as "not recorded" and never as
	// "moved".
	Endpoint func() string

	// SettledInterval is how long a CONVERGED surface is trusted before it
	// is read back, as the applied revision holds it right now.
	//
	// READ FRESH ON EVERY PASS, not folded into [Options.Schedule]: the
	// document is edited live, and a captured value would make an operator
	// who shortened the interval wait out the OLD one, the very wait they
	// meant to shorten.
	//
	// It overrides [Schedule.Settled] only: the other waits are retries of
	// something known wrong and their cost does not scale with the company.
	// Nil, or a non-positive value, takes the Schedule's own.
	SettledInterval func() time.Duration

	// Now is the clock, for tests. Nil is time.Now.
	Now func() time.Time

	// Spread scatters a computed wait, so surfaces that settled together do
	// not stay together. Nil is [spreadWait]; a test pins it to identity so
	// it can assert an exact instant.
	Spread func(time.Duration) time.Duration
}

// Worker runs the registered reconcilers against whatever is due.
//
// # A fleet singleton, and for a sharper reason than the retention sweep's
//
// The sweep is a singleton because N nodes doing idempotent range deletes is
// N times the writes for one table's benefit. Here it is correctness: two
// nodes reconciling one surface at the same moment both read a third-party app that
// has no account for a seat, and both create one. The third-party app ends up with two
// identities for one agent and the engine records whichever wrote last, which
// is not a state any later pass can detect or repair.
type Worker struct {
	surfaces    []Registration
	connections func(recorded []State) []Registration
	store       Store
	schedule    Schedule
	claim       DutyFunc
	guard       Guard
	admits      AdmitsFunc
	endpoint    func() string
	settled     func() time.Duration
	interval    time.Duration
	spread      func(time.Duration) time.Duration
	settle      time.Duration
	now         func() time.Time

	// wake carries a config apply to the loop, so the tick that
	// reconsiders comes now rather than at the end of the cadence. Buffered
	// by one and never blocked on: a queued wake and two queued wakes are
	// the same tick. See [Worker.MarkStale].
	wake chan struct{}

	mu      sync.Mutex
	stop    context.CancelFunc
	stopped chan struct{}

	// unconfigured is every surface whose last pass said the company has no
	// block for it.
	//
	// IN MEMORY AND NOT A ROW: the absence of a row is what [Observe]'s
	// `forget` means, and a row would put every unconfigured vendor on an
	// operator's screen. But forgetting also un-paced it (no row, so a zero
	// [State] whose NextAttemptAt is past), and a company configuring none
	// reconciled all of them every interval.
	//
	// Cleared by `stale`, the one thing that can change the answer: a surface
	// becomes configured by a document edit, and an apply marks the loop stale.
	unconfigured sync.Map

	// stale is set when the document every recorded conclusion was drawn
	// from has been replaced, so the next tick reconsiders every surface
	// whatever its cadence says. See [Worker.MarkStale].
	stale atomic.Bool

	// owed holds the surfaces a sweep was to look at and did not: another writer
	// was at work there, or this worker still was. The next one looks at them
	// whatever their cadence. See [Worker.takeOwed].
	owed sync.Map

	// places bounds the rows at work ([AtOnce]), visits counts them, and visiting
	// holds what each one rests on and its surfaces, so no sweep begins a visit
	// beside them.
	places   chan struct{}
	visits   sync.WaitGroup
	visiting sync.Map

	// claiming has one claim of the duty made at a time: two would race to renew
	// one lease, and the later could read as the duty lost.
	claiming sync.Mutex

	// shed remembers that the last tick was declined on posture, so the
	// refusal is logged on the TRANSITION rather than every fifteen seconds
	// for as long as a node stays behind. A silent refusal is what makes a
	// stalled loop indistinguishable from a converged one, which is the
	// failure this whole subsystem exists to remove — so it is logged once
	// going in and once coming out, and never in between.
	shed atomic.Bool
}

// MarkStale says the company configuration has changed, so what the loop last
// concluded was drawn from a document that is no longer current.
//
// THE CADENCE IS FOR A THIRD-PARTY APP, NOT FOR A DOCUMENT. A settled surface
// is asked again in minutes, wrong once the answer changes HERE: an operator
// who installs an agent's app is redirected to a card still holding the old
// finding ("this agent has no app of its own").
//
// In memory, not written through the store: every node sees the apply and
// only the one holding the duty acts on it. A pass this triggers may itself
// write the document (adopting an installation) and mark the loop stale
// again; it converges, as the second pass writes nothing.
func (w *Worker) MarkStale() {
	if w == nil {
		return
	}
	w.stale.Store(true)
	// AND THE TICK COMES FORWARD, which is the half the flag alone cannot
	// do. Marked and left to the cadence, the promise is only that the
	// NEXT tick reconsiders: an operator who just pressed Save watched a
	// card describe the configuration they had replaced for as long as the
	// interval had left to run, and read it as the save not working.
	//
	// Never blocking, on a channel that may be nil on a Worker a test
	// built by hand: a send that is not ready takes the default, and the
	// flag above is what the ordinary tick reads anyway.
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// takeOwed reports whether this surface is owed a look, and clears it: left set,
// every later tick would ignore its cadence for ever.
func (w *Worker) takeOwed(kind Kind) bool {
	_, found := w.owed.LoadAndDelete(kind)
	return found
}

// New builds the worker, refusing a registration set it could not run.
func New(opts Options) (*Worker, error) {
	seen := map[Kind]bool{}
	surfaces := slices.Clone(opts.Registrations)
	for _, reg := range surfaces {
		if reg.Reconciler == nil {
			return nil, errors.New(
				"integration: a registration has no reconciler, so nothing says which " +
					"surface it is for; give Registration.Reconciler that surface's pass")
		}
		kind := reg.kind()
		if !kind.Valid() {
			return nil, fmt.Errorf(
				"integration: %q is not a surface this build converges; "+
					"add it to integration.Kinds or drop the registration", kind)
		}
		if seen[kind] {
			return nil, fmt.Errorf(
				"integration: %s is registered twice; two reconcilers for one "+
					"surface would each overwrite the other's status", kind)
		}
		seen[kind] = true
	}
	if opts.Store == nil && (len(surfaces) > 0 || opts.Connections != nil) {
		return nil, errors.New(
			"integration: reconcilers are registered but there is nowhere to " +
				"record what they find; give Options.Store a coordination store")
	}

	interval := opts.Interval
	if interval <= 0 {
		interval = Interval
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	settle := opts.WakeSettle
	if settle <= 0 {
		settle = WakeSettle
	}
	spread := opts.Spread
	if spread == nil {
		spread = spreadWait
	}
	return &Worker{
		surfaces: surfaces, connections: opts.Connections, store: opts.Store,
		schedule: opts.Schedule.WithDefaults(), claim: opts.ClaimDuty,
		guard:    opts.Guard,
		admits:   opts.Admits,
		endpoint: opts.Endpoint,
		settled:  opts.SettledInterval,
		interval: interval, settle: settle, now: now, spread: spread,
		wake: make(chan struct{}, 1), places: make(chan struct{}, AtOnce),
	}, nil
}

// Start runs the loop until Stop, or until ctx is done.
func (w *Worker) Start(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stop != nil {
		return
	}
	if len(w.surfaces) == 0 && w.connections == nil {
		log.InfoContext(ctx, "integration_reconciler_idle",
			"detail", "no integration in this company declares provisioning")
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	w.stop = cancel
	w.stopped = make(chan struct{})
	go w.run(ctx, w.stopped)
}

// Stop ends the loop, waiting for the visits at work.
func (w *Worker) Stop() {
	w.mu.Lock()
	stop, stopped := w.stop, w.stopped
	w.stop, w.stopped = nil, nil
	w.mu.Unlock()
	if stop == nil {
		return
	}
	stop()
	<-stopped
}

func (w *Worker) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	defer w.visits.Wait()
	log.InfoContext(ctx, "integration_reconciler_started",
		"interval", w.interval, "surfaces", len(w.surfaces))

	// A pass immediately, so a restart picks up whatever came due while the
	// process was down rather than waiting out a full tick. Its own failure
	// is not fatal for the same reason the control plane's first tick is
	// not: a node that cannot reach the coordination store still runs the
	// company it booted with.
	w.sweep(ctx)

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.InfoContext(ctx, "integration_reconciler_stopping")
			return
		case <-ticker.C:
			w.sweep(ctx)
		case <-w.wake:
			// A CONFIG APPLY. The cadence is for asking a third-party app
			// again; this is the answer changing here, so it does not
			// wait. See [Worker.MarkStale].
			if !w.settleWake(ctx) {
				log.InfoContext(ctx, "integration_reconciler_stopping")
				return
			}
			w.sweep(ctx)
		}
	}
}

// settleWake waits out the coalescing window, absorbing the applies that
// arrive inside it, and reports whether the loop should go on.
//
// A wake landing DURING the tick that follows is not absorbed here: it sits
// in the buffer and fires afterwards, which is what makes a document a pass
// changed get reconsidered rather than swallowed by the pass that changed it.
func (w *Worker) settleWake(ctx context.Context) bool {
	timer := time.NewTimer(w.settle)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-w.wake:
			// Another apply, already covered by the tick this one is
			// waiting for. Absorbed rather than queued: one operator
			// action is one pass.
		case <-timer.C:
			return true
		}
	}
}

// Tick runs one sweep and waits for its visits, for a caller that drives the loop
// itself.
func (w *Worker) Tick(ctx context.Context) {
	w.sweep(ctx)
	w.visits.Wait()
}

// look is a visit a sweep makes: forced, whatever the surface's cadence says.
type look struct {
	reg    Registration
	forced bool
}

// sweep begins a visit at every surface that is due, [AtOnce] of them at a time.
//
// THE NEXT SWEEP DOES NOT WAIT FOR THE SLOWEST VISIT, which an app that does not answer
// draws out to minutes: a saved setting would show nowhere meanwhile, and no lapse be taken.
// It passes over a surface still being visited and looks at every other. Only with every
// place taken does it wait, for the first of them to be free.
func (w *Worker) sweep(ctx context.Context) {
	// POSTURE FIRST, BEFORE THE CLAIM. A node whose configuration the fleet
	// has already replaced must not converge a third-party app to it — see
	// [AdmitsFunc]. Asked ahead of the duty deliberately: declining without
	// claiming lets this node's lease lapse, so a worker-capable peer takes
	// the loop over rather than waiting behind a holder that does nothing.
	if w.admits != nil && !w.admits() {
		if !w.shed.Swap(true) {
			log.WarnContext(ctx, "integration_reconcile_shed",
				"detail", "this node's configuration is behind the fleet's, so it "+
					"is not converging any integration; a peer holding the current "+
					"revision takes the duty when this node's lease lapses")
		}
		return
	}
	if w.shed.Swap(false) {
		log.InfoContext(ctx, "integration_reconcile_resumed",
			"detail", "this node's configuration is current again")
	}

	if w.claim != nil {
		held, err := w.claimDuty(ctx)
		if err != nil {
			// UNKNOWN IS NOT LOST. A coordination store that could not
			// answer must not be read as "the duty is mine": that is
			// precisely the two-nodes-one-integration case this singleton
			// exists to rule out, and it would be entered by a store
			// blip rather than by a decision.
			log.WarnContext(ctx, "integration_duty_unknown", "error", err,
				"detail", "skipping this tick rather than risking a second node "+
					"reconciling the same surface")
			return
		}
		if !held {
			return
		}
	}

	states, err := w.load(ctx)
	if err != nil {
		log.WarnContext(ctx, "integration_state_unreadable", "error", err,
			"detail", "no surface is reconciled this tick; the previously "+
				"recorded status is still what the API serves")
		return
	}

	now := w.now().UTC()
	// READ ONCE, AND CLEARED, so one apply costs one sweep rather than
	// leaving every later tick ignoring the cadence for ever.
	stale := w.stale.Swap(false)
	if stale {
		// THE DOCUMENT MOVED, so every "this company has no such
		// integration" is a conclusion drawn from a document that is no
		// longer the current one.
		w.unconfigured.Clear()
	}
	// WHAT RESTS ON ONE SURFACE IS ONE ROW: visited one after another in one place, that
	// surface first. No two of them may be at work together (setup.Runner.Hold), so in
	// places of their own they would turn each other away until the next sweep.
	var rows [][]look
	rowOf := map[Kind]int{}
	for _, reg := range w.registered(states) {
		kind := reg.kind()
		state, known := states[kind]
		if !known {
			// FIRST SIGHT IS DUE NOW. A surface that has never been
			// reconciled has a zero NextAttemptAt, which is already in
			// the past, so this is only an explicit statement of what
			// the zero value already means.
			state = State{Kind: kind}
		}
		// TAKEN BEFORE THE FILTER, AND ALWAYS, so an ask that arrives on a
		// tick already sweeping for a config apply is spent rather than
		// left to force a second one. `||` is short-circuit and this is
		// its left operand for exactly that reason.
		forced := w.takeOwed(kind) || stale
		// A CHEAP FILTER ON A ROW THAT MAY BE SECONDS OLD, which is all this
		// has to be: it decides whether taking the guard is worth a round
		// trip. The row the WORK is decided on is re-read inside — see
		// [Worker.visit].
		if !forced && !state.Due(now) {
			continue
		}
		// A SURFACE THE COMPANY DOES NOT HAVE IS NOT ASKED AGAIN until
		// the document that would give it one changes. Its pass is the
		// only thing that can say so, and saying so forgets the row that
		// would otherwise pace it — see [Worker.unconfigured]. A look owed for
		// a document that changed is made: the answer may be the old one's.
		if !forced {
			if _, absent := w.unconfigured.Load(kind); absent {
				continue
			}
		}
		if _, at := w.visiting.Load(reg.row()); at {
			if forced {
				w.owed.Store(kind, struct{}{})
			}
			continue
		}
		i, begun := rowOf[reg.row()]
		if !begun {
			i = len(rows)
			rowOf[reg.row()], rows = i, append(rows, nil)
		}
		if kind == reg.row() {
			rows[i] = slices.Insert(rows[i], 0, look{reg, forced})
			continue
		}
		rows[i] = append(rows[i], look{reg, forced})
	}
	for i, looks := range rows {
		if !w.begin(ctx, looks) {
			w.owe(slices.Concat(rows[i:]...))
			return
		}
	}
}

// begin has looks, a row's, made one after another beside the rows at work, once there is a
// place for them, and reports whether the sweep may go on.
//
// THE DUTY IS CLAIMED AGAIN BEFORE EACH, since its TTL covers one pass and a wait for a
// place may take as long: one that lapsed is a second node already sweeping the surfaces
// this one has not reached. For the same owner a claim is the renewal too, and a sweep with
// nothing due makes none.
func (w *Worker) begin(ctx context.Context, looks []look) bool {
	select {
	case w.places <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	if ctx.Err() != nil || !w.stillHoldsDuty(ctx) {
		<-w.places
		return false
	}
	at := []Kind{looks[0].reg.row()}
	for _, l := range looks { // each one's own too: a save may take it off the row
		at = append(at, l.reg.kind())
	}
	for _, kind := range at {
		w.visiting.Store(kind, struct{}{})
	}
	w.visits.Go(func() {
		defer func() {
			for _, kind := range at {
				w.visiting.Delete(kind)
			}
			<-w.places
		}()
		for i, l := range looks {
			if i > 0 && (ctx.Err() != nil || !w.stillHoldsDuty(ctx)) {
				w.owe(looks[i:])
				return
			}
			w.visit(ctx, l.reg, l.forced)
		}
	})
	return true
}

// owe keeps the forced of looks for the next sweep: what asked for them was spent when this
// one took them up.
func (w *Worker) owe(looks []look) {
	for _, l := range looks {
		if l.forced {
			w.owed.Store(l.reg.kind(), struct{}{})
		}
	}
}

// registered is every surface a tick looks at: this build's own, then the
// company's connections as they are now.
//
// A CONNECTION NEVER TAKES A BUILT-IN'S PLACE. The document refuses one of
// that name, and one that got here anyway would be a second reconciler over
// one row, which [New] refuses for this build's own.
func (w *Worker) registered(states map[Kind]State) []Registration {
	if w.connections == nil {
		return w.surfaces
	}
	recorded := slices.SortedFunc(maps.Values(states), func(a, b State) int {
		return cmp.Compare(a.Kind, b.Kind)
	})
	out := slices.Clone(w.surfaces)
	for _, reg := range w.connections(recorded) {
		if !reg.kind().Valid() {
			out = append(out, reg)
		}
	}
	return out
}

// visit takes the surface's guard and does whatever the row then says.
//
// Everything that decides the work happens INSIDE the guard: the row is
// re-read and routed (converge, tear down, nothing) from THAT row, not the
// snapshot [Worker.sweep] filtered on. Folding into an earlier row overwrites
// an operator's disconnect; routing on it hands a disconnect landing between
// load and guard a CONVERGE pass, which finds the block still present and
// reports the surface healthy. The due check is repeated too: a dashboard
// pass meanwhile has moved NextAttemptAt, sparing the app a repeated ask. And the clock
// is read here: a sweep's own reading may be a wait for a place old.
func (w *Worker) visit(ctx context.Context, reg Registration, forced bool) {
	kind, now := reg.kind(), w.now().UTC()
	bounded, release, held, err := w.hold(ctx, kind)
	switch {
	case err != nil:
		// UNKNOWN IS NOT FREE. A coordination store that could not answer
		// has not said the surface is idle, and acting on that guess is
		// what creates the duplicate. Nothing is recorded: an attempt
		// counted here would back off a cadence for a pass that never ran.
		log.WarnContext(ctx, "integration_surface_unknown",
			"integration", kind.String(), "error", err,
			"detail", "this tick could not learn whether another writer holds "+
				"this surface, so it did not touch it")
		return
	case !held:
		// SOMEBODY IS ALREADY DOING THIS (an operator's pass, an access sync,
		// a teardown). Nothing is recorded: a fault written here would
		// describe as broken a surface being provisioned successfully.
		//
		// A FORCED LOOK STAYS OWED. Its ask (a config apply's sweep) was spent
		// on the way here, so dropping it would leave the card describing the
		// replaced setting for the settled cadence (a save starts an access
		// sync that takes the lease first).
		if forced {
			w.owed.Store(kind, struct{}{})
		}
		log.InfoContext(ctx, "integration_reconcile_deferred",
			"integration", kind.String(),
			"detail", "another writer holds this surface; the next tick tries again")
		return
	}
	defer release()

	state, found, err := w.store.LoadIntegration(ctx, kind)
	if err != nil {
		log.WarnContext(ctx, "integration_state_unreadable",
			"integration", kind.String(), "error", err,
			"detail", "this surface is not reconciled this tick; nothing is "+
				"written over a row this node could not read")
		return
	}
	if !found {
		state = State{Kind: kind, Version: state.Version}
	}
	if !forced && !state.Due(now) {
		return
	}
	if state.TearingDown() {
		w.tearDown(ctx, bounded, reg, state, now)
		return
	}
	w.reconcile(ctx, bounded, reg, state, now)
}

// hold takes the surface's guard, or waves the tick through where there is
// none.
//
// A nil Guard is a worker with no lease to take: a test's, and a node with no
// keyring, where there is no second writer in the process to serialize
// against. The context is handed back unchanged there, because the deadline
// belongs to the guard that would have been protecting the pass.
func (w *Worker) hold(ctx context.Context, kind Kind) (
	context.Context, func(), bool, error,
) {
	if w.guard == nil {
		return ctx, func() {}, true, nil
	}
	return w.guard(ctx, kind)
}

// claimDuty claims the singleton, one claim at a time ([Worker.claiming]).
func (w *Worker) claimDuty(ctx context.Context) (bool, error) {
	w.claiming.Lock()
	defer w.claiming.Unlock()
	return w.claim(ctx)
}

// stillHoldsDuty re-claims the singleton before a unit of work.
//
// UNKNOWN STOPS THE SWEEP, exactly as it stops the tick that began it: a
// coordination store that could not answer has not said the duty is still
// ours, and carrying on would be entering the two-nodes-one-surface case on a
// guess rather than on a decision.
func (w *Worker) stillHoldsDuty(ctx context.Context) bool {
	if w.claim == nil {
		return true
	}
	held, err := w.claimDuty(ctx)
	if err != nil {
		log.WarnContext(ctx, "integration_duty_unknown", "error", err,
			"detail", "stopping this sweep rather than risking a second node "+
				"reconciling the surfaces it has not reached")
		return false
	}
	if !held {
		log.InfoContext(ctx, "integration_duty_lost",
			"detail", "another node holds the reconcile duty; this sweep stops here")
	}
	return held
}

// spreadWait scatters a wait by up to a tenth of itself, so surfaces that
// settled together do not stay together.
//
// Surfaces visited in one sweep are stamped within moments of each other with one
// settled interval, so without it they stay due together for ever: a
// burst of every vendor's API at once instead of a trickle.
//
// A TENTH, and only downward, because the interval is also a promise:
// [Schedule.Settled] is the horizon on which a hand-revoked agent access is
// noticed, and stretching it would make that longer than it says. It
// decorrelates every surface of [Kinds] within one tick of each other.
func spreadWait(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return d - time.Duration(rand.Int64N(int64(d)/10+1))
}

// load reads the recorded state, keyed by kind.
func (w *Worker) load(ctx context.Context) (map[Kind]State, error) {
	rows, err := w.store.LoadIntegrations(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[Kind]State, len(rows))
	for _, row := range rows {
		out[row.Kind] = row
	}
	return out, nil
}

// tearDown removes one surface and records how far it got.
//
// The counterpart of [Worker.reconcile] for a surface somebody asked to
// disconnect, and it folds through [ObserveTeardown] for the same reason
// reconcile folds through [Observe]: what a status row says must not depend
// on which path produced it.
func (w *Worker) tearDown(
	ctx, bounded context.Context, reg Registration, state State, now time.Time,
) {
	kind := reg.kind()
	if reg.Disconnector == nil {
		// THIS NODE CANNOT, which is not a failure of the disconnect. A
		// node whose roles leave the passes unwired still runs the loop,
		// and the surface waits for one that can rather than being
		// reported stuck. Nothing is written, so nothing has to be
		// undone when a capable node picks it up.
		log.WarnContext(ctx, "integration_teardown_unavailable",
			"integration", kind.String(),
			"detail", "this node cannot disconnect; another will")
		return
	}

	// THE THIRD-PARTY APP ON THE BOUNDED CONTEXT, the record on the tick's.
	// They are different deadlines on purpose: the pass runs inside the lease
	// that protects it, and the write that records the pass runs in the margin
	// the lease deliberately keeps behind it. Recording on the bounded one
	// would lose the record of every teardown that used its whole budget.
	by, _ := state.RequestedBy.Actor()
	removed, err := reg.Disconnector.Disconnect(bounded, TeardownRequest{
		RemoveSeats: state.RemoveSeats, By: by,
		Stands: func(ctx context.Context) error { return w.stands(ctx, state) },
	})
	if errors.Is(err, ErrMoved) {
		// NO STATUS IS DUE NOW, so the next tick sets up again whatever this
		// teardown took at the app from the connection that is there now.
		log.InfoContext(ctx, "integration_teardown_over", "integration", kind.String(),
			"detail", "the connection it was asked of ended meanwhile, and what is there now stays")
		return
	}
	if errors.Is(err, ErrDisconnectUnavailable) {
		// NOT YET, which is not the same as failed. Nothing is written,
		// for the reason the nil-disconnector case above states: an
		// attempt counted here backs off a retry that was about to work.
		log.InfoContext(ctx, "integration_teardown_deferred",
			"integration", kind.String(), "detail", err.Error())
		return
	}
	state, forget := ObserveTeardown(state, kind, err, now)
	if forget {
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := w.store.ForgetIntegration(ctx, kind); err != nil {
			log.WarnContext(ctx, "integration_status_not_forgotten",
				"integration", kind.String(), "error", err)
		}
		// THE ONLY RECORD A DESTRUCTIVE ACT LEAVES. This line carried the
		// kind and a bool, so "we deleted eleven service accounts and
		// deleted the credentials they held" and "we removed a webhook"
		// were the same sentence in an operator's log.
		//
		// NAMES, NEVER VALUES: the secrets are the variable names whose
		// rows this disconnect deleted.
		log.InfoContext(ctx, "integration_disconnected",
			"integration", kind.String(), "removed_seats", state.RemoveSeats,
			"by", by.Name, "operator", by.OperatorID,
			"accounts", removed.Handles(), "secrets", removed.Secrets())
		return
	}

	log.WarnContext(ctx, "integration_teardown_failed",
		"integration", kind.String(), "attempts", state.Attempts, "error", err)
	state.Again(now.Add(w.spread(w.scheduleNow().Next(state.Report, state.Attempts))))
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := w.store.RecordPass(ctx, state); err != nil {
		// The third-party app work that DID land is durable; what is lost is
		// the record of the attempt, so the next tick tries again over a
		// teardown that is safe to repeat. Where the disconnect ended without
		// this pass ([ErrMoved]) there is no status, which is due: the next
		// tick sets up again what this one took from the connection there now.
		log.WarnContext(ctx, "integration_status_unrecorded",
			"integration", kind.String(), "error", err)
	}
}

// stands is nil while the recorded status is the one state was read as, and
// [ErrMoved] once it is not.
func (w *Worker) stands(ctx context.Context, state State) error {
	now, _, err := w.store.LoadIntegration(ctx, state.Kind)
	if err != nil {
		return fmt.Errorf("integration: whether the %s disconnect still stands: %w", state.Kind, err)
	}
	if now.Version != state.Version {
		return ErrMoved
	}
	return nil
}

// currentEndpoint is the public base in force, or empty where this node
// cannot say.
func (w *Worker) currentEndpoint() string {
	if w.endpoint == nil {
		return ""
	}
	return w.endpoint()
}

// reconcile runs one surface and records what it found.
//
// Both halves run under the guard [Worker.visit] holds, so no second writer
// loses an update here. What takes the status away waits for no guard, and the
// record is of the status the pass began from or none ([ErrMoved]).
func (w *Worker) reconcile(
	ctx, bounded context.Context, reg Registration, state State, now time.Time,
) {
	kind := reg.kind()
	// THE PASS ON THE BOUNDED CONTEXT, so it cannot outlive the lease
	// protecting it; the record below on the tick's, so the margin the lease
	// keeps behind that deadline is what the write actually gets to use.
	findings, err := reg.Reconciler.Reconcile(bounded)

	// THE FOLD IS integration.Observe, shared with the pass an operator
	// runs from the dashboard: a status row must not depend on which
	// surface produced it.
	LogWhole(ctx, kind, findings, err)
	state, forget := Observe(state, kind, findings, err, now)
	state.Module = reg.Module
	// THE ADDRESS THIS PASS RAN AGAINST, on every pass rather than only a
	// successful one: what it answers is "where is this surface's
	// registration pointing", and a pass that failed still registered
	// against the base it was given. Which surfaces that applies to is
	// [StampEndpoint]'s to decide, because the dashboard's pass writes these
	// same rows and the two must not disagree.
	StampEndpoint(&state, reg.ingress(), w.currentEndpoint())
	switch {
	case forget:
		// AND IT IS NOT ASKED AGAIN until the company document moves.
		// Forgetting the row is right — there is nothing to report about
		// a surface nobody configured — and it is also what left the
		// pass running every tick, because the row is what paces it.
		if errors.Is(err, ErrNotConfigured) {
			w.unconfigured.Store(kind, struct{}{})
		}
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := w.store.ForgetIntegration(ctx, kind); err != nil {
			log.WarnContext(ctx, "integration_status_not_forgotten",
				"integration", kind.String(), "error", err)
		}
		return
	case err != nil:
		log.WarnContext(ctx, "integration_reconcile_failed",
			"integration", kind.String(), "attempts", state.Attempts, "error", err)
	}

	state.Again(nextAttempt(reg.Reconciler, now, w.spread(w.scheduleNow().Next(state.Report, state.Attempts))))

	if err := w.store.RecordPass(ctx, state); err != nil {
		// The pass still happened, and its work at the third-party app is durable.
		// What is lost is the RECORD of it, so the next tick re-runs a
		// pass that has nothing left to do, which is the cheap failure.
		log.WarnContext(ctx, "integration_status_unrecorded",
			"integration", kind.String(), "error", err)
	}
}

// scheduleNow is the cadence as the applied revision holds it.
//
// A COPY WITH ONE FIELD SUBSTITUTED, because [Schedule] is a value and
// [Schedule.Next] reads Settled only on the settled branch. Nothing is stored
// back: the next pass asks again, which is what makes an operator's edit take
// effect on the pass after it rather than after the interval they replaced.
func (w *Worker) scheduleNow() Schedule {
	schedule := w.schedule
	if w.settled == nil {
		return schedule
	}
	if d := w.settled(); d > 0 {
		schedule.Settled = d
	}
	return schedule
}

// StampEndpoint records the address a pass ran against, where that pass is
// what keeps the address current.
//
// THREE-WAY on who keeps it: IngressEngine (a pass registers the delivery,
// so the address it ran against is the registered one) stamps; IngressNone
// (nothing delivers) records none, or it would become an unactionable false
// alarm once the base moved; IngressOperator (a person typed it at the app)
// must not, or the one warning about a moved address becomes a green row.
//
// EXPORTED because two writers share these rows, the loop's tick and an
// operator's dashboard pass, and the rule must not differ between them.
func StampEndpoint(state *State, by Ingress, current string) {
	switch by {
	case IngressEngine:
		state.Endpoint = current
	case IngressNone:
		// A module's next version may take no events any more.
		state.Endpoint = ""
	}
}
