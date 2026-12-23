package seat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// --- construction ----------------------------------------------------------

func TestNewRefusesAHostThatCannotIdentifyItself(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	base := Config{Backend: f.store, Owner: "node-a:1", NodeID: "node-a", Seats: seatsNamed("ceo")}

	cases := map[string]func(*Config){
		"no backend": func(c *Config) { c.Backend = nil },
		"no owner":   func(c *Config) { c.Owner = "" },
		"no node id": func(c *Config) { c.NodeID = "" },
		"no seats":   func(c *Config) { c.Seats = nil },
	}
	for name, mangle := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := base
			mangle(&cfg)
			if _, err := New(cfg); !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("New = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

func TestTheProfileAlwaysNamesThisNode(t *testing.T) {
	t.Parallel()
	// The presence row is keyed by the node id, so a profile naming a
	// different node would make this node invisible to itself: it would
	// find no node for any seat and report every one unplaceable.
	f := newFleet(t)
	h := f.newHost("node-a", Config{Profile: placement.NodeProfile{ID: "somebody-else"}})
	if h.profile.ID != "node-a" {
		t.Fatalf("profile id = %q, want node-a", h.profile.ID)
	}
}

// --- what falls to a node --------------------------------------------------

func TestASingleNodeTakesEverySeat(t *testing.T) {
	t.Parallel()
	// The degenerate case is the common one and must stay boring.
	f := newFleet(t)
	h := f.newHost("node-a", Config{})
	h.renewNodePresence(f.ctx)

	result := h.Sweep(f.ctx)
	wantInt(t, result.LiveNodes, 1, "live nodes")
	wantHeld(t, h, "ceo", "eng", "ops")
}

func TestTwoNodesSplitTheSeats(t *testing.T) {
	t.Parallel()
	// Worked out alike by both, from the same tables, with no coordinator and
	// no gossip.
	f := newFleet(t)
	a := f.newHost("node-a", Config{})
	b := f.newHost("node-b", Config{})
	a.renewNodePresence(f.ctx)
	b.renewNodePresence(f.ctx)

	ra, rb := a.Sweep(f.ctx), b.Sweep(f.ctx)
	wantInt(t, ra.LiveNodes, 2, "node-a live nodes")
	wantInt(t, rb.LiveNodes, 2, "node-b live nodes")

	held := append(a.Held(), b.Held()...)
	wantInt(t, len(held), 3, "seats held across the fleet")
	seen := map[string]bool{}
	for _, handle := range held {
		if seen[handle] {
			t.Fatalf("seat %q is held twice", handle)
		}
		seen[handle] = true
	}
}

// Invariant 2: presence leases ARE membership.
func TestAnUnclaimedFleetStillCountsItsNodes(t *testing.T) {
	t.Parallel()
	// Inferring the fleet from SEAT ownership cannot work: a fleet where nobody
	// has claimed anything yet reads as no nodes at all, and every node then
	// takes every seat. Nothing here holds one, and node-a must still leave
	// node-b its part.
	f := newFleet(t)
	a := f.newHost("node-a", Config{Seats: numberedSeats(4)})
	a.renewNodePresence(f.ctx)
	f.present("node-b", time.Minute, placement.NodeProfile{})

	wantInt(t, a.Sweep(f.ctx).LiveNodes, 2, "live seat-running nodes")
	wantHeld(t, a, "s0", "s2")
}

func TestADeadPeersSeatsFallToTheRest(t *testing.T) {
	t.Parallel()
	// A dead node stops counting as soon as its presence lease lapses, which is
	// what lets the others take its seats instead of leaving them dark.
	f := newFleet(t)
	a := f.newHost("node-a", Config{})
	a.renewNodePresence(f.ctx)
	f.present("node-b", 5*time.Second, placement.NodeProfile{})
	a.Sweep(f.ctx)
	wantHeld(t, a, "ceo", "ops")

	f.clock.Advance(6 * time.Second)
	wantInt(t, a.Sweep(f.ctx).LiveNodes, 1, "live nodes after the peer died")
	wantHeld(t, a, "ceo", "eng", "ops")
}

func TestANodeTakesOnlyWhatFallsToIt(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	a := f.newHost("node-a", Config{Seats: numberedSeats(10)})
	a.renewNodePresence(f.ctx)
	f.present("node-b", time.Minute, placement.NodeProfile{})
	f.present("node-c", time.Minute, placement.NodeProfile{})

	// However many passes, while the others are still given their time.
	for range 6 {
		a.Sweep(f.ctx)
	}
	wantInt(t, len(a.Held()), 4, "seats held of ten, by one node of three")
}

// rosterCut fails only the listing of the live nodes: everything a pass would do
// next still answers, so what it does not do is its own choice.
type rosterCut struct {
	coord.Backend
	cut atomic.Bool
}

func (r *rosterCut) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	if class == coord.ClassNode && r.cut.Load() {
		return nil, coord.ErrUnavailable
	}
	return r.Backend.ListLive(ctx, class)
}

// Invariant 3: a pass that cannot read who else is live takes and gives nothing.
func TestAPassThatCannotReadTheFleetTakesAndGivesNothing(t *testing.T) {
	t.Parallel()
	// What falls to a node rests on who else is there. Taken for a fleet of one,
	// an unreadable roster turns every node into "everything is mine" at the same
	// moment; the last one known may be a node short, or a node over. That one is
	// good for one thing: a seat pinned to a peer is not reported lost because the
	// store blinked.
	f := newFleet(t)
	store := &rosterCut{Backend: f.store}
	seats := placed(map[string]placement.SeatPlacement{"pin": {Node: "node-b"}},
		"s0", "s1", "s2", "s3", "s4", "s5", "s6", "s7", "pin")
	a := f.newHost("node-a", Config{Backend: store, ClaimLimit: 8, Seats: seats})
	b := f.newHost("node-b", Config{Seats: seats})
	a.renewNodePresence(f.ctx)

	store.cut.Store(true)
	wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed before the fleet was ever read")
	store.cut.Store(false)
	a.Sweep(f.ctx)
	wantInt(t, len(a.Held()), 8, "seats held alone")

	b.renewNodePresence(f.ctx)
	wantStrings(t, b.Sweep(f.ctx).Claimed, []string{"pin"}, "taken by the peer that joined")
	wantInt(t, len(a.Sweep(f.ctx).Lost), 1, "seats given to it")
	wantInt(t, len(b.Sweep(f.ctx).Claimed), 1, "given seats it took")
	store.cut.Store(true)
	result := a.Sweep(f.ctx)
	wantStrings(t, result.Lost, nil, "given while the fleet cannot be read")
	wantStrings(t, result.Unplaceable, nil, "unplaceable while the fleet cannot be read")
	store.cut.Store(false)
	wantInt(t, len(a.Sweep(f.ctx).Lost), 1, "seats given once it can")
}

// Invariant 2: the profile rides on presence, and a seat claim must not
// blank it.
func TestASeatClaimDoesNotBlankThePresenceProfile(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	h := f.newHost("node-a", Config{
		Seats:   seatsNamed("ceo"),
		Profile: placement.NodeProfile{Labels: map[string]string{"zone": "eu"}},
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantHeld(t, h, "ceo")

	presence := f.leaseOf(coord.NodeResource("node-a"))
	if presence == nil {
		t.Fatal("presence lease is gone")
	}
	profile, ok := placement.FromLease(*presence)
	if !ok || profile.Labels["zone"] != "eu" {
		t.Fatalf("presence profile = %+v, want zone=eu; a seat claim carrying an empty "+
			"payload must not un-label the node", profile)
	}
	// And the seat row says nothing about what this node IS: a second,
	// staler answer to the question presence already answers.
	seat := f.leaseOf(seatResource("ceo"))
	if seat == nil || len(seat.Meta) != 0 {
		t.Fatalf("seat lease meta = %v, want none", seat.Meta)
	}
}

func TestTheProfileIsResentOnEveryPresenceRenew(t *testing.T) {
	t.Parallel()
	// Written once at claim, a label or role change would not reach peers
	// until the presence lease lapsed. The process describes itself afresh
	// every heartbeat instead.
	f := newFleet(t)
	first := f.newHost("node-a", Config{
		Owner:   "node-a:incarnation",
		Profile: placement.NodeProfile{Labels: map[string]string{"zone": "eu"}},
	})
	first.renewNodePresence(f.ctx)

	relabelled := f.newHost("node-a", Config{
		Owner:   "node-a:incarnation", // the same process, reconfigured
		Profile: placement.NodeProfile{Labels: map[string]string{"zone": "us"}},
	})
	relabelled.renewNodePresence(f.ctx)

	profile, _ := placement.FromLease(*f.leaseOf(coord.NodeResource("node-a")))
	if profile.Labels["zone"] != "us" {
		t.Fatalf("presence labels = %v, want zone=us", profile.Labels)
	}
}

// --- draining --------------------------------------------------------------

// Invariant 2: presence is released on drain and NOT renewed while draining.
func TestADrainingNodeStaysOutOfTheFleetCount(t *testing.T) {
	t.Parallel()
	// Counted, a draining node would have its own seats fall back to it as it
	// gives them up, each waiting for a node that will never claim again. On the
	// posture-shed path, which can last minutes, that is real stranded work.
	f := newFleet(t)
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo")})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	if f.leaseOf(coord.NodeResource("node-a")) == nil {
		t.Fatal("the node never registered presence")
	}

	h.BeginDrain(f.ctx)
	if f.leaseOf(coord.NodeResource("node-a")) != nil {
		t.Fatal("BeginDrain kept presence")
	}
	// The heartbeat loop keeps ticking through a drain — that is what keeps
	// held seats alive while their turns finish.
	h.Heartbeat(f.ctx)
	if f.leaseOf(coord.NodeResource("node-a")) != nil {
		t.Fatal("the heartbeat re-announced a draining node, putting it back among the nodes " +
			"seats fall to")
	}
	wantHeld(t, h, "ceo")
}

func TestDrainingStopsClaimingButKeepsHolding(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	h := f.newHost("node-a", Config{ClaimLimit: 1})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	held := h.Held()
	wantInt(t, len(held), 1, "seats held before the drain")

	h.BeginDrain(f.ctx)
	result := h.Sweep(f.ctx)
	wantInt(t, len(result.Claimed), 0, "seats claimed while draining")
	wantStrings(t, h.Held(), held, "held after a draining sweep")
	wantInt(t, len(h.Heartbeat(f.ctx)), 0, "seats lost while draining")
}

func TestResumingFromAShedAnnouncesTheNodeAgain(t *testing.T) {
	t.Parallel()
	// A node that shed its seats on config divergence and then converged
	// has to rejoin, or it sits out until it restarts.
	f := newFleet(t)
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo")})
	h.renewNodePresence(f.ctx)
	h.BeginDrain(f.ctx)
	if f.leaseOf(coord.NodeResource("node-a")) != nil {
		t.Fatal("BeginDrain kept presence")
	}

	h.ResumeClaiming(f.ctx)
	if f.leaseOf(coord.NodeResource("node-a")) == nil {
		t.Fatal("a resumed node never re-announced itself")
	}
}

func TestADrainingNodeGivesNoSeatAwayBesides(t *testing.T) {
	t.Parallel()
	// ReleaseAll is already giving every seat back; evening the fleet out on top
	// of it only slows the drain down and logs a move that is not happening.
	f := newFleet(t)
	a := f.newHost("node-a", Config{})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	f.present("node-b", time.Minute, placement.NodeProfile{})

	a.BeginDrain(f.ctx)
	result := a.Sweep(f.ctx)
	wantInt(t, len(result.Lost), 0, "seats given while draining")
	wantInt(t, len(a.Held()), 3, "seats still held while draining")
}

// --- claiming: rate, stickiness, backoff -----------------------------------

// Invariant 8: claims are rate-limited per sweep.
func TestClaimsAreRateLimitedPerSweep(t *testing.T) {
	t.Parallel()
	// The limiter is MCP spawn cost, not the lease. A node absorbing a dead
	// peer's seats all at once would fork that many subprocess trees in a
	// single tick.
	f := newFleet(t)
	h := f.newHost("node-a", Config{Seats: numberedSeats(10), ClaimLimit: 3})
	h.renewNodePresence(f.ctx)

	for i, want := range []int{3, 3, 3, 1} {
		got := len(h.Sweep(f.ctx).Claimed)
		if got != want {
			t.Fatalf("sweep %d claimed %d seats, want %d", i, got, want)
		}
	}
	wantInt(t, len(h.Held()), 10, "seats held after four sweeps")
}

// Invariant 7: a free seat goes back to the node its lease last named.
func TestARestartedNodeGetsItsSeatsBack(t *testing.T) {
	t.Parallel()
	// A restart should land seats back where their MCP children were already
	// spawned and their boxes kept. Without the hint every one of these falls to
	// the other node, seat for seat.
	f := newFleet(t)
	seats := seatsNamed("alpha", "beta", "gamma", "delta")
	for handle, node := range map[string]string{
		"alpha": "node-b", "beta": "node-a", "delta": "node-b", "gamma": "node-a",
	} {
		f.seedHint(handle, node)
	}
	a, b := f.newHost("node-a", Config{Seats: seats}), f.newHost("node-b", Config{Seats: seats})
	a.renewNodePresence(f.ctx)
	b.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	b.Sweep(f.ctx)
	wantHeld(t, a, "beta", "gamma")
	wantHeld(t, b, "alpha", "delta")
}

// Invariant 7: the hint of a node that is gone gates nothing.
func TestAStaleHintNeverBlocksAClaim(t *testing.T) {
	t.Parallel()
	// The hint outlives the node that set it. Waiting for that one would strand
	// every seat a dead node used to hold, permanently.
	f := newFleet(t)
	f.seedHint("alpha", "dead-node")
	f.seedHint("beta", "dead-node")

	survivor := f.newHost("node-b", Config{Seats: seatsNamed("alpha", "beta")})
	survivor.renewNodePresence(f.ctx)
	survivor.Sweep(f.ctx)
	wantHeld(t, survivor, "alpha", "beta")
}

// Invariant 8: a failed acquire backs this node off the seat for one TTL.
func TestAFailedAcquireIsNotRetriedEverySweep(t *testing.T) {
	t.Parallel()
	// Retrying a config-shaped failure every 5 s spins at the cost of an
	// MCP fork each time, and the seat is dark throughout either way.
	f := newFleet(t)
	hooks := &hookLog{acquireErr: func(string, int) error { return errors.New("bad mcp command") }}
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo"), Hooks: hooks})
	h.renewNodePresence(f.ctx)

	h.Sweep(f.ctx)
	wantStrings(t, hooks.acquired(), []string{"ceo"}, "acquire attempts")
	wantHeld(t, h)

	h.Sweep(f.ctx)
	h.Sweep(f.ctx)
	wantStrings(t, hooks.acquired(), []string{"ceo"}, "acquire attempts while backed off")
}

func TestTheAcquireBackoffIsOneTTLAndExpires(t *testing.T) {
	t.Parallel()
	// Deliberately not permanent: the cause is often config, and config
	// changes.
	f := newFleet(t)
	hooks := &hookLog{acquireErr: func(string, int) error { return errors.New("bad mcp command") }}
	h := f.newHost("node-a", Config{
		Seats: seatsNamed("ceo"), Hooks: hooks, TTL: 30 * time.Second,
	})
	if h.acquireBackoff != 30*time.Second {
		t.Fatalf("acquire backoff = %s, want one TTL", h.acquireBackoff)
	}
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	f.clock.Advance(29 * time.Second)
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantStrings(t, hooks.acquired(), []string{"ceo"}, "attempts inside the backoff")

	f.clock.Advance(2 * time.Second)
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantStrings(t, hooks.acquired(), []string{"ceo", "ceo"}, "attempts after the backoff")
}

// Invariant 8: a claim counts only once the acquire hook succeeded.
func TestASeatWhoseAcquireFailedIsNotReportedAsClaimed(t *testing.T) {
	t.Parallel()
	// Claimed is the pass's ledger, and it counted seats nothing runs.
	// Appending before the hook meant a failed takeover still burned a
	// claim slot and still logged as claimed.
	f := newFleet(t)
	hooks := &hookLog{acquireErr: func(string, int) error { return errors.New("no such MCP command") }}
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo"), Hooks: hooks})
	h.renewNodePresence(f.ctx)

	result := h.Sweep(f.ctx)
	wantHeld(t, h)
	wantInt(t, len(result.Claimed), 0, "seats reported as claimed")
	wantStrings(t, hooks.released(), []string{"ceo:acquire_failed"}, "releases")
}

// --- giving seats back: the other half of placement ------------------------

func TestANodeThatBootedAloneMakesRoomWhenAPeerJoins(t *testing.T) {
	t.Parallel()
	// Claiming alone converges only for a fleet that SHRINKS. A node that
	// booted first holds every seat, and a peer joining later finds none free,
	// held by a node with no reason to let go. Without the give-back, adding a
	// node to a running company does nothing at all until something dies.
	f := newFleet(t)
	a := f.newHost("node-a", Config{})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	wantHeld(t, a, "ceo", "eng", "ops")

	b := f.newHost("node-b", Config{})
	b.renewNodePresence(f.ctx)

	result := a.Sweep(f.ctx)
	wantInt(t, len(a.Held()), 2, "seats held after the give-back")
	wantInt(t, len(result.Lost), 1, "seats handed back")

	b.Sweep(f.ctx)
	wantInt(t, len(b.Held()), 1, "seats the peer could take")
	all := append(a.Held(), b.Held()...)
	wantInt(t, len(all), 3, "seats served across the fleet")
}

func TestTheGiveBackSettlesInsteadOfPingPonging(t *testing.T) {
	t.Parallel()
	// A seat is given only where the taker ends up well under the giver, so
	// what was given is never worth giving back. A rebalance that oscillated
	// would respawn MCP children on every tick forever.
	f := newFleet(t)
	a := f.newHost("node-a", Config{Seats: numberedSeats(5)})
	b := f.newHost("node-b", Config{Seats: numberedSeats(5)})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx) // alone: takes all five
	b.renewNodePresence(f.ctx)

	for range 8 {
		a.Sweep(f.ctx)
		b.Sweep(f.ctx)
	}
	held := append(a.Held(), b.Held()...)
	wantInt(t, len(held), 5, "seats served across the fleet")
	if len(a.Held()) > 3 || len(b.Held()) > 3 {
		t.Fatalf("five seats on two nodes rest uneven: a=%v b=%v", a.Held(), b.Held())
	}

	beforeA, beforeB := a.Held(), b.Held()
	a.Sweep(f.ctx)
	b.Sweep(f.ctx)
	wantStrings(t, a.Held(), beforeA, "node-a after a settled round")
	wantStrings(t, b.Held(), beforeB, "node-b after a settled round")
}

// Invariant 8: give-backs are rate-limited too.
func TestTheGiveBackIsRateLimitedLikeClaiming(t *testing.T) {
	t.Parallel()
	// A release is an MCP teardown here and a spawn on whoever takes it.
	// Shedding eight seats in one tick would fork the whole company's
	// subprocess trees twice inside a second, for a rebalance nothing is
	// waiting on — no seat is dark while it is held by the wrong node.
	f := newFleet(t)
	a := f.newHost("node-a", Config{Seats: numberedSeats(10)})
	a.renewNodePresence(f.ctx)
	for range 4 {
		a.Sweep(f.ctx) // alone, claim-limited: ends up holding all ten
	}
	wantInt(t, len(a.Held()), 10, "seats held alone")

	for _, node := range []string{"node-b", "node-c", "node-d"} {
		f.present(node, time.Minute, placement.NodeProfile{})
	}

	result := a.Sweep(f.ctx)
	wantInt(t, len(result.Lost), ReleaseLimitPerSweep, "seats shed in one pass")
	wantInt(t, len(a.Held()), 10-ReleaseLimitPerSweep, "seats still held")
}

// THE GIVER NAMES THE NODE A SEAT GOES TO, in its lease and before it lets go: the
// hint would otherwise still name the giver, and every node would deal the seat
// straight back to it.
//
// Mutation: release without naming, and node-a takes ceo back.
func TestAGivenSeatIsNamedToTheNodeItGoesTo(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	hooks := &hookLog{}
	a := f.newHost("node-a", Config{Hooks: hooks})
	b := f.newHost("node-b", Config{})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	b.renewNodePresence(f.ctx)

	wantStrings(t, a.Sweep(f.ctx).Lost, []string{"ceo"}, "given")
	wantStrings(t, hooks.released(), []string{"ceo:rebalance"}, "releases")
	if f.leaseOf(seatResource("ceo")) != nil {
		t.Fatal("the given seat is still leased, so nobody can take it")
	}
	if named := f.lastNode("ceo"); named != "node-b" {
		t.Fatalf("ceo's lease last named %q, want the node it was given to", named)
	}
	wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed by the node that gave it")
	wantStrings(t, b.Sweep(f.ctx).Claimed, []string{"ceo"}, "claimed by the node it was given to")
}

// A SEAT THAT CANNOT BE NAMED LEAVES ALL THE SAME: its teardown is done, and a
// lease kept for the sake of a hint is an agent nobody runs.
func TestAGivenSeatLeavesThoughItCouldNotBeNamed(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	store := &claimCut{Backend: f.store}
	a := f.newHost("node-a", Config{Backend: store})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	f.present("node-b", time.Hour, placement.NodeProfile{})

	store.cut.Store(true)
	wantStrings(t, a.Sweep(f.ctx).Lost, []string{"ceo"}, "given")
	if f.leaseOf(seatResource("ceo")) != nil {
		t.Fatal("a seat that could not be named kept its lease")
	}
}

// claimCut refuses to answer a claim of a seat, a held one's too.
type claimCut struct {
	coord.Backend
	cut atomic.Bool
}

func (c *claimCut) TryAcquire(ctx context.Context, resource string,
	opts coord.AcquireOptions) (*coord.Lease, coord.Refusal, error) {

	if c.cut.Load() && coord.ClassSeat.Holds(resource) {
		return nil, "", coord.ErrUnavailable
	}
	return c.Backend.TryAcquire(ctx, resource, opts)
}

// --- the org changing underneath -------------------------------------------

func TestADecommissionedRoleIsReleased(t *testing.T) {
	t.Parallel()
	// Seats are read fresh each sweep: a live config apply can delete a
	// role, and holding its lease afterwards would look like ownership of
	// something that no longer exists.
	f := newFleet(t)
	var live atomic.Value
	live.Store([]string{"ceo", "eng"})
	h := f.newHost("node-a", Config{Seats: func() []placement.Seat {
		return seatsNamed(live.Load().([]string)...)()
	}})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantAdmits(t, h, "eng", true)

	live.Store([]string{"ceo"})
	result := h.Sweep(f.ctx)
	wantAdmits(t, h, "eng", false)
	wantAdmits(t, h, "ceo", true)
	wantStrings(t, result.Lost, []string{"eng"}, "released")
}

func TestAnUnreadableOrgChangesNothing(t *testing.T) {
	t.Parallel()
	// Reading the org as "no seats" is the one misreading with a
	// catastrophic direction: every role on this node would be
	// decommissioned at once.
	f := newFleet(t)
	var broken atomic.Bool
	h := f.newHost("node-a", Config{Seats: func() []placement.Seat {
		if broken.Load() {
			panic("the org is mid-apply")
		}
		return seatsNamed("ceo", "eng", "ops")()
	}})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantHeld(t, h, "ceo", "eng", "ops")

	broken.Store(true)
	h.Sweep(f.ctx)
	wantHeld(t, h, "ceo", "eng", "ops")
}

func TestSeatLocksDoNotAccumulateForever(t *testing.T) {
	t.Parallel()
	// One mutex per handle EVER seen, including every seat a live config
	// apply removed — unbounded growth in a long-lived process.
	f := newFleet(t)
	var live atomic.Value
	live.Store([]string{"ceo", "eng", "ops"})
	h := f.newHost("node-a", Config{Seats: func() []placement.Seat {
		return seatsNamed(live.Load().([]string)...)()
	}})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantInt(t, len(h.seatLocks), 3, "seat locks")

	live.Store([]string{"ceo"})
	h.Sweep(f.ctx)
	wantInt(t, len(h.seatLocks), 1, "seat locks after the org shrank")
}

// --- placement -------------------------------------------------------------

func placed(pinned map[string]placement.SeatPlacement, handles ...string) func() []placement.Seat {
	return func() []placement.Seat {
		out := make([]placement.Seat, 0, len(handles))
		for _, h := range handles {
			out = append(out, placement.Seat{ID: testSeatID(h), Handle: h, Placement: pinned[h]})
		}
		return out
	}
}

func TestANodeNeverClaimsASeatPinnedElsewhere(t *testing.T) {
	t.Parallel()
	// The whole point of a pin, and the reason the protocol version moved:
	// a build that ignores placement claims it and SUCCEEDS, because the
	// lease is only a mutex.
	f := newFleet(t)
	seats := placed(map[string]placement.SeatPlacement{"eng": {Node: "node-b"}}, "ceo", "eng")
	a := f.newHost("node-a", Config{Seats: seats})
	b := f.newHost("node-b", Config{Seats: seats})
	a.renewNodePresence(f.ctx)
	b.renewNodePresence(f.ctx)

	a.Sweep(f.ctx)
	if slicesContains(a.Held(), "eng") {
		t.Fatal("node-a claimed a seat pinned to node-b")
	}
	b.Sweep(f.ctx)
	if !slicesContains(b.Held(), "eng") {
		t.Fatal("node-b never claimed the seat pinned to it")
	}
}

func TestALabelSelectorMatchesTheNodesOwnLabels(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	seats := placed(map[string]placement.SeatPlacement{
		"gpu": {Labels: map[string]string{"gpu": "true"}},
	}, "gpu")
	big := f.newHost("big", Config{
		Seats: seats, Profile: placement.NodeProfile{Labels: map[string]string{"gpu": "true"}},
	})
	small := f.newHost("small", Config{
		Seats: seats, Profile: placement.NodeProfile{Labels: map[string]string{"gpu": "false"}},
	})
	big.renewNodePresence(f.ctx)
	small.renewNodePresence(f.ctx)

	small.Sweep(f.ctx)
	wantHeld(t, small)
	big.Sweep(f.ctx)
	wantHeld(t, big, "gpu")
}

func TestASeatNobodyMatchesIsReportedAndLeftAlone(t *testing.T) {
	t.Parallel()
	// Not widened. Widening the selector is precisely what the operator
	// asked the engine not to do — so the seat goes unserved and the sweep
	// says so, which is the only way anyone finds out.
	f := newFleet(t)
	h := f.newHost("node-a", Config{Seats: placed(map[string]placement.SeatPlacement{
		"gpu": {Labels: map[string]string{"gpu": "true"}},
	}, "ceo", "gpu")})
	h.renewNodePresence(f.ctx)

	result := h.Sweep(f.ctx)
	wantStrings(t, result.Unplaceable, []string{"gpu"}, "unplaceable")
	wantHeld(t, h, "ceo")
}

func TestASeatThatStopsMatchingIsHandedBack(t *testing.T) {
	t.Parallel()
	// A live apply narrows the selector under a node that is holding the
	// seat. Voluntary, so the in-flight turn finishes — but it must happen,
	// or an eligible peer can never take it.
	f := newFleet(t)
	var pin atomic.Value
	pin.Store(placement.SeatPlacement{})
	hooks := &hookLog{}
	h := f.newHost("node-a", Config{
		Hooks: hooks,
		Seats: func() []placement.Seat {
			return []placement.Seat{{ID: testSeatID("ceo"), Handle: "ceo",
				Placement: pin.Load().(placement.SeatPlacement)}}
		},
	})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantHeld(t, h, "ceo")

	pin.Store(placement.SeatPlacement{Node: "node-b"})
	result := h.Sweep(f.ctx)
	wantHeld(t, h)
	wantStrings(t, hooks.released(), []string{"ceo:placement"}, "releases")
	wantStrings(t, result.Lost, []string{"ceo"}, "lost")
}

func TestAnIngressOnlyNodeClaimsNothingButIsStillPresent(t *testing.T) {
	t.Parallel()
	// It must be visible to the fleet (the dashboard lists it, and it holds
	// worker duties if it has that role) while no seat ever falls to it.
	f := newFleet(t)
	counter := &readCounter{Backend: f.store}
	ingress := f.newHost("ingress", Config{
		Backend: counter,
		Seats:   seatsNamed("ceo", "eng"),
		Profile: placement.NodeProfile{Roles: placement.Roles(placement.RoleIngress)},
	})
	ingress.renewNodePresence(f.ctx)
	ingress.Sweep(f.ctx)
	wantHeld(t, ingress)

	worker := f.newHost("node-b", Config{Seats: seatsNamed("ceo", "eng")})
	worker.renewNodePresence(f.ctx)
	// Free as they are, it lists no lease for seats that are not its to take.
	ingress.Sweep(f.ctx)
	if n := counter.seats.Load(); n != 0 {
		t.Errorf("a node that runs no seats listed their leases %d times", n)
	}
	// Two live nodes, but only one runs seats, so both fall to it.
	wantInt(t, worker.Sweep(f.ctx).LiveNodes, 1, "live seat-running nodes")
	wantHeld(t, worker, "ceo", "eng")
}

// satellite is a seats-only node labelled for exactly one pinned seat — the
// shape a one-agent satellite (or a pod per seat) runs.
func satellite(label string) placement.NodeProfile {
	return placement.NodeProfile{
		Roles:  placement.Roles(placement.RoleSeats),
		Labels: map[string]string{"seat": label},
	}
}

// pinnedTo is the placement satellite(label) is the only match for.
func pinnedTo(label string) placement.SeatPlacement {
	return placement.SeatPlacement{Labels: map[string]string{"seat": label}}
}

// A PINNED SEAT IS NEVER CROWDED OUT. The satellite may run its pinned seat and
// every unpinned one, and by a count it might fill up on those first: they sort
// before it, and no other node may take the one it left. Every node would report a
// healthy sweep with an agent served by nobody.
func TestAPinnedSeatIsNeverCrowdedOutByUnpinnedOnes(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	seats := placed(map[string]placement.SeatPlacement{"zed": pinnedTo("zed")}, "aaron", "bob", "carl", "zed")

	sat := f.newHost("sat-zed", Config{Seats: seats, Profile: satellite("zed")})
	core1 := f.newHost("core-1", Config{Seats: seats})
	core2 := f.newHost("core-2", Config{Seats: seats})
	hosts := []*Host{sat, core1, core2}
	for _, h := range hosts {
		h.renewNodePresence(f.ctx)
	}

	// The satellite sweeps first — a race any boot order can produce.
	for range 3 {
		for _, h := range hosts {
			if result := h.Sweep(f.ctx); len(result.Unplaceable) > 0 {
				t.Fatalf("%s reports %v unplaceable, but a live node matches every seat",
					h.nodeID, result.Unplaceable)
			}
		}
	}

	if !slicesContains(sat.Held(), "zed") {
		t.Fatalf("the pinned seat is held by nobody: sat-zed holds %v, core-1 %v, core-2 %v",
			sat.Held(), core1.Held(), core2.Held())
	}
	wantServedOnce(t, []string{"aaron", "bob", "carl", "zed"}, hosts...)
}

// One pod per seat, every seat pinned to its own pod, and a core that runs no
// seats at all: each pod holds exactly its own seat and nothing else.
func TestEveryPodHoldsExactlyItsOwnPinnedSeat(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	handles := []string{"ana", "bob", "cy"}
	pins := map[string]placement.SeatPlacement{}
	for _, handle := range handles {
		pins[handle] = pinnedTo(handle)
	}
	seats := placed(pins, handles...)

	var hosts []*Host
	for _, handle := range handles {
		pod := f.newHost("pod-"+handle, Config{Seats: seats, Profile: satellite(handle)})
		pod.renewNodePresence(f.ctx)
		hosts = append(hosts, pod)
	}
	core := f.newHost("core", Config{Seats: seats, Profile: placement.NodeProfile{
		Roles: placement.Roles(placement.RoleData, placement.RoleIngress, placement.RoleWorkers),
	}})
	core.renewNodePresence(f.ctx)

	for range 2 {
		for _, h := range append(slices.Clone(hosts), core) {
			h.Sweep(f.ctx)
		}
	}
	for i, pod := range hosts {
		wantHeld(t, pod, handles[i])
	}
	wantHeld(t, core)
}

// The seats with the fewest possible holders are taken first, so a pass the
// claim limit cuts short has spent itself on the seats nobody else can run.
// The pinned seat sorts last here; a plain sorted walk would take an unpinned
// one.
func TestTheMostConstrainedSeatIsClaimedFirst(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	seats := placed(map[string]placement.SeatPlacement{"zed": pinnedTo("zed")}, "aaron", "bob", "zed")
	f.present("core-1", time.Hour, placement.NodeProfile{})
	sat := f.newHost("sat-zed", Config{Seats: seats, Profile: satellite("zed"), ClaimLimit: 1})
	sat.renewNodePresence(f.ctx)
	wantStrings(t, sat.Sweep(f.ctx).Claimed, []string{"zed"}, "first claim")
}

// AN UNDEAD SEAT GOES ON WEIGHING ON ITS NODE, and is given to nobody: this process
// may still be serving it, so a node that counted it gone would take on as much
// again beside a seat it cannot put down.
func TestAnUndeadSeatGoesOnWeighingOnItsNode(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	hooks := &hookLog{releaseErr: stuckTeardown("still consuming")}
	a := f.newHost("node-a", Config{Hooks: hooks, Seats: numberedSeats(4)})
	b := f.newHost("node-b", Config{Seats: numberedSeats(4)})
	a.renewNodePresence(f.ctx)
	b.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	b.Sweep(f.ctx)
	wantHeld(t, a, "s0", "s2")
	if a.Release(f.ctx, "s0", ReasonDrain) {
		t.Fatal("a release whose teardown failed reported proven")
	}

	for range 4 {
		wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed beside the undead seat")
		wantStrings(t, b.Sweep(f.ctx).Lost, nil, "given to a node with an undead seat")
	}
	wantStrings(t, a.Unproven(), []string{"s0"}, "undead")
	wantHeld(t, a, "s2")
	wantHeld(t, b, "s1", "s3")
}

// A SEAT A NODE CANNOT PUT DOWN KEEPS NO OTHER WITH IT. The fleet's one order names it to
// go, since no other node knows that it cannot: it stays, and the next goes in its place.
//
// Mutation: count it among those that can go, and it is the one given at every pass.
func TestASeatANodeCannotPutDownKeepsNoOtherWithIt(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	hooks := &hookLog{releaseErr: func(handle string, _ ReleaseReason, _ int) error {
		if handle == "s0" {
			return errors.New("still consuming")
		}
		return nil
	}}
	a := f.newHost("node-a", Config{Hooks: hooks, Seats: numberedSeats(4)})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	if a.Release(f.ctx, "s0", ReasonDrain) {
		t.Fatal("a release whose teardown failed reported proven")
	}
	b := f.newHost("node-b", Config{Seats: numberedSeats(4)})
	b.renewNodePresence(f.ctx)
	for range 3 {
		a.Sweep(f.ctx)
		b.Sweep(f.ctx)
	}
	wantStrings(t, a.Unproven(), []string{"s0"}, "undead")
	wantHeld(t, a, "s3")
	wantHeld(t, b, "s1", "s2")
}

// AN UNDEAD SEAT CROWDS NOTHING OUT. The satellite holds an unpinned seat and an
// undead one whose role it may no longer run, as its own pinned seat arrives and an
// idle core joins: the pinned one is claimed whatever else the satellite holds, and
// the unpinned one goes to the core, for as long as the teardown keeps failing.
func TestAnUndeadSeatNeverCrowdsOutAPinnedOne(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	var company atomic.Value
	company.Store([]placement.Seat{testSeat("aaron"), testSeat("x")})
	seats := func() []placement.Seat { return company.Load().([]placement.Seat) }
	hooks := &hookLog{releaseErr: func(handle string, _ ReleaseReason, _ int) error {
		if handle == "x" {
			return errors.New("still consuming")
		}
		return nil
	}}
	sat := f.newHost("sat-zed", Config{Seats: seats, Profile: satellite("zed"), Hooks: hooks})
	sat.renewNodePresence(f.ctx)
	sat.Sweep(f.ctx)
	wantHeld(t, sat, "aaron", "x")

	// At once: x is repinned to a node that is not live and will not tear
	// down, zed is added for this satellite, and an idle core joins.
	company.Store([]placement.Seat{
		testSeat("aaron"),
		{ID: testSeatID("x"), Handle: "x", Placement: placement.SeatPlacement{Node: "absent"}},
		{ID: testSeatID("zed"), Handle: "zed", Placement: pinnedTo("zed")},
	})
	core := f.newHost("core-1", Config{Seats: seats})
	core.renewNodePresence(f.ctx)

	for range 5 {
		for _, h := range []*Host{sat, core} {
			wantStrings(t, h.Sweep(f.ctx).Unplaceable, []string{"x"}, h.nodeID+" unplaceable")
		}
	}
	wantStrings(t, sat.Unproven(), []string{"x"}, "undead")
	wantHeld(t, sat, "zed")
	wantHeld(t, core, "aaron")
}

// A NODE THAT CANNOT SERVE ITS SEATS STEPS OUT OF PLACEMENT, and says so. It
// gives every seat back, and while its presence lease stays live a peer that
// went on counting it would leave them to it: they would sit unclaimed with no
// node reporting anything, and a seat pinned to it would never be called
// unplaceable. Advertised, its peer takes them and reports the pinned seat;
// recovered, it counts again and gets its part back.
func TestAWithdrawnNodesSeatsFallToItsPeers(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	seats := placed(map[string]placement.SeatPlacement{"pin": {Node: "node-a"}}, "s0", "s1", "s2", "s3", "pin")
	var fit atomic.Bool
	fit.Store(true)
	a := f.newHost("node-a", Config{Seats: seats, Serviceable: func(context.Context) (bool, string) {
		return fit.Load(), "estate unreachable"
	}})
	b := f.newHost("node-b", Config{Seats: seats})
	for _, h := range []*Host{a, b} {
		h.renewNodePresence(f.ctx)
	}
	sweepBoth := func() {
		for _, h := range []*Host{a, b} {
			h.Sweep(f.ctx)
		}
	}
	sweepBoth()
	wantHeld(t, a, "pin", "s1", "s3")
	wantHeld(t, b, "s0", "s2")

	fit.Store(false)
	sweepBoth()
	wantHeld(t, a)
	result := b.Sweep(f.ctx)
	wantInt(t, result.LiveNodes, 1, "nodes node-b counts")
	wantStrings(t, result.Unplaceable, []string{"pin"}, "unplaceable while node-a is withdrawn")
	wantHeld(t, b, "s0", "s1", "s2", "s3")

	fit.Store(true)
	for range 3 {
		sweepBoth()
	}
	wantHeld(t, a, "pin", "s0")
	wantHeld(t, b, "s1", "s2", "s3")
}

// A NODE THAT WITHDRAWS HOLDING NOTHING SAYS SO AT ONCE. No release
// advertises it then, so a peer would go on counting it until its next
// heartbeat and leave seats free for it that long.
func TestAWithdrawnNodeSaysSoAtOnceEvenHoldingNothing(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	seats := seatsNamed("ceo", "eng")
	a := f.newHost("node-a", Config{Seats: seats, Serviceable: func(context.Context) (bool, string) {
		return false, "estate unreachable"
	}})
	b := f.newHost("node-b", Config{Seats: seats})
	a.renewNodePresence(f.ctx)
	b.renewNodePresence(f.ctx)

	wantStrings(t, a.Sweep(f.ctx).Lost, nil, "given back by a node holding nothing")
	result := b.Sweep(f.ctx)
	wantInt(t, result.LiveNodes, 1, "nodes node-b counts")
	wantHeld(t, b, "ceo", "eng")
}

// wantServedOnce asserts every handle is held by exactly one of hosts.
func wantServedOnce(t *testing.T, handles []string, hosts ...*Host) {
	t.Helper()
	holders := map[string][]string{}
	for _, h := range hosts {
		for _, handle := range h.Held() {
			holders[handle] = append(holders[handle], h.nodeID)
		}
	}
	for _, handle := range handles {
		if len(holders[handle]) != 1 {
			t.Errorf("seat %q is held by %v, want exactly one node", handle, holders[handle])
		}
	}
}

// --- the mixed-version gate ------------------------------------------------

func TestAnOlderProtocolPeerIsReportedNotJustSilent(t *testing.T) {
	t.Parallel()
	// A node stalled by the upgrade gate must be distinguishable from one
	// whose peers simply hold every seat — otherwise a rolling upgrade that
	// has wedged looks exactly like a healthy full fleet.
	f := newFleet(t)
	old := f.newHost("old-node", Config{Seats: seatsNamed("ceo"), Protocol: 1})
	old.renewNodePresence(f.ctx)
	old.Sweep(f.ctx)

	fresh := f.newHost("new-node", Config{Seats: seatsNamed("ceo", "eng"), Protocol: 2})
	result := fresh.Sweep(f.ctx)

	wantInt(t, len(result.Claimed), 0, "claims beside an older peer")
	if !result.Blocked() || result.BlockedByProtocol != 1 {
		t.Fatalf("blocked_by_protocol = %d (blocked=%v), want 1", result.BlockedByProtocol, result.Blocked())
	}
}

func TestNothingToClaimIsNotReportedAsBlocked(t *testing.T) {
	t.Parallel()
	// The other half: peers holding everything is normal, not a stall.
	f := newFleet(t)
	a := f.newHost("node-a", Config{Seats: seatsNamed("ceo")})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)

	b := f.newHost("node-b", Config{Seats: seatsNamed("ceo")})
	b.renewNodePresence(f.ctx)
	result := b.Sweep(f.ctx)
	wantInt(t, len(result.Claimed), 0, "claims")
	if result.Blocked() {
		t.Fatal("peers holding everything was reported as a protocol block")
	}
}

