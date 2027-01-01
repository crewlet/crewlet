package seat

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// What a node reads to work out its part of how the seats are spread, and what it
// says of itself for its peers to work out theirs. The rule is
// internal/seat/placement's, and so are its cases.

// WHAT THE AGENTS USE AND WHAT EACH MACHINE HAS decide where a seat falls, a peer's
// room by its row and this node's own by its hook. By number node-a would take two of
// these three, and one of them the heavy one.
func TestSeatsFallByWhatTheyUseAndWhatEachNodeHas(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	room := func(cores int64) func() placement.Load {
		return func() placement.Load { return placement.Load{CPU: 1000 * cores, Memory: 64 << 10} }
	}
	loads := func(context.Context) (map[uuid.UUID]placement.Load, error) {
		return map[uuid.UUID]placement.Load{testSeatID("build"): {CPU: 2000, Memory: 4096}}, nil
	}
	seats := seatsNamed("build", "mail", "notes")
	a := f.newHost("node-a", Config{Seats: seats, Loads: loads, Room: room(4)})
	b := f.newHost("node-b", Config{Seats: seats, Loads: loads, Room: room(16)})
	for _, h := range []*Host{a, b} {
		h.renewNodePresence(f.ctx)
	}
	if profile, ok := placement.FromLease(presenceOf(t, f, "node-b")); !ok || profile.Room != room(16)() {
		t.Fatalf("node-b's row says its room is %+v", profile.Room)
	}
	a.Sweep(f.ctx)
	b.Sweep(f.ctx)
	wantHeld(t, a, "mail", "notes")
	wantHeld(t, b, "build")
}

// WHAT THE AGENTS USE IS READ IN EVERY LOOK, as the leases are: two nodes that go by averages
// of different ages work out different moves, and give a seat back and forth. Where it cannot be
// read, this node takes what falls to it by what it read before, and gives nothing away.
//
// Mutations: read it once a [LookInterval]; give by what was read before; forget what was.
func TestWhatTheAgentsUseIsReadInEveryLook(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	var reads atomic.Int64
	var down atomic.Bool
	down.Store(true)
	uses, seats := map[uuid.UUID]placement.Load{testSeatID("s0"): {Memory: 64}}, numberedSeats(8)
	a := f.newHost("node-a", Config{Seats: seats, ClaimLimit: 8,
		Loads: func(context.Context) (map[uuid.UUID]placement.Load, error) {
			reads.Add(1)
			if down.Load() {
				return nil, errors.New("the statistics cannot be read")
			}
			return uses, nil
		}})
	b := f.newHost("node-b", Config{Seats: seats})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	wantInt(t, len(a.Held()), 8, "seats taken with nothing read")
	b.renewNodePresence(f.ctx)
	wantStrings(t, a.Sweep(f.ctx).Lost, nil, "given with nothing read")

	down.Store(false)
	reads.Store(0)
	for range 2 {
		wantInt(t, len(a.Sweep(f.ctx).Lost), 1, "given once it is read")
		wantInt(t, len(b.Sweep(f.ctx).Claimed), 1, "given seats node-b took")
	}
	if n := reads.Load(); n != 2 {
		t.Errorf("two looks read what the agents use %d times, want each its own", n)
	}

	down.Store(true)
	wantStrings(t, a.Sweep(f.ctx).Lost, nil, "given by what was read before")
	if got, err := a.readLoads(f.ctx); err == nil || !maps.Equal(got, uses) {
		t.Errorf("what cannot be read is said to be %v (%v), want what was before, and the error", got, err)
	}
}

// partCut answers nothing of one of the three reads a pass makes, or of a release.
type partCut struct {
	coord.Backend
	nodes, seats, hints, releases atomic.Bool
}

func (c *partCut) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	if class == coord.ClassSeat && c.seats.Load() || class == coord.ClassNode && c.nodes.Load() {
		return nil, coord.ErrUnavailable
	}
	return c.Backend.ListLive(ctx, class)
}

func (c *partCut) PreferredNodes(ctx context.Context, class coord.Class) (map[string]string, error) {
	if c.hints.Load() {
		return nil, coord.ErrUnavailable
	}
	return c.Backend.PreferredNodes(ctx, class)
}

