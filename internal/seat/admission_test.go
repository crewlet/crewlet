package seat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// --- the tri-state ---------------------------------------------------------

// AN ACQUIRED SEAT SAYS WHEN IT IS ESTABLISHED, once, and as a seat that already
// admits turns: whatever its acquire hook was refused while it established
// waits on exactly this edge, which no renew reports. A seat whose acquisition
// failed was never established, and says nothing.
func TestAnAcquiredSeatReportsItIsEstablishedOnceItAdmits(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	hooks := &hookLog{acquireErr: func(handle string, _ int) error {
		if handle == "eng" {
			return errors.New("the MCP child would not start")
		}
		return nil
	}}
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo", "eng"), Hooks: hooks})
	hooks.admits = func(handle string) bool {
		_, ok := h.MayStart(handle)
		return ok
	}
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantStrings(t, hooks.establishedSeats(), []string{"ceo:admitting"}, "established")

	// A renew is not an establishment: it reports nothing again.
	h.Heartbeat(f.ctx)
	h.Sweep(f.ctx)
	wantStrings(t, hooks.establishedSeats(), []string{"ceo:admitting"}, "established after a renew")
}

// A SEAT PUT OFF FOR A CONDITION ITS NODE HAS SAID STANDS BACK AS ANY THAT DID NOT START,
// given back and tried again after its backoff, and is no error of its own: a node with
// thirty of them would say one cause thirty times. One line a pass names them all.
//
// Not parallel: it replaces the package's logger.
//
// Mutations, each red: say it as a hook that failed; try it again at the next pass.
func TestASeatPutOffStandsBackWithoutAnErrorOfItsOwn(t *testing.T) {
	var said bytes.Buffer
	was := log
	log = slog.New(slog.NewTextHandler(&said, nil))
	t.Cleanup(func() { log = was })
	f := newFleet(t)
	hooks := &hookLog{acquireErr: func(handle string, calls int) error {
		switch {
		case calls > 3:
			return nil
		case handle != "ceo":
			return fmt.Errorf("recovering eng: the ledger is asked again later: %w", ErrPutOff)
		}
		return errors.New("the ledger did not answer")
	}}
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo", "eng", "ops"), Hooks: hooks})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	h.Sweep(f.ctx)
	wantStrings(t, hooks.acquired(), []string{"ceo", "eng", "ops"}, "acquire hooks run before the backoff")
	if n := strings.Count(said.String(), "level=ERROR"); n != 1 {
		t.Errorf("%d errors were said, want the first seat's alone", n)
	}
	if n := strings.Count(said.String(), "seat_acquire_put_off"); n != 1 || !strings.Contains(said.String(), `seats="[eng ops]" count=2`) {
		t.Errorf("the seats put off were said %d times, want once and both named:\n%s", n, said.String())
	}
	wantAdmits(t, h, "eng", false)
}

// Invariant 1: renew reporting FALSE means the lease is definitively gone.
func TestADefiniteFalseDropsTheSeatImmediately(t *testing.T) {
	t.Parallel()
	// Lost means gone: a peer may already be running it, so everything this
	// node does for it from here is a zombie's work.
	f := newFleet(t)
	hooks := &hookLog{}
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo"), Hooks: hooks})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantAdmits(t, h, "ceo", true)

	epoch, _ := h.EpochFor("ceo")
	f.peerTakes("ceo", "peer:1", h.Owner(), epoch)

	wantStrings(t, h.Heartbeat(f.ctx), []string{"ceo"}, "lost")
	wantAdmits(t, h, "ceo", false)
	if _, ok := h.EpochFor("ceo"); ok {
		t.Error("a dropped seat still reported a fencing token")
	}
	wantStrings(t, hooks.released(), []string{"ceo:lease_lost"}, "releases")
}