func TestPresenceSurvivesAnOlderProtocolPeer(t *testing.T) {
	t.Parallel()
	// The gate exists for the rolling upgrade; it must not make the
	// upgrading node invisible during one. A node that cannot register
	// presence is missing from the membership read, with the seats it holds
	// and whatever else it says of itself.
	f := newFleet(t)
	if _, _, err := f.store.TryAcquire(f.ctx, seatResource("ceo"), coord.AcquireOptions{
		Owner: "old-node:1", TTL: time.Minute, Protocol: 1,
	}); err != nil {
		t.Fatalf("stage an old peer: %v", err)
	}
	// A second seat nobody holds, so the gate — not the old peer's hold on
	// "ceo" — is what refuses this node its seat claims.
	h := f.newHost("node-new", Config{Seats: seatsNamed("ceo", "eng"), Protocol: 2})

	h.renewNodePresence(f.ctx)
	if f.leaseOf(coord.NodeResource("node-new")) == nil {
		t.Fatal("the mixed-version gate refused a presence lease")
	}
	// Seat claims are still refused — that half of the gate stands.
	result := h.Sweep(f.ctx)
	wantInt(t, len(result.Claimed), 0, "claims")
	wantInt(t, result.BlockedByProtocol, 1, "protocol floor")
}

// floorCounter counts the protocol-floor reads a host makes.
type floorCounter struct {
	coord.Backend
	floors atomic.Int64
}