func (c *partCut) Release(ctx context.Context, resource, owner string, epoch int64) (bool, error) {
	if c.releases.Load() {
		return false, coord.ErrUnavailable
	}
	return c.Backend.Release(ctx, resource, owner, epoch)
}

// A LOOK THAT CANNOT BE READ WHOLE IS NONE. Without the hints this node would take
// node-b's seat from it, and without the leases it would try every seat there is and
// give away on half a picture.
func TestALookThatCannotBeReadWholeIsNone(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	f.seedHint("ceo", "node-b")
	store := &partCut{Backend: f.store}
	a := f.newHost("node-a", Config{Backend: store, Seats: seatsNamed("ceo", "eng")})
	a.renewNodePresence(f.ctx)
	f.present("node-b", time.Hour, placement.NodeProfile{})

	store.hints.Store(true)
	wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed without the hints")
	store.hints.Store(false)
	store.seats.Store(true)
	wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed without the leases")
	store.seats.Store(false)
	wantStrings(t, a.Sweep(f.ctx).Claimed, []string{"eng"}, "claimed once both answer")
}

// A WAIT IS ONLY EVER ONE THIS NODE WATCHED: over a pass that did not look it does not know that
// the seat lay free, nor that the node it falls to took none meanwhile, so the wait begins anew.
//
// Mutation: keep the waits over any of these, and node-a takes node-b's seat.
func TestAPassThatDoesNotLookBeginsEveryWaitAnew(t *testing.T) {
	t.Parallel()
	for name, does := range map[string]func(w *watching, on bool){
		"the nodes cannot be read":   func(w *watching, on bool) { w.store.nodes.Store(on) },
		"the leases cannot be read":  func(w *watching, on bool) { w.store.seats.Store(on) },
		"the hints cannot be read":   func(w *watching, on bool) { w.store.hints.Store(on) },
		"the company cannot be read": func(w *watching, on bool) { w.lost = on },
		"the node serves no seat":    func(w *watching, on bool) { w.unfit = on },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			f.seedHint("ceo", "node-b")
			w := &watching{store: &partCut{Backend: f.store}}
			a := f.newHost("node-a", Config{Backend: w.store,
				Serviceable: func(context.Context) (bool, string) { return !w.unfit, "tracker" },
				Seats: func() []placement.Seat {
					if w.lost {
						panic("the company cannot be read")
					}
					return seatsNamed("ceo")()
				}})
			a.renewNodePresence(f.ctx)
			f.present("node-b", time.Hour, placement.NodeProfile{})
			a.Sweep(f.ctx)
			does(w, true)
			f.clock.Advance(placement.Wait - time.Second)
			a.Sweep(f.ctx)
			does(w, false)
			f.clock.Advance(time.Second)
			wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed a wait after the first look")
			f.clock.Advance(placement.Wait)
			wantStrings(t, a.Sweep(f.ctx).Claimed, []string{"ceo"}, "claimed a wait after the last")
		})
	}
}

// watching is what is wrong with the node of [TestAPassThatDoesNotLookBeginsEveryWaitAnew].
type watching struct {
	store       *partCut
	lost, unfit bool
}

// A LEASE UNDER THIS NODE'S OWN NAME THAT IT DOES NOT HOLD IS FREE to it: a claim
// whose answer was lost left it behind, and as a held seat nobody would run it until
// it lapsed.
func TestALeaseLeftByAnUnansweredClaimIsTakenUpAgain(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	a := f.newHost("node-a", Config{Seats: seatsNamed("ceo")})
	a.renewNodePresence(f.ctx)
	if lease, _, err := f.store.TryAcquire(f.ctx, seatResource("ceo"), coord.AcquireOptions{
		Owner: a.owner, TTL: time.Hour, Preferred: "node-a", Protocol: coord.ProtocolVersion,
	}); err != nil || lease == nil {
		t.Fatalf("stage the unanswered claim: lease=%v err=%v", lease, err)
	}
	wantStrings(t, a.Sweep(f.ctx).Claimed, []string{"ceo"}, "claimed")
}