// Invariant 1: an ERROR is not a loss.
func TestAStoreBlipDoesNotDropSeats(t *testing.T) {
	t.Parallel()
	// The distinction the whole design turns on. An error says NOTHING
	// about ownership — the row is untouched and still held. Conflating it
	// with loss tears a healthy node's whole company down over a two-second
	// blip, during which no peer could claim the seats anyway.
	f := newFleet(t)
	faulty := coordtest.NewFaulty(f.store)
	hooks := &hookLog{}
	h := f.newHost("node-a", Config{
		Backend: faulty, Seats: seatsNamed("ceo", "eng"), Hooks: hooks,
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	before := h.Held()
	wantInt(t, len(before), 2, "seats held before the blip")

	faulty.Break(nil)
	wantStrings(t, h.Heartbeat(f.ctx), nil, "seats lost to a blip")
	wantStrings(t, h.Held(), before, "seats held during a blip")
	wantStrings(t, hooks.released(), nil, "releases during a blip")
}

// Invariant 1: the grace is bounded by the TTL.
func TestAnUnreachableStoreDropsTheSeatOnceTheTTLHasLapsed(t *testing.T) {
	t.Parallel()
	// Keeping a seat through a blip is right; keeping it forever is not.
	// The row's TTL runs out on the STORE's clock whether or not this node
	// can see it — past that the lease HAS lapsed and a peer may already be
	// running the agent. Holding on from there is how one unreachable store
	// becomes two nodes serving one seat.
	f := newFleet(t)
	faulty := coordtest.NewFaulty(f.store)
	hooks := &hookLog{}
	h := f.newHost("node-a", Config{
		Backend: faulty, Seats: seatsNamed("ceo"), Hooks: hooks, TTL: 30 * time.Second,
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantAdmits(t, h, "ceo", true)

	faulty.Break(nil)
	// Inside the TTL: hold on.
	wantStrings(t, h.Heartbeat(f.ctx), nil, "seats lost inside the TTL")
	wantHeld(t, h, "ceo")

	// Past the TTL: the lease has lapsed regardless of what we can see.
	f.clock.Advance(31 * time.Second)
	wantStrings(t, h.Heartbeat(f.ctx), []string{"ceo"}, "seats dropped past the TTL")
	wantAdmits(t, h, "ceo", false)
	wantStrings(t, hooks.released(), []string{"ceo:lease_lost"}, "releases")
}

// A SEAT DROPPED FOR WANT OF A RENEWAL SAYS WHICH FAULT IT WAS: a broker out of reach
// may come back by itself, one that answers and takes no write doesn't.
//
// Mutation: say the same of both.
func TestADroppedSeatSaysWhetherTheBrokerAnswered(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	for name, c := range map[string]struct {
		link func() error
		want string
	}{
		"nobody to ask":   {nil, "no renewal was confirmed"},
		"out of reach":    {func() error { return errors.New("the link is down") }, "out of reach for longer than the TTL (the link is down)"},
		"answers all day": {func() error { return nil }, "stream_writes_stopped"},
	} {
		h := f.newHost("node-a", Config{Seats: seatsNamed("ceo"), BrokerLink: c.link})
		if got := h.unrenewableHint(); !strings.Contains(got, c.want) {
			t.Errorf("%s: the hint is %q, want it to say %q", name, got, c.want)
		}
	}
}

func TestTheGraceIsMeasuredFromTheLastSuccessfulRenew(t *testing.T) {
	t.Parallel()
	// A node that keeps renewing never accumulates its way into a false
	// drop: 58 seconds of wall clock, none of it more than 29 seconds from
	// a renew that succeeded, and the seat stays.
	f := newFleet(t)
	faulty := coordtest.NewFaulty(f.store)
	h := f.newHost("node-a", Config{
		Backend: faulty, Seats: seatsNamed("ceo"), TTL: 30 * time.Second,
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	faulty.Break(nil)
	f.clock.Advance(29 * time.Second)
	wantStrings(t, h.Heartbeat(f.ctx), nil, "seats lost inside the grace")

	faulty.Heal()
	h.Heartbeat(f.ctx) // a successful renew resets the clock

	faulty.Break(nil)
	f.clock.Advance(29 * time.Second)
	wantStrings(t, h.Heartbeat(f.ctx), nil, "seats lost after the grace was refreshed")
	wantHeld(t, h, "ceo")
}

// --- admission is freshness, not membership --------------------------------

// Invariant 4.
func TestMayStartReturnsTheEpochWhileTheRenewIsFresh(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo")})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	epoch, ok := h.MayStart("ceo")
	if !ok || epoch < 1 {
		t.Fatalf("MayStart = (%d, %v), want a live epoch", epoch, ok)
	}
	if _, ok := h.MayStart("nobody"); ok {
		t.Error("a seat this node does not hold admitted a turn")
	}
}

// Invariant 4.
func TestMayStartRefusesOnceTheLastRenewIsStale(t *testing.T) {
	t.Parallel()
	// A membership check ("is this seat in the held map?") reads a snapshot
	// refreshed on a 15 s heartbeat against a 45 s TTL, so it can be a full
	// TTL stale — precisely the window it exists to close, which means it
	// cannot meet its own exit criterion. Freshness CAN be proven: a renew
	// at t bought exclusivity through t+ttl.
	f := newFleet(t)
	h := f.newHost("node-a", Config{
		Seats: seatsNamed("ceo"), HeartbeatInterval: 5 * time.Second,
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantAdmits(t, h, "ceo", true)

	f.clock.Advance(6 * time.Second) // one heartbeat interval, and change
	wantAdmits(t, h, "ceo", false)

	// The seat is still HELD — in-flight work finishes, only NEW turns are
	// refused — and its epoch is still available for fencing the writes
	// that belong to that work.
	wantHeld(t, h, "ceo")
	if _, ok := h.EpochFor("ceo"); !ok {
		t.Fatal("a stale-but-held seat lost its fencing token, so in-flight work cannot " +
			"finish its writes")
	}
}

// PROVABLE IS THE LEASE, NOT THE ADMISSION. Starting a process that carries a
// seat's credentials needs only that this node's lease is live now, so the
// answer is yes while the seat establishes — MayStart's is no there, by
// design — and yes one heartbeat after a renew that is merely late. It is NO
// the moment the last renew is a TTL old, because from there a peer may hold
// the seat, and a child started then is the same agent run twice.
func TestProvableFollowsTheLeaseRatherThanTurnAdmission(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	var whileEstablishing, admittedWhileEstablishing bool
	var h *Host
	h = f.newHost("node-a", Config{
		Seats: seatsNamed("ceo"), TTL: 30 * time.Second, HeartbeatInterval: 5 * time.Second,
		Hooks: HookFuncs{Acquire: func(_ context.Context, seat placement.Seat, _ coord.Lease) error {
			whileEstablishing = h.Provable(seat.Handle)
			_, admittedWhileEstablishing = h.MayStart(seat.Handle)
			return nil
		}},
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantHeld(t, h, "ceo")

	if !whileEstablishing {
		t.Error("a seat whose lease was taken moments ago is not provable while it " +
			"establishes, so the acquisition could start none of its children")
	}
	if admittedWhileEstablishing {
		t.Fatal("MayStart admitted a turn on an establishing seat; the case above " +
			"would then prove nothing about the difference between the two")
	}
	if h.Provable("nobody") {
		t.Error("a seat this node does not hold is provable")
	}

	f.clock.Advance(6 * time.Second) // one heartbeat interval, and change
	wantAdmits(t, h, "ceo", false)
	if !h.Provable("ceo") {
		t.Error("a renew one heartbeat late made the lease unprovable, " +
			"though it has most of its TTL to run")
	}

	f.clock.Advance(24 * time.Second) // the last renew is now exactly one TTL old
	wantHeld(t, h, "ceo")
	if h.Provable("ceo") {
		t.Error("a lease whose last renew is a TTL old is still provable, " +
			"so a peer that took the seat would be joined by a second child")
	}
}

func TestAFailedRenewStopsNewTurnsBeforeTheSeatIsDropped(t *testing.T) {
	t.Parallel()
	// The grace keeps the seat so in-flight work can finish, but it must
	// not keep admitting NEW work on faith.
	f := newFleet(t)
	faulty := coordtest.NewFaulty(f.store)
	h := f.newHost("node-a", Config{
		Backend: faulty, Seats: seatsNamed("ceo"),
		TTL: 30 * time.Second, HeartbeatInterval: 5 * time.Second,
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	faulty.Break(nil)
	h.Heartbeat(f.ctx) // unknown: the seat is kept, the stamp is NOT refreshed
	wantHeld(t, h, "ceo")

	f.clock.Advance(6 * time.Second)
	wantAdmits(t, h, "ceo", false)
	wantHeld(t, h, "ceo")
}

// --- the admission edge ----------------------------------------------------

// Invariant 10.
func TestABlipReportsAdmissionLostAndTheRecoveryReportsItBack(t *testing.T) {
	t.Parallel()
	// The signal the consumer needs, in BOTH directions. A blip freezes the
	// last-renew stamp, so admission stops being provable within one
	// heartbeat while the seat itself is correctly kept. The consumer has
	// to stop reading, and then it has to start again: without the second
	// edge the node comes back healthy, still owning the seat, and never
	// serves it.
	f := newFleet(t)
	faulty := coordtest.NewFaulty(f.store)
	hooks := &hookLog{}
	h := f.newHost("node-a", Config{Backend: faulty, Seats: seatsNamed("ceo"), Hooks: hooks})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	faulty.Break(nil)
	wantStrings(t, h.Heartbeat(f.ctx), nil, "lost")
	wantHeld(t, h, "ceo")
	wantStrings(t, hooks.admissioned(), []string{"ceo:false"}, "admission edges")

	faulty.Heal()
	h.Heartbeat(f.ctx)
	wantStrings(t, hooks.admissioned(), []string{"ceo:false", "ceo:true"}, "admission edges")
}

// Invariant 10: the EDGE, not the tick.
func TestAdmissionIsReportedOnTheEdgeNotEveryHeartbeat(t *testing.T) {
	t.Parallel()
	// An hour-long outage is one call, not two hundred and forty. The hook
	// stops and starts a consumer; running it per tick would reattach-storm
	// a seat for the whole outage.
	f := newFleet(t)
	faulty := coordtest.NewFaulty(f.store)
	hooks := &hookLog{}
	h := f.newHost("node-a", Config{
		Backend: faulty, Seats: seatsNamed("ceo"), Hooks: hooks, TTL: time.Hour,
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	faulty.Break(nil)
	for range 4 {
		h.Heartbeat(f.ctx)
	}
	wantStrings(t, hooks.admissioned(), []string{"ceo:false"}, "admission edges during the outage")

	faulty.Heal()
	for range 4 {
		h.Heartbeat(f.ctx)
	}
	wantStrings(t, hooks.admissioned(), []string{"ceo:false", "ceo:true"}, "admission edges after it")
}

// Invariant 10: a consumer a deferral stopped reads again behind the next renew,
// WHENEVER IT STOPPED. The queue stops it once the handler has returned, so a
// renew can succeed between the refusal and the stop: that renew finds a
// consumer that still reads, and the one after it has to resume this seat
// although nothing told the host (#3434).
//
// Mutation: call the hook only where ownership was unproven before, and both
// cases are deaf.
func TestADeferredConsumerReadsAgainBehindTheNextRenew(t *testing.T) {
	t.Parallel()
	for name, renewBeforeTheStop := range map[string]bool{
		"stopped before the renew": false, "a renew before it stopped": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			hooks := &hookLog{}
			h := f.newHost("node-a", Config{Seats: seatsNamed("ceo"), Hooks: hooks})
			h.renewNodePresence(f.ctx)
			h.Sweep(f.ctx)

			// The premise: a healthy seat refused, its renew a little late.
			f.clock.Advance(2 * HeartbeatInterval)
			wantAdmits(t, h, "ceo", false)
			if renewBeforeTheStop {
				h.Heartbeat(f.ctx)
			}
			hooks.deferred("ceo")

			h.Heartbeat(f.ctx)
			wantHeld(t, h, "ceo")
			wantAdmits(t, h, "ceo", true)
			if !hooks.reads("ceo") {
				t.Error("the seat is held and admits turns, and its consumer is still stopped")
			}
		})
	}
}

// Invariant 10: A RENEW OPENS NOTHING THIS NODE CLOSED. A drain stops every
// consumer without telling the host, and a seat given up under its turn stays
// closed until it goes; both keep renewing meanwhile.
//
// Mutations: drop either condition from [Host.keepsLocked], and its case opens;
// drop the second look in [Host.admissionProven], and both "while the hook runs"
// cases stay open.
func TestARenewOpensNoConsumerThisNodeClosed(t *testing.T) {
	t.Parallel()
	drain := func(h *Host, ctx context.Context, stop func()) {
		h.BeginDrain(ctx)
		stop() // As [node.Node.Drain] does, itself.
	}
	giveUp := func(h *Host, ctx context.Context, _ func()) {
		if h.Release(ctx, "ceo", ReasonPlacement) {
			t.Error("a seat was given up under its turn")
		}
	}
	for name, tc := range map[string]struct {
		closes    func(h *Host, ctx context.Context, stop func())
		inTheHook bool
	}{
		"a drain":                             {drain, false},
		"a seat given up":                     {giveUp, false},
		"a drain while the hook runs":         {drain, true},
		"a seat given up while the hook runs": {giveUp, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			var (
				h      *Host
				open   = true
				closed bool
			)
			closeIt := func() {
				closed = true
				tc.closes(h, f.ctx, func() { open = false })
			}
			h = f.newHost("node-a", Config{
				Seats: seatsNamed("ceo"), AtWork: func(string) bool { return true },
				Hooks: HookFuncs{Admission: func(_ context.Context, _ placement.Seat, admitted bool) error {
					if admitted && tc.inTheHook && !closed {
						closeIt()
					}
					open = admitted
					return nil
				}},
			})
			h.renewNodePresence(f.ctx)
			h.Sweep(f.ctx)
			if !tc.inTheHook {
				closeIt()
			}
			for range 3 {
				f.clock.Advance(HeartbeatInterval)
				wantStrings(t, h.Heartbeat(f.ctx), nil, "lost")
			}
			wantHeld(t, h, "ceo")
			if !closed || open {
				t.Errorf("closed = %v, open = %v: a renew opened a consumer this node had closed", closed, open)
			}
		})
	}
}

func TestASeatThatLeavesForgetsItWasUnproven(t *testing.T) {
	t.Parallel()
	// A stale flag would suppress the resume after a re-claim, leaving a
	// seat this node legitimately owns attached and silent.
	f := newFleet(t)
	faulty := coordtest.NewFaulty(f.store)
	hooks := &hookLog{}
	h := f.newHost("node-a", Config{Backend: faulty, Seats: seatsNamed("ceo"), Hooks: hooks})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	faulty.Break(nil)
	h.Heartbeat(f.ctx)
	wantStrings(t, hooks.admissioned(), []string{"ceo:false"}, "admission edges")

	faulty.Heal()
	h.Release(f.ctx, "ceo", ReasonDrain)
	h.Sweep(f.ctx) // re-claimed, fresh attachment
	wantHeld(t, h, "ceo")
	wantStrings(t, hooks.admissioned(), []string{"ceo:false"}, "the release already reset the flag")

	faulty.Break(nil)
	h.Heartbeat(f.ctx)
	wantStrings(t, hooks.admissioned(), []string{"ceo:false", "ceo:false"},
		"the re-claimed seat could not report losing admission again")
}

func TestAnAdmissionHookFailureDoesNotAbortTheHeartbeat(t *testing.T) {
	t.Parallel()
	// The heartbeat is what keeps every OTHER seat on this node alive.
	// Letting one seat's gate take it down turns a queue hiccup into a
	// node-wide lease lapse.
	f := newFleet(t)
	faulty := coordtest.NewFaulty(f.store)
	h := f.newHost("node-a", Config{
		Backend: faulty, Seats: seatsNamed("ceo", "eng"),
		Hooks: HookFuncs{Admission: func(context.Context, placement.Seat, bool) error {
			panic("the broker will not answer")
		}},
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	faulty.Break(nil)
	wantStrings(t, h.Heartbeat(f.ctx), nil, "lost")
	wantHeld(t, h, "ceo", "eng")
}

// panicky is a store that, once armed, panics renewing one seat, or claiming
// the presence: a defect in a client the pass calls on a goroutine of its own.
type panicky struct {
	coord.Backend
	armed    atomic.Bool
	seat     string
	presence bool
}

func (b *panicky) Renew(ctx context.Context, resource, owner string, epoch int64,
	ttl time.Duration) (bool, error) {

	if b.armed.Load() && resource == b.seat {
		panic("the store's client dereferenced a nil reply")
	}
	return b.Backend.Renew(ctx, resource, owner, epoch, ttl)
}

func (b *panicky) TryAcquire(ctx context.Context, resource string,
	opts coord.AcquireOptions) (*coord.Lease, coord.Refusal, error) {

	if b.armed.Load() && b.presence && coord.IsNodeResource(resource) {
		panic("the store's client dereferenced a nil reply")
	}
	return b.Backend.TryAcquire(ctx, resource, opts)
}

// A PANIC IN A PASS COSTS ONLY WHAT PANICKED: a renewal that panics costs its
// own seat that renewal — kept, as one the store did not answer, with its
// admission off — and a presence claim that panics costs the presence; every
// other seat is renewed, and the process lives.
//
// The pass runs both on goroutines of its own, where a panic nobody recovers
// ends the process; renewed in line, the loop's own recovery caught it and lost
// the rest of the pass instead.
//
// Mutation: recover neither (the test binary dies).
func TestAPanicInAPassCostsOnlyWhatPanicked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		seat     string
		presence bool
		renewed  []string
		unproven []string
	}{
		{name: "a seat's renewal", seat: "eng", renewed: []string{"ceo", "ops"},
			unproven: []string{"eng:false"}},
		{name: "the presence's claim", presence: true, renewed: []string{"ceo", "eng", "ops"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			store := &panicky{Backend: f.store, presence: tc.presence}
			if tc.seat != "" {
				store.seat = seatResource(tc.seat)
			}
			hooks := &hookLog{}
			h := f.newHost("node-a", Config{Backend: store, Hooks: hooks, TTL: 30 * time.Second})
			h.renewNodePresence(f.ctx)
			h.Sweep(f.ctx)
			before := map[string]time.Time{}
			for _, handle := range h.Held() {
				before[handle] = f.leaseOf(seatResource(handle)).ExpiresAt
			}

			f.clock.Advance(5 * time.Second)
			store.armed.Store(true)
			wantStrings(t, h.Heartbeat(f.ctx), nil, "lost")

			wantHeld(t, h, "ceo", "eng", "ops")
			for _, handle := range tc.renewed {
				after := f.leaseOf(seatResource(handle)).ExpiresAt
				//fixedwait:stated two lease deadlines the store counted on the fleet's fake clock
				if !after.After(before[handle]) {
					t.Errorf("%s was not renewed beside the panic", handle)
				}
			}
			wantStrings(t, hooks.admissioned(), tc.unproven, "admission changes")
		})
	}
}

// --- the heartbeat's own bookkeeping ---------------------------------------

// Invariant 11: the clock is read PER SEAT, as its renewal is sent.
//
// One timestamp for the whole pass credits a later batch's seat with a
// renewal earlier than it happened, narrowing its grace and admission window
// as the seat count grows. Here a batch of
// [renewConcurrency] seats and two more, over a store that answers each
// renewal ten seconds after it is asked: the first batch is sent at the
// start and the last two ten seconds in, so at twenty seconds the first
// batch's renewals are older than the fifteen-second heartbeat and the last
// two's are not. Only a clock read per send tells them apart. Mutation: stamp
// once for the pass (last two refused) or at the answer (first admitted).
func TestTheHeartbeatReadsTheClockPerSeat(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const slow = 10 * time.Second
		store := &roundTrips{Backend: memory.New(), roundTrip: func() { time.Sleep(slow) }}
		h := holding(t, store, renewConcurrency+2)

		store.armed.Store(true)
		wantStrings(t, h.Heartbeat(t.Context()), nil, "lost")

		// heartbeatTargets renews by handle, and so does Held list them.
		for i, handle := range h.Held() {
			// The first batch genuinely aged past a heartbeat while the
			// pass ground on; the last did not.
			wantAdmits(t, h, handle, i >= renewConcurrency)
		}
	})
}

// reclaimOnRenew re-claims a seat while the heartbeat is suspended inside its
// renew — the window the per-seat lock and the epoch re-check exist for.
type reclaimOnRenew struct {
	coord.Backend
	once sync.Once
	on   func()
}

func (b *reclaimOnRenew) Renew(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error) {
	if coord.IsSeatResource(resource) {
		b.once.Do(b.on)
		return false, nil // the OLD epoch is genuinely gone
	}
	return b.Backend.Renew(ctx, resource, owner, epoch, ttl)
}

// Invariant 11: the epoch is re-checked under the lock before acting.
func TestAReclaimBetweenHeartbeatAndReleaseIsNotTornDown(t *testing.T) {
	t.Parallel()
	// The heartbeat/sweep race, pinned at the point it actually happens.
	// The window is INSIDE the renew: the heartbeat is carrying a lease it
	// read before the call, and a sweep can re-claim the same seat at a new
	// epoch while it is suspended there. Tearing that down would leave the
	// seat owned in the lease table and dead in this process, with nothing
	// to notice.
	f := newFleet(t)
	stub := &reclaimOnRenew{Backend: f.store}
	hooks := &hookLog{}
	h := f.newHost("node-a", Config{Backend: stub, Seats: seatsNamed("ceo"), Hooks: hooks})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	epoch, _ := h.EpochFor("ceo")

	stub.on = func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		lease := h.held["ceo"].lease
		lease.Epoch++
		h.held["ceo"] = &heldSeat{lease: lease, renewedAt: h.now()}
	}

	wantStrings(t, h.Heartbeat(f.ctx), nil, "the heartbeat tore down a newer claim it did not own")
	wantAdmits(t, h, "ceo", true)
	got, _ := h.EpochFor("ceo")
	wantInt(t, int(got), int(epoch+1), "epoch after the re-claim")
	wantStrings(t, hooks.released(), nil, "releases")
}