func (c *floorCounter) FleetProtocolFloor(ctx context.Context) (int, bool, error) {
	c.floors.Add(1)
	return c.Backend.FleetProtocolFloor(ctx)
}

// A SWEEP OVER SEATS ITS PEERS HOLD JUDGES NO GATE.
//
// The KV view that answers the fleet's protocol floor takes in every seat-lease
// write while asked, so a node asking every five seconds ingests the fleet's
// heartbeats (about 670 messages a second at ten thousand seats). An older node
// says its protocol on its own row, which each sweep reads anyway; one that is
// draining has no row, and only then is the floor read, once the gate has refused a
// claim and for as long as it would refuse the next.
func TestTheProtocolFloorIsReadOnlyOnceTheGateRefused(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	// The fleet speaks protocol 2 so that a protocol-1 lease below is the
	// OLDER build — the idiom of the gate's other cases here, since this
	// build's own protocol has nothing below it to stage.
	const fleet, older = 2, 1
	counter := &floorCounter{Backend: f.store}
	h := f.newHost("node-b", Config{Backend: counter, Seats: seatsNamed("ceo", "eng"), Protocol: fleet})
	h.renewNodePresence(f.ctx)
	hold := func(resource, owner string, protocol int) *coord.Lease {
		t.Helper()
		lease, _, err := f.store.TryAcquire(f.ctx, resource, coord.AcquireOptions{
			Owner: owner, TTL: time.Hour, Protocol: protocol, Ungated: true,
		})
		if err != nil || lease == nil {
			t.Fatalf("stage %s: lease=%v err=%v", resource, lease, err)
		}
		return lease
	}
	drop := func(lease *coord.Lease) {
		t.Helper()
		if ok, err := f.store.Release(f.ctx, lease.Resource, lease.Owner, lease.Epoch); err != nil || !ok {
			t.Fatalf("release %s: ok=%v err=%v", lease.Resource, ok, err)
		}
	}
	sweeps := func(what string, blockedBy int, floors int64) {
		t.Helper()
		counter.floors.Store(0)
		for range 3 {
			result := h.Sweep(f.ctx)
			wantInt(t, len(result.Claimed), 0, what+": claims")
			wantInt(t, result.BlockedByProtocol, blockedBy, what+": the floor it is blocked at")
		}
		if n := counter.floors.Load(); n != floors {
			t.Errorf("%s: three sweeps read the floor %d times, want %d", what, n, floors)
		}
	}

	ceo := hold(seatResource("ceo"), "draining:1", fleet)
	eng := hold(seatResource("eng"), "draining:1", fleet)
	sweeps("nodes that are leaving hold every seat", 0, 0)

	row := hold(coord.NodeResource("old"), "old:1", older)
	drop(eng)
	sweeps("a seat is free beside an older node's row", older, 0)

	// It begins to drain: no row, and a lease that still speaks for it.
	drop(row)
	drop(ceo)
	ceo = hold(seatResource("ceo"), "old:1", older)
	sweeps("beside an older node that is draining", older, 3)
	if profile, ok := placement.FromLease(presenceOf(t, f, "node-b")); !ok || !profile.Closed {
		t.Error("a node the gate holds back does not say that it takes no seat")
	}

	drop(ceo)
	counter.floors.Store(0)
	h.Sweep(f.ctx)
	wantHeld(t, h, "ceo", "eng")
	h.Sweep(f.ctx)
	if n := counter.floors.Load(); n != 1 {
		t.Errorf("once the older node is gone the floor was read %d times, want once", n)
	}
}