// ONE THIS NODE GAVE AWAY AND COULD NOT LET GO OF IS NOT, until it lapses. Its peers read that
// lease as this node's own, so this one alone would see the node it names let a free seat lie:
// it would take the seat back, and give that node nothing for an hour.
//
// Mutation: read it as free, and node-a takes ceo back.
func TestASeatWhoseLeaseCouldNotBeLetGoOfIsNotFree(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	store, seats := &partCut{Backend: f.store}, seatsNamed("ceo", "eng", "ops")
	a := f.newHost("node-a", Config{Backend: store, Seats: seats, AtWork: turnsAtWork{"eng": true, "ops": true}.has})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	wantHeld(t, a, "ceo", "eng", "ops")
	b := f.newHost("node-b", Config{Seats: seats})
	b.renewNodePresence(f.ctx)

	store.releases.Store(true)
	a.Sweep(f.ctx)
	store.releases.Store(false)
	wantHeld(t, a, "eng", "ops")
	for range a.TTL() / SweepInterval {
		wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed by node-a")
		wantStrings(t, b.Sweep(f.ctx).Claimed, nil, "claimed by node-b while ceo is still leased")
		f.beats(SweepInterval, a, b)
	}
	wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed by node-a once ceo's lease has lapsed")
	wantStrings(t, b.Sweep(f.ctx).Claimed, []string{"ceo"}, "claimed by node-b then")
}

// A SEAT THIS NODE'S LAST PROCESS STILL HAS THE LEASE OF IS NOT THIS ONE'S TO GIVE: it
// runs nothing of it, so each pass until the lease lapsed would spend its moves on
// seats that stay where they are.
//
// Mutation: go by the leases' node alone, and it gives two.
func TestALastProcesssSeatsAreNotThisOnesToGive(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	seats := numberedSeats(6)
	last := f.newHost("node-a", Config{Seats: seats, ClaimLimit: 6, Owner: "node-a:last"})
	last.renewNodePresence(f.ctx)
	last.Sweep(f.ctx)
	wantInt(t, len(last.Held()), 6, "seats the last process held")

	f.present("node-b", time.Hour, placement.NodeProfile{})
	a := f.newHost("node-a", Config{Seats: seats})
	peers, _, _ := a.roster(f.ctx)
	if part := a.look(f.ctx, placement.Compute(seats(), a.self(), peers), true); len(part.Give) != 0 {
		t.Errorf("a restarted node gives %+v away, none of which it holds", part.Give)
	}
}

// A NODE SAYS AT ONCE WHICH SEAT IT FAILED TO START, how often, and that no longer
// once it started it: until it is said, every peer deals the seat back to the node that cannot
// run it. In time it says only that it once did ([placement.Failures]), or a node put right
// would never be given that one again.
//
// Mutation: say nothing, never clear, or let the row go stale, and an arm is red.
func TestANodeSaysWhichSeatsItFailedToStart(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	var broken atomic.Bool
	broken.Store(true)
	hooks := &hookLog{acquireErr: func(handle string, _ int) error {
		if handle == "ceo" && broken.Load() {
			return errors.New("no such MCP command")
		}
		return nil
	}}
	a := f.newHost("node-a", Config{Seats: seatsNamed("ceo", "eng"), Hooks: hooks})
	says := func(what string, want map[uuid.UUID]int) {
		t.Helper()
		profile, ok := placement.FromLease(presenceOf(t, f, "node-a"))
		if !ok || !maps.Equal(profile.Failed, want) {
			t.Errorf("%s: node-a's row says it failed %v, want %v", what, profile.Failed, want)
		}
	}
	a.renewNodePresence(f.ctx)
	says("before any start", nil)
	a.Sweep(f.ctx)
	says("after the first", map[uuid.UUID]int{testSeatID("ceo"): 1})
	f.clock.Advance(AcquireBackoff)
	a.Heartbeat(f.ctx)
	a.Sweep(f.ctx)
	says("after the second", map[uuid.UUID]int{testSeatID("ceo"): 2})

	broken.Store(false)
	f.clock.Advance(AcquireBackoff)
	a.Heartbeat(f.ctx)
	a.Sweep(f.ctx)
	wantHeld(t, a, "ceo", "eng")
	says("once it starts", nil)

	broken.Store(true)
	a.Release(f.ctx, "ceo", ReasonDrain)
	a.Sweep(f.ctx)
	says("a later failure", map[uuid.UUID]int{testSeatID("ceo"): 1})
	a.Release(f.ctx, "eng", ReasonUnprepared)
	says("one held it could not make ready", map[uuid.UUID]int{testSeatID("ceo"): 1, testSeatID("eng"): 1})
	f.clock.Advance(placement.FailureMemory)
	a.renewNodePresence(f.ctx)
	says("a quarter of an hour later", map[uuid.UUID]int{testSeatID("ceo"): 0, testSeatID("eng"): 0})
}