func TestSweepResultReportsBlockedOnlyWhenAFloorIsSet(t *testing.T) {
	t.Parallel()
	if (SweepResult{LiveNodes: 1}).Blocked() {
		t.Error("an unset floor read as blocked")
	}
	if !(SweepResult{BlockedByProtocol: 1}).Blocked() {
		t.Error("a set floor did not read as blocked")
	}
}

// --- lifecycle -------------------------------------------------------------

func TestStartClaimsBeforeTheLoopsSpin(t *testing.T) {
	t.Parallel()
	// Boot must not be eventually-consistent: the first sweep runs
	// synchronously inside Start, so a node is useful the moment it reports
	// started.
	f := newFleet(t)
	h := f.newHost("node-a", Config{
		Seats: seatsNamed("ceo"), SweepInterval: time.Hour, HeartbeatInterval: time.Hour,
	})
	h.Start(f.ctx)
	wantAdmits(t, h, "ceo", true)

	h.Stop(f.ctx)
	wantHeld(t, h)
}

func TestStopReleasesPresenceSoPeersCountItNoMore(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	a := f.newHost("node-a", Config{
		Seats: seatsNamed("ceo"), SweepInterval: time.Hour, HeartbeatInterval: time.Hour,
	})
	b := f.newHost("node-b", Config{Seats: seatsNamed("ceo")})
	a.Start(f.ctx)
	b.renewNodePresence(f.ctx)
	wantInt(t, b.Sweep(f.ctx).LiveNodes, 2, "live nodes")

	a.Stop(f.ctx)
	wantInt(t, b.Sweep(f.ctx).LiveNodes, 1, "live nodes after node-a stopped")
}