// A SEAT THIS NODE MAY RUN NO MORE IS NO FAILURE OF ITS: gone, placed elsewhere, or in need of what
// its machine lost, it would hold the place in the row of one that counts. One it may run stays,
// though the node takes no part for now, or is signed out of what the seat's model uses.
//
// Mutations: forget none; forget by what the node may take now, which is nothing while it serves
// no seat; by its placement alone; what it is not signed in for too.
func TestANodeForgetsItsFailuresOfSeatsItMayRunNoMore(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	seats, unfit := seatsNamed("ceo", "eng", "qa", "box", "talks")(), false
	seats[3].Needs = placement.Needs{Runs: []placement.Thing{aContainer}}
	seats[4].Needs = placement.Needs{SignIns: [][]placement.Thing{{aSignIn}}}
	var here machine
	hooks := &hookLog{acquireErr: func(string, int) error { return errors.New("no such MCP command") }}
	a := f.newHost("node-a", Config{Hooks: hooks, Seats: func() []placement.Seat { return seats }, Lacks: here.read,
		ClaimLimit: 5, Serviceable: func(context.Context) (bool, string) { return !unfit, "tracker" }})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	if got := a.self().Failed; len(got) != 5 {
		t.Fatalf("the premise: node-a failed %v, want its five seats", got)
	}
	here.without(aContainer, aSignIn)
	unfit, seats = true, slices.Delete(slices.Clone(seats), 2, 3) // qa is gone
	seats[0].Placement = placement.SeatPlacement{Node: "node-b"}
	a.Sweep(f.ctx)
	if got, want := a.self().Failed, map[uuid.UUID]int{testSeatID("eng"): 1, testSeatID("talks"): 1}; !maps.Equal(got, want) {
		t.Errorf("node-a's row says it failed %v, want %v, the two it may still run", got, want)
	}
}

// A NODE SAYS THAT IT IS STARTING SEATS FOR AS LONG AS IT IS: a start can take a minute, in which
// its peers would go by what it holds and give it more. Not of a seat it lately failed to
// start, which it tries again and again.
//
// Mutations: say nothing; say it of every start; go on saying it.
func TestANodeSaysThatItIsStartingSeats(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	says := func() bool {
		profile, ok := placement.FromLease(presenceOf(t, f, "node-a"))
		return ok && profile.Starting
	}
	var said []bool
	a := f.newHost("node-a", Config{Seats: seatsNamed("ceo", "eng"),
		Hooks: &hookLog{acquireErr: func(handle string, _ int) error {
			if said = append(said, says()); handle == "ceo" {
				return errors.New("no such MCP command")
			}
			return nil
		}}})
	a.renewNodePresence(f.ctx)
	for _, tc := range []struct {
		what  string
		after time.Duration
		said  []bool
	}{
		{"its first two", 0, []bool{true, true}},
		{"one it just failed", AcquireBackoff, []bool{false}},
		{"one it failed some time ago", 4 * placement.FailureMemory, []bool{true}},
	} {
		said = nil
		f.beats(tc.after, a)
		a.Sweep(f.ctx)
		if !slices.Equal(said, tc.said) {
			t.Errorf("as it starts %s its row says that it does: %v, want %v", tc.what, said, tc.said)
		}
		if says() {
			t.Errorf("node-a's row still says that it starts seats once %s is over", tc.what)
		}
	}
}

// A NODE THAT STARTS NONE OF WHAT OTHERS COULD SAYS SO, and no longer once it starts one: a peer
// would give it one agent after another, each stopped for nothing.
//
// Mutations: say nothing; say it of a seat nobody else may start; go on saying it.
func TestANodeThatStartsNoSeatSaysSo(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	down := true
	a := f.newHost("node-a", Config{Seats: seatsNamed("ceo", "eng"),
		Hooks: &hookLog{acquireErr: func(string, int) error {
			if down {
				return errors.New("no such MCP command")
			}
			return nil
		}}})
	says := func(what string, want bool) {
		t.Helper()
		if profile, ok := placement.FromLease(presenceOf(t, f, "node-a")); !ok || profile.Failing != want {
			t.Errorf("%s: node-a's row says that it fails: %v, want %v", what, profile.Failing, want)
		}
	}
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	says("alone", false)
	f.present("node-b", time.Hour, placement.NodeProfile{})
	a.Sweep(f.ctx)
	a.Heartbeat(f.ctx)
	says("beside one that may start them", true)

	down = false
	f.present("node-b", time.Hour, placement.NodeProfile{Failed: map[uuid.UUID]int{testSeatID("ceo"): 2, testSeatID("eng"): 2}})
	f.clock.Advance(AcquireBackoff)
	wantInt(t, len(a.Sweep(f.ctx).Claimed), 2, "seats started once it can")
	says("once it started one", false)
}

// A START THAT WAS CUT DID NOT FAIL: a drain ended it, or a lost lease, of which the heartbeat
// that lost it says whether this node could have kept it.
func TestACutStartIsNoFailure(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	hooks := &hookLog{}
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo"), Hooks: hooks})
	hooks.acquireErr = func(string, int) error {
		h.mu.Lock()
		h.held["ceo"].cutBy = cutLeaseLost
		h.mu.Unlock()
		return context.Canceled
	}
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantHeld(t, h)
	if failed := h.self().Failed; len(failed) != 0 {
		t.Errorf("a cut start is said as a failed one: %v", failed)
	}
}

// A NODE SAYS FROM ITS FIRST ROW THAT IT TAKES NO SEAT, and at once when that changes:
// a peer told late waits for a node that takes none, or passes over one that would.
// While it takes none it keeps what it holds, and still gives away what the fleet is
// better off with elsewhere.
func TestANodeSaysWhetherItTakesSeats(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	var ready atomic.Bool
	a := f.newHost("node-a", Config{Seats: numberedSeats(6), ClaimLimit: 6, SweepInterval: time.Hour,
		HeartbeatInterval: time.Hour, Ready: func(context.Context) bool { return ready.Load() }})
	says := func(what string, closed bool) {
		t.Helper()
		if profile, ok := placement.FromLease(presenceOf(t, f, "node-a")); !ok || profile.Closed != closed {
			t.Errorf("%s: node-a's row says closed = %v, want %v", what, profile.Closed, closed)
		}
	}
	rows := &rowLog{Backend: f.store}
	a.backend = rows
	a.Start(f.ctx)
	defer a.Stop(f.ctx)
	if first := rows.first.Load(); first == nil || first.Meta[placement.ClosedKey] != true {
		t.Errorf("the first row of a node that takes no seat yet is %+v", first)
	}
	wantHeld(t, a)

	ready.Store(true)
	a.Sweep(f.ctx)
	says("once it is ready", false)
	wantInt(t, len(a.Held()), 6, "seats held once ready")

	ready.Store(false)
	f.present("node-b", time.Hour, placement.NodeProfile{})
	wantInt(t, len(a.Sweep(f.ctx).Lost), 1, "seats given away while it takes none")
	says("once it is not", true)
	wantInt(t, len(a.Held()), 5, "seats kept")
}

// A NODE THAT AN OLDER ONE HOLDS BACK SAYS SO IN THE SAME PASS, before the gate has refused
// it anything: a peer that has seen the older one go would otherwise wait for a node that
// has not. Once it is gone the node says that it takes seats, and takes them.
//
// Mutation: say so only of a node that is not ready, and it goes red.
func TestANodeThatAnOlderOneHoldsBackSaysSo(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	// THE FLEET SPEAKS PROTOCOL 2, since this build's own has nothing below it to stage.
	a := f.newHost("node-a", Config{Seats: seatsNamed("ceo"), Protocol: 2})
	a.renewNodePresence(f.ctx)
	older, _, err := f.store.TryAcquire(f.ctx, coord.NodeResource("old"), coord.AcquireOptions{
		Owner: "old:1", TTL: time.Hour, Protocol: 1, Ungated: true,
	})
	if err != nil || older == nil {
		t.Fatalf("stage the older node: lease=%v err=%v", older, err)
	}
	for _, closed := range []bool{true, false} {
		a.Sweep(f.ctx)
		if profile, ok := placement.FromLease(presenceOf(t, f, "node-a")); !ok || profile.Closed != closed {
			t.Errorf("the row of a node an older one holds back (%v) says closed = %v", closed, profile.Closed)
		}
		if _, err := f.store.Release(f.ctx, older.Resource, older.Owner, older.Epoch); err != nil {
			t.Fatal(err)
		}
	}
	wantHeld(t, a, "ceo")
}