func TestStartAndStopAreIdempotent(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	h := f.newHost("node-a", Config{
		Seats: seatsNamed("ceo"), SweepInterval: time.Hour, HeartbeatInterval: time.Hour,
	})
	h.Start(f.ctx)
	h.Start(f.ctx) // a second start is a no-op, not a second pair of loops
	h.Stop(f.ctx)
	h.Stop(f.ctx)
	wantHeld(t, h)
}

func TestStartStopsWithItsContext(t *testing.T) {
	t.Parallel()
	// The loops are owned: cancelling the context that started them ends
	// them, so an engine that drops a host does not leak two goroutines.
	f := newFleet(t)
	ctx, cancel := context.WithCancel(f.ctx)
	h := f.newHost("node-a", Config{
		Seats: seatsNamed("ceo"), SweepInterval: time.Millisecond, HeartbeatInterval: time.Millisecond,
	})
	h.Start(ctx)
	cancel()
	h.wg.Wait() // returns only when both loops have exited
	h.Stop(f.ctx)
}

// --- bookkeeping -----------------------------------------------------------

func TestSweepReportsWhatItReleased(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	var live atomic.Value
	live.Store([]string{"ceo", "eng"})
	h := f.newHost("node-a", Config{Seats: func() []placement.Seat {
		return seatsNamed(live.Load().([]string)...)()
	}})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	live.Store([]string{"eng"})
	wantStrings(t, h.Sweep(f.ctx).Lost, []string{"ceo"}, "lost")
}