// rowLog keeps the first presence row a host writes.
type rowLog struct {
	coord.Backend
	first atomic.Pointer[coord.AcquireOptions]
}

func (r *rowLog) TryAcquire(ctx context.Context, resource string,
	opts coord.AcquireOptions) (*coord.Lease, coord.Refusal, error) {

	if coord.ClassNode.Holds(resource) {
		r.first.CompareAndSwap(nil, &opts)
	}
	return r.Backend.TryAcquire(ctx, resource, opts)
}

// A FLEET OF REAL HOSTS COMES TO REST whatever happens to it: every seat some node can
// start is held by one, and none is moved any more. internal/seat/placement holds the
// rule alone to that, with starts that take their time; this holds what the hosts read
// and say to the rule, through nodes that die, come back under a new name, take none
// for a while, stop serving, start nothing, or lose what some agents need.
func TestAFleetOfHostsComesToRest(t *testing.T) {
	t.Parallel()
	for seed := range uint64(10) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			w := newCompany(t, seed)
			w.settle("at first")
			for range 8 {
				w.settle(w.happens())
			}
		})
	}
}

// company is a fleet of hosts, and what is wrong with each.
type company struct {
	*fleet
	rng    *rand.Rand
	seats  func() []placement.Seat
	loads  map[uuid.UUID]placement.Load
	broken map[string]bool // "seat node" that never starts
	nodes  []*member
}

type member struct {
	*Host
	name                  string
	lives                 int
	up, shut, unfit, down bool
	lacks                 []placement.Thing
}

// serves is how well the node's machine serves a seat.
func (m *member) serves(seat placement.Seat) placement.Fit {
	return placement.NodeProfile{ID: m.name, Lacks: m.lacks}.Fit(seat)
}

func newCompany(t *testing.T, seed uint64) *company {
	w := &company{fleet: newFleet(t), rng: rand.New(rand.NewPCG(seed, 3)),
		loads: map[uuid.UUID]placement.Load{}, broken: map[string]bool{}}
	for i := range 2 + w.rng.IntN(4) {
		w.nodes = append(w.nodes, &member{name: fmt.Sprintf("node-%d", i)})
	}
	pins, handles, needs := map[string]placement.SeatPlacement{}, []string{}, map[string]placement.Needs{}
	for i := range 4 + w.rng.IntN(16) {
		handle := fmt.Sprintf("s%02d", i)
		handles = append(handles, handle)
		if w.rng.IntN(2) == 0 {
			w.loads[testSeatID(handle)] = placement.Load{CPU: 100 << w.rng.IntN(6), Memory: 512 << w.rng.IntN(5)}
		}
		if w.rng.IntN(6) == 0 {
			pins[handle] = placement.SeatPlacement{Node: w.any().name}
		}
		if w.rng.IntN(8) == 0 {
			w.broken[handle+" "+w.any().name] = true
		}
		switch w.rng.IntN(4) {
		case 0:
			needs[handle] = placement.Needs{Runs: []placement.Thing{aContainer}}
		case 1:
			needs[handle] = placement.Needs{SignIns: [][]placement.Thing{{aSignIn}}}
		}
	}
	where := placed(pins, handles...)
	w.seats = func() []placement.Seat {
		seats := where()
		for i := range seats {
			seats[i].Needs = needs[seats[i].Handle]
		}
		return seats
	}
	for _, m := range w.nodes {
		w.start(m)
	}
	return w
}

func (w *company) any() *member { return w.nodes[w.rng.IntN(len(w.nodes))] }

func (w *company) start(m *member) {
	m.up = true
	m.lives++
	room := placement.Load{CPU: 4000 << w.rng.IntN(3), Memory: 16 << 10 << w.rng.IntN(3)}
	m.Host = w.newHost(m.name, Config{
		Owner: fmt.Sprintf("%s:%d", m.name, m.lives), Seats: w.seats,
		Loads: func(context.Context) (map[uuid.UUID]placement.Load, error) { return maps.Clone(w.loads), nil },
		Room:  func() placement.Load { return room },
		Lacks: func() []placement.Thing { return m.lacks },
		Ready: func(context.Context) bool { return !m.shut },
		Serviceable: func(context.Context) (bool, string) {
			return !m.unfit, "its copy is wrong"
		},
		Hooks: &hookLog{acquireErr: func(handle string, _ int) error {
			if m.down || w.broken[handle+" "+m.name] {
				return errors.New("it does not start")
			}
			return nil
		}},
	})
	m.renewNodePresence(w.ctx)
}