func TestHeartbeatLossesReachTheLastSweep(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo")})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)

	epoch, _ := h.EpochFor("ceo")
	f.peerTakes("ceo", "peer:1", h.Owner(), epoch)
	wantStrings(t, h.Heartbeat(f.ctx), []string{"ceo"}, "lost")

	last, ok := h.LastSweep()
	if !ok {
		t.Fatal("there was no last sweep to update")
	}
	wantStrings(t, last.Lost, []string{"ceo"}, "last sweep lost")
}

func TestHeartbeatLossesDoNotErasePassLosses(t *testing.T) {
	t.Parallel()
	// Two writers, one list. The heartbeat used to REPLACE it, so a node
	// that shed seats to rebalance and then lost another to a peer
	// reported only the last thing that happened — the shed seats
	// vanished from the record entirely, on the one surface an operator
	// reads to find out where a company's seats went.
	f := newFleet(t)
	a := f.newHost("node-a", Config{Seats: seatsNamed("ceo", "eng")})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	wantHeld(t, a, "ceo", "eng")

	// A peer arrives, so the fair share halves and this pass sheds one.
	f.present("node-b", time.Minute, placement.NodeProfile{})
	shed := a.Sweep(f.ctx).Lost
	if len(shed) != 1 {
		t.Fatalf("the rebalancing pass shed %v, want exactly one seat", shed)
	}

	// Then the seat it kept is taken out from under it.
	kept := a.Held()[0]
	epoch, _ := a.EpochFor(kept)
	f.peerTakes(kept, "peer:1", a.Owner(), epoch)
	wantStrings(t, a.Heartbeat(f.ctx), []string{kept}, "lost to the peer")

	last, ok := a.LastSweep()
	if !ok {
		t.Fatal("there was no last sweep to amend")
	}
	want := append(slices.Clone(shed), kept)
	slices.Sort(want)
	got := slices.Clone(last.Lost)
	slices.Sort(got)
	wantStrings(t, got, want, "everything this node stopped holding")
}

func TestAStoredSweepDoesNotAliasTheReturnedOne(t *testing.T) {
	t.Parallel()
	// The aliasing that caused the race: Sweep stored a POINTER to the
	// same value it returned, so a heartbeat appending to the host's copy
	// wrote into a slice the caller was still reading. Provoked here
	// single-threaded — a race detector only sees it when the two
	// genuinely overlap, which needs a store failure to arrange.
	f := newFleet(t)
	h := f.newHost("node-a", Config{Seats: seatsNamed("ceo")})
	h.renewNodePresence(f.ctx)
	returned := h.Sweep(f.ctx)

	epoch, _ := h.EpochFor("ceo")
	f.peerTakes("ceo", "peer:1", h.Owner(), epoch)
	h.Heartbeat(f.ctx)

	if len(returned.Lost) != 0 {
		t.Errorf("the value Sweep returned grew to %v — the host is writing "+
			"through the caller's copy", returned.Lost)
	}
	if returned.Held != 1 {
		t.Errorf("the value Sweep returned now reports Held=%d, want the 1 it "+
			"returned with", returned.Held)
	}
}

func slicesContains(haystack []string, needle string) bool {
	return slices.Contains(haystack, needle)
}

// renewCut fails only Renew, leaving claims and reads working. A store that
// is degraded rather than down — a renew timing out under load while a claim
// on a different code path still answers — which is the shape that produces
// the thrash below. coordtest.Faulty breaks everything at once and cannot
// express it.
type renewCut struct {
	coord.Backend
	cut atomic.Bool
}

func (r *renewCut) Renew(
	ctx context.Context, resource, owner string, epoch int64, ttl time.Duration,
) (bool, error) {
	if r.cut.Load() {
		return false, coord.ErrUnavailable
	}
	return r.Backend.Renew(ctx, resource, owner, epoch, ttl)
}

// A SEAT A NODE CANNOT KEEP GOES TO A PEER AT ONCE, where the store answers the node and its
// renewals fail all the same, whether the last does too or is answered once the lease is gone.
// Dealt back, it was claimed at epochs 107, 108 and 109 in six seconds of the fleet suite, its
// runtime respawned and its work abandoned each time, and the healthy node beside it never got it.
//
// Mutations: count nothing against this node, and its peers go on dealing it the seat; or only a
// renewal that fails as the lease is lost.
func TestASeatANodeCannotKeepGoesToAPeerAtOnce(t *testing.T) {
	t.Parallel()
	for name, answered := range map[string]bool{"its renewals fail": false, "the last is answered": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			cut := &renewCut{Backend: f.store}
			a := f.newHost("node-a", Config{Backend: cut, Seats: seatsNamed("ceo")})
			b := f.newHost("node-b", Config{Seats: seatsNamed("ceo")})
			a.renewNodePresence(f.ctx)
			a.Sweep(f.ctx)
			cut.cut.Store(true)
			for lapsed := 4; lapsed > 0; lapsed-- { // the beats of a TTL, as often as they come
				wantHeld(t, a, "ceo")
				cut.cut.Store(lapsed > 1 || !answered)
				f.clock.Advance(a.renewPeriod())
				a.Heartbeat(f.ctx)
				b.Heartbeat(f.ctx)
			}
			a.Sweep(f.ctx)
			wantHeld(t, a)
			b.Sweep(f.ctx)
			wantHeld(t, b, "ceo")
		})
	}
}

// WITH NO PEER TO TAKE IT, it is tried again here one backoff on: sooner, and the node only loses
// it once more; never, and nothing serves the seat.
//
// Mutation: take it back at the next pass.
func TestASeatANodeCannotKeepIsTriedThereAgainOneBackoffOn(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	cut := &renewCut{Backend: f.store}
	h := f.newHost("node-a", Config{Backend: cut, Seats: seatsNamed("ceo")})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	cut.cut.Store(true)
	f.beats(SeatLeaseTTL, h)
	h.Sweep(f.ctx)
	wantHeld(t, h)

	cut.cut.Store(false)
	f.beats(AcquireBackoff, h)
	h.Sweep(f.ctx)
	wantHeld(t, h, "ceo")
}

// A SEAT LOST WHILE THE STORE ANSWERED NOTHING, OR THE NODE SLEPT, COMES BACK AT ONCE: neither says
// that this node cannot keep it, and it has the seat's caches. Still free, no peer took it.
//
// Mutations: stand back from every seat lost; from one whose node claimed its presence since the
// last renewal, though no beat went by, or though no renewal failed after it; from one whose
// renewals failed for a while and then did not.
func TestASeatLostWithTheStoreOutOfReachComesBackAtOnce(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*fleet, *coordtest.Faulty, *renewCut, *Host){
		"the store was gone": func(f *fleet, store *coordtest.Faulty, _ *renewCut, h *Host) {
			f.clock.Advance(HeartbeatInterval / 2)
			h.renewNodePresence(f.ctx) // as a pass that has something to say does
			store.Break(nil)
			f.beats(SeatLeaseTTL, h)
			store.Heal()
		},
		"the store came back as the lease lapsed": func(f *fleet, store *coordtest.Faulty, _ *renewCut, h *Host) {
			store.Break(nil)
			f.beats(SeatLeaseTTL-HeartbeatInterval, h)
			store.Heal()
			f.clock.Advance(HeartbeatInterval)
			h.renewNodePresence(f.ctx) // a pass comes before the heartbeat
			h.Heartbeat(f.ctx)
		},
		"the node slept": func(f *fleet, _ *coordtest.Faulty, _ *renewCut, h *Host) {
			f.clock.Advance(time.Hour)
			h.renewNodePresence(f.ctx) // a pass comes before the heartbeat
			h.Heartbeat(f.ctx)
		},
		"the store was gone once the lease was kept again": func(f *fleet, store *coordtest.Faulty, cut *renewCut, h *Host) {
			cut.cut.Store(true)
			f.beats(HeartbeatInterval, h)
			f.clock.Advance(HeartbeatInterval / 3)
			h.renewNodePresence(f.ctx)
			h.Heartbeat(f.ctx)
			cut.cut.Store(false)
			h.Heartbeat(f.ctx)
			store.Break(nil)
			f.beats(SeatLeaseTTL, h)
			store.Heal()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			store := coordtest.NewFaulty(f.store)
			cut := &renewCut{Backend: store}
			h := f.newHost("node-a", Config{Backend: cut, Seats: seatsNamed("ceo")})
			h.renewNodePresence(f.ctx)
			h.Sweep(f.ctx)
			wantHeld(t, h, "ceo")

			lose(f, store, cut, h)
			wantHeld(t, h)
			h.Sweep(f.ctx)
			wantHeld(t, h, "ceo")
		})
	}
}

// ONE NEVER PROVEN TORN DOWN IS LEFT TO A PEER however its lease was lost: taken again, it would
// run beside what this process may still do for it.
//
// Mutation: count nothing against this node, and the seat falls back to it.
func TestASeatNeverTornDownIsLeftToAPeerOnceItsLeaseIsLost(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	store := coordtest.NewFaulty(f.store)
	a := f.newHost("node-a", Config{Backend: store, Seats: seatsNamed("ceo"),
		Hooks: &hookLog{releaseErr: func(string, ReleaseReason, int) error {
			return errors.New("consumer still draining")
		}}})
	a.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	a.Release(f.ctx, "ceo", ReasonPlacement)
	wantStrings(t, a.Unproven(), []string{"ceo"}, "undead")

	store.Break(nil)
	f.beats(SeatLeaseTTL, a)
	store.Heal()
	wantStrings(t, a.Unproven(), nil, "undead once the lease is lost")
	a.Heartbeat(f.ctx)
	b := f.newHost("node-b", Config{Seats: seatsNamed("ceo")})
	b.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	wantHeld(t, a)
	b.Sweep(f.ctx)
	wantHeld(t, b, "ceo")
}

func TestTheHeartbeatFollowsTheConfiguredTTL(t *testing.T) {
	t.Parallel()
	// The interval has to follow THIS host's lease, not the shipped one.
	// A deployment that shortened its TTL to ten seconds while the
	// interval stayed at fifteen would renew every seat strictly after it
	// had already expired: every heartbeat fails, every seat is lost, and
	// the fleet hands its seats around forever with every node reading
	// healthy. AcquireBackoff was already tied to the same TTL for the
	// same reason; the heartbeat was not.
	f := newFleet(t)
	for _, tc := range []struct {
		name string
		cfg  Config
		want time.Duration
	}{
		{"an unset TTL takes the shipped pair", Config{}, HeartbeatInterval},
		{"a shortened TTL shortens the interval",
			Config{TTL: 9 * time.Second}, 3 * time.Second},
		{"a lengthened TTL lengthens it",
			Config{TTL: 120 * time.Second}, 40 * time.Second},
		{"an explicit interval wins over the ratio",
			Config{TTL: 9 * time.Second, HeartbeatInterval: time.Second}, time.Second},
	} {
		h := f.newHost("node-"+tc.name, tc.cfg)
		if h.heartbeat != tc.want {
			t.Errorf("%s: heartbeat = %v, want %v", tc.name, h.heartbeat, tc.want)
		}
	}
}