// happens changes one thing about the fleet and says what.
func (w *company) happens() string {
	m := w.any()
	switch w.rng.IntN(8) {
	case 5, 6:
		thing := []placement.Thing{aContainer, aSignIn}[w.rng.IntN(2)]
		if i := slices.Index(m.lacks, thing); i >= 0 {
			m.lacks = slices.Delete(slices.Clone(m.lacks), i, i+1)
			return fmt.Sprintf("%s has %s again", m.name, thing)
		}
		m.lacks = append(slices.Clone(m.lacks), thing)
		return fmt.Sprintf("%s has no %s any more", m.name, thing)
	case 0, 1:
		if m.up {
			m.up = false // it renews nothing any more, and its leases lapse
			return m.name + " dies"
		}
		w.start(m)
		return m.name + " comes back"
	case 2:
		m.shut = !m.shut
		return fmt.Sprintf("%s takes seats: %v", m.name, !m.shut)
	case 3:
		m.unfit = !m.unfit
		return fmt.Sprintf("%s serves its seats: %v", m.name, !m.unfit)
	case 4:
		m.down = !m.down
		return fmt.Sprintf("%s can start seats: %v", m.name, !m.down)
	default:
		handle := w.seats()[w.rng.IntN(len(w.seats()))].Handle
		w.loads[testSeatID(handle)] = placement.Load{CPU: 100 << w.rng.IntN(6), Memory: 512 << w.rng.IntN(5)}
		return handle + "'s work changes"
	}
}

// settle runs the fleet until nothing has moved for ten minutes, and holds it to every
// seat some node can start being held once.
func (w *company) settle(after string) {
	w.t.Helper()
	const rest = int(10 * time.Minute / SweepInterval)
	quiet, given := 0, 0
	for pass := 0; quiet < rest || w.unserved() != ""; pass++ {
		if pass > 12*rest {
			w.t.Fatalf("after %s the fleet does not rest: %d given in two hours, unserved %q", after, given, w.unserved())
		}
		w.clock.Advance(SweepInterval)
		quiet++
		for _, i := range w.rng.Perm(len(w.nodes)) {
			m := w.nodes[i]
			if !m.up {
				continue
			}
			if pass%3 == i%3 {
				m.Heartbeat(w.ctx)
			}
			result := m.Sweep(w.ctx)
			given += len(result.Lost)
			if len(result.Lost)+len(result.Claimed) > 0 {
				quiet = 0
			}
		}
	}
	var up []*Host
	for _, m := range w.nodes {
		if m.up {
			up = append(up, m.Host)
		}
	}
	var held []string
	for _, h := range up {
		held = append(held, h.Held()...)
	}
	slices.Sort(held)
	if n := len(held); n != len(slices.Compact(held)) {
		w.t.Fatalf("after %s a seat is held twice: %v", after, held)
	}
}

// unserved is a seat some live node could start and none of them holds, or that one holds which
// cannot run it. Where nobody is signed in for it, it may be waiting for the node it was on.
func (w *company) unserved() string {
	for _, seat := range w.seats() {
		var can, holds, lost bool
		last, upTo := w.lastNode(seat.Handle), placement.Unsigned
		waits := last != "" && seat.Placement.Node == ""
		for _, m := range w.nodes {
			if !m.up {
				continue
			}
			if slices.Contains(m.Held(), seat.Handle) {
				holds, lost = true, lost || m.serves(seat) == placement.Unfit
			}
			if m.unfit {
				continue // it places no seats
			}
			if m.serves(seat) < placement.Unsigned {
				upTo = placement.Short
			}
			waits = waits && (m.name != last || m.serves(seat) == placement.Unfit)
		}
		for _, m := range w.nodes {
			can = can || m.up && !m.shut && !m.unfit && !m.down && !w.broken[seat.Handle+" "+m.name] && m.serves(seat) <= upTo
		}
		if lost || can && !holds && (upTo < placement.Unsigned || !waits) {
			return seat.Handle
		}
	}
	return ""
}