// A HEALTHY NODE IS NEVER STALE BY CONSTRUCTION: [Host.MayStart] refuses once
// the last renew is over a heartbeat old, and a renew's stamp is its SEND
// instant, so the renew period plus the renew's own time must fit in the
// heartbeat. Rounding the pass to whole watchdog beats broke that both ways:
// UP exceeded it wherever the beat did not divide it; DOWN equalled it
// wherever the beat did (45 s, 15 s, 30 s, 90 s). internal/node then defers
// the delivery and calls NoteDeliveryDeferred, quiescing the consumer.
//
// OVER A RANGE, because each shape hid at different TTLs. The renew gets a
// beat to land in ([Host.renewPeriod]);
// [TestAHealthyNodeAdmitsItsSeatThroughEveryRenew] runs the loop itself.
func TestAHealthyNodeNeverRefusesItsOwnSeat(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	for _, ttl := range []time.Duration{
		time.Second, 3 * time.Second, 5 * time.Second, 9 * time.Second,
		10 * time.Second, 15 * time.Second, 20 * time.Second, 30 * time.Second,
		45 * time.Second, 90 * time.Second, 10 * time.Minute,
	} {
		h := f.newHost(fmt.Sprintf("fits-%s", ttl), Config{TTL: ttl})
		// THROUGH THE PRODUCTION ARITHMETIC, never a copy of it. A
		// version of this case that recomputed the rounding itself
		// passed with the bug restored — it was asserting about its own
		// expression rather than about the loop's.
		beat := h.beatInterval()
		period := h.renewPeriod()
		if period+beat > h.heartbeat {
			t.Errorf("ttl %v: the renew pass runs every %v and MayStart refuses "+
				"past %v, which leaves a renew %v rather than a beat (%v) to be "+
				"answered in before its seat refuses its own work", ttl, period,
				h.heartbeat, h.heartbeat-period, beat)
		}
		if period < beat {
			t.Errorf("ttl %v: the renew pass runs every %v, less than a beat (%v) "+
				"after the one before it", ttl, period, beat)
		}
		// AND THE LEASE IS STILL LIVE at the far edge of that window: the
		// bound MayStart admits on has to leave room for the renew that
		// follows it, or a delivery is admitted onto a lease that lapses
		// before the turn starts.
		if h.heartbeat+beat >= h.ttl {
			t.Errorf("ttl %v: heartbeat %v plus one beat %v reaches the TTL, so a "+
				"delivery admitted at the edge of the window runs on a lease that "+
				"may already be gone", ttl, h.heartbeat, beat)
		}
	}
}

func TestTheHeartbeatAlwaysFitsInsideTheLease(t *testing.T) {
	t.Parallel()
	// The invariant the ratio exists to keep, stated over a range rather
	// than at one point: an interval at or above the TTL means a lease
	// that is always renewed too late, whatever the numbers happen to be.
	f := newFleet(t)
	for _, ttl := range []time.Duration{
		time.Second, 5 * time.Second, 10 * time.Second, 45 * time.Second,
		90 * time.Second, 10 * time.Minute,
	} {
		h := f.newHost(fmt.Sprintf("node-%s", ttl), Config{TTL: ttl})
		if h.heartbeat >= h.ttl {
			t.Errorf("ttl %v: heartbeat %v does not fit inside the lease",
				ttl, h.heartbeat)
		}
		// And it must leave room for two misses, which is the whole
		// justification for the number.
		if h.heartbeat*HeartbeatRatio > h.ttl {
			t.Errorf("ttl %v: heartbeat %v leaves no room for two missed renewals",
				ttl, h.heartbeat)
		}
	}
}

// A FLEET AT REST IS NOT LOOKED AT.
//
// A look lists every seat's lease and walks the hints of every seat there ever was,
// on every node. The rows a sweep reads anyway say whether a seat is free and
// whether any node changed, so a node looks where one of them does, and otherwise
// once a [LookInterval], for what the agents use moves without any row changing.
//
// Mutation: look on every pass, or never without a change, and the counts are red.
func TestAFleetAtRestIsNotLookedAt(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	counter := &readCounter{Backend: f.store}
	a := f.newHost("node-a", Config{})
	b := f.newHost("node-b", Config{Backend: counter})
	a.renewNodePresence(f.ctx)
	b.renewNodePresence(f.ctx)
	looks := func(what string, seats, hints int64) {
		t.Helper()
		counter.seats.Store(0)
		counter.hints.Store(0)
		for range 3 {
			f.beats(SweepInterval, a, b)
			b.Sweep(f.ctx)
		}
		if s, h := counter.seats.Load(), counter.hints.Load(); s != seats || h != hints {
			t.Errorf("%s: three sweeps listed the seats %d times and the hints %d times, want %d and %d",
				what, s, h, seats, hints)
		}
	}

	looks("two seats are node-a's to take", 3, 3)
	a.Sweep(f.ctx)
	wantInt(t, len(a.Held())+len(b.Held()), 3, "seats held")
	looks("node-a took them", 1, 0)
	looks("at rest", 0, 0)
	if last, _ := b.LastSweep(); !last.FleetFull {
		t.Error("a sweep over a fleet that holds every seat did not say so")
	}

	f.present("node-c", time.Hour, placement.NodeProfile{Closed: true})
	looks("a node joined", 1, 0)
	f.present("node-c", time.Hour, placement.NodeProfile{Closed: true, Room: placement.Load{CPU: 1000, Memory: 1024}})
	looks("it says its room", 1, 0)
	f.beats(LookInterval-3*SweepInterval, a, b)
	looks("a look interval has passed", 1, 0)
}

// readCounter counts how often a host lists the seats' leases and their hints.
type readCounter struct {
	coord.Backend
	seats, hints atomic.Int64
}

func (c *readCounter) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	if class == coord.ClassSeat {
		c.seats.Add(1)
	}
	return c.Backend.ListLive(ctx, class)
}

func (c *readCounter) PreferredNodes(ctx context.Context, class coord.Class) (map[string]string, error) {
	c.hints.Add(1)
	return c.Backend.PreferredNodes(ctx, class)
}

// A SEAT A PEER GIVES BACK IS TAKEN AT THE NEXT SWEEP.
//
// The other half of trying nothing when the fleet is full: a peer's count
// has to stop covering a seat the moment it gives it back, or every node
// reads the fleet as full and the seat sits unclaimed until that peer's next
// heartbeat. So a release advertises the new count itself — on every path
// that releases, not only a sweep's.
func TestASeatAPeerGivesBackIsTakenAtTheNextSweep(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	a := f.newHost("node-a", Config{})
	b := f.newHost("node-b", Config{})
	a.renewNodePresence(f.ctx)
	b.renewNodePresence(f.ctx)
	a.Sweep(f.ctx)
	b.Sweep(f.ctx)
	given := a.Held()[0]
	if !a.Release(f.ctx, given, ReasonUnprepared) {
		t.Fatalf("node-a could not give back %s", given)
	}

	result := b.Sweep(f.ctx)
	if result.FleetFull {
		t.Error("a sweep after a peer gave a seat back read the fleet as full")
	}
	if !slices.Contains(result.Claimed, given) {
		t.Fatalf("node-b claimed %v at the sweep after node-a gave back %s", result.Claimed, given)
	}
}

// A PEER THAT SAYS NOTHING ADDS NOTHING, so a fleet it holds seats in never
// reads as full on its account.
//
// A row that carries no count readably reads as zero, and the one thing that
// silence must never do is make a free seat look held. The silent peer holds a
// seat here; the others' counts do not cover the fleet, so a node goes on looking,
// and finds that seat held.
func TestAPeerThatSaysNothingNeverMakesTheFleetFull(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	f.present("node-silent", time.Hour, placement.NodeProfile{})
	if lease, _, err := f.store.TryAcquire(f.ctx, seatResource("ceo"), coord.AcquireOptions{
		Owner: "node-silent:1", TTL: time.Hour, Protocol: coord.ProtocolVersion,
	}); err != nil || lease == nil {
		t.Fatalf("stage the silent peer's seat: lease=%v err=%v", lease, err)
	}
	counter := &readCounter{Backend: f.store}
	b := f.newHost("node-b", Config{Backend: counter, Seats: seatsNamed("ceo")})
	b.renewNodePresence(f.ctx)

	for range 3 {
		if result := b.Sweep(f.ctx); result.FleetFull || len(result.Claimed) > 0 {
			t.Errorf("a pass beside a silent peer that holds the only seat: full %v, claimed %v",
				result.FleetFull, result.Claimed)
		}
	}
	if n := counter.seats.Load(); n != 3 {
		t.Errorf("node-b listed the seats %d times in three passes, want each", n)
	}
}
