package seat

import (
	"bytes"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/seat/placement"
)

// What a node's machine lacks of what the seats need, as the host says it and goes by it.
// Which seats then go where is internal/seat/placement's rule, and so are its cases.

var (
	aContainer = placement.CellThing.Named("container")
	aSignIn    = placement.SignInThing.Named("coder")
)

// inCell and signedBy are the needs of an agent whose work runs in thing, or whose one model thing signs in.
func inCell(thing placement.Thing) placement.Needs {
	return placement.Needs{Work: [][]placement.Way{{{In: []placement.Thing{thing}}}}}
}

func signedBy(thing placement.Thing) placement.Needs {
	return placement.Needs{Work: [][]placement.Way{{{SignIn: thing}}}}
}

// needing is the named seats, each with what it needs.
func needing(needs map[string]placement.Needs) func() []placement.Seat {
	return func() []placement.Seat {
		var out []placement.Seat
		for _, handle := range slices.Sorted(maps.Keys(needs)) {
			seat := testSeat(handle)
			seat.Needs = needs[handle]
			out = append(out, seat)
		}
		return out
	}
}

// machine is what a node lacks now, as its [Config.Lacks] answers.
type machine struct {
	lacks atomic.Pointer[[]placement.Thing]
}

func (m *machine) without(things ...placement.Thing) { m.lacks.Store(&things) }

func (m *machine) read() []placement.Thing {
	if things := m.lacks.Load(); things != nil {
		return *things
	}
	return nil
}

// A NODE GIVES UP AN AGENT THAT ITS MACHINE CANNOT RUN ANY MORE, whether or not another can, AND SAYS
// WHY IN ITS ROW AT ONCE: a peer that can takes it in its next pass, where by a row a heartbeat old it
// would deal it straight back. One that only lost a sign-in keeps the agent, until a peer is signed in
// for it.
//
// Mutations: keep what cannot run here; say it with the next heartbeat; give up what it is not
// signed in for.
func TestANodeGivesUpWhatItsMachineCannotRun(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	seats := needing(map[string]placement.Needs{
		"box":   inCell(aContainer),
		"talks": signedBy(aSignIn),
	})
	var here, there machine
	there.without(aContainer, aSignIn)
	a := f.newHost("node-a", Config{Seats: seats, Lacks: here.read})
	b := f.newHost("node-b", Config{Seats: seats, Lacks: there.read})
	a.Sweep(f.ctx)
	wantHeld(t, a, "box", "talks")
	b.Sweep(f.ctx)
	wantHeld(t, b)

	here.without(aContainer, aSignIn)
	wantStrings(t, a.Sweep(f.ctx).Lost, []string{"box"}, "given up with no container anywhere")
	wantStrings(t, b.Sweep(f.ctx).Claimed, nil, "taken with no container anywhere")
	there.without(aSignIn)
	wantStrings(t, b.Sweep(f.ctx).Claimed, []string{"box"}, "taken by node-b once it has one")
	wantStrings(t, a.Sweep(f.ctx).Lost, nil, "given up while nobody is signed in")
	wantHeld(t, a, "talks")

	there.without()
	b.Sweep(f.ctx)
	wantStrings(t, a.Sweep(f.ctx).Lost, []string{"talks"}, "given once node-b is signed in")
	if to := f.lastNode("talks"); to != "node-b" {
		t.Errorf("its lease names %q, want the node it was given to", to)
	}
	wantStrings(t, b.Sweep(f.ctx).Claimed, []string{"talks"}, "taken by node-b")
}

// A NODE SAYS WHAT IT LACKS FROM ITS FIRST ROW, before it has made a pass: a peer that read nothing in
// it would leave a seat to a node that never takes it.
//
// Mutation: say it from the first pass on.
func TestANodesFirstRowSaysWhatItLacks(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	var here machine
	here.without(aContainer)
	a := f.newHost("node-a", Config{SweepInterval: time.Hour, HeartbeatInterval: time.Hour, Lacks: here.read})
	rows := &rowLog{Backend: f.store}
	a.backend = rows
	a.Start(f.ctx)
	defer a.Stop(f.ctx)
	first := rows.first.Load()
	if first == nil {
		t.Fatal("it wrote no row")
	}
	if lacks := placement.FromMeta("node-a", first.Meta).Lacks; len(lacks) != 1 || lacks[0] != aContainer {
		t.Errorf("its first row says it lacks %v, want %v", lacks, aContainer)
	}
}

// AN AGENT THAT WAITS FOR ITS NODE IS NOT LOOKED FOR ON EVERY PASS, which would list every lease there is
// for as long as it waits: nothing can come of it until a row or the company changes. Either has the
// node look at once, and what is missing where is said once and not at every look.
//
// Not parallel: it replaces the package's logger.
//
// Mutations: count it among the seats to take; count it as waiting whatever the company says by
// now; say it at every look.
func TestAWaitingAgentIsNotLookedForOnEveryPass(t *testing.T) {
	var said bytes.Buffer
	was := log
	log = slog.New(slog.NewTextHandler(&said, nil))
	t.Cleanup(func() { log = was })
	f := newFleet(t)
	f.seedHint("talks", "node-c")
	needs := map[string]placement.Needs{"ceo": {}, "talks": signedBy(aSignIn)}
	var here machine
	here.without(aSignIn)
	store := &readCounter{Backend: f.store}
	a := f.newHost("node-a", Config{Backend: store, Seats: needing(needs), Lacks: here.read})
	wantStrings(t, a.Sweep(f.ctx).Claimed, []string{"ceo"}, "claimed while nobody is signed in")
	a.Sweep(f.ctx) // it has looked at what it took

	store.seats.Store(0)
	for range 3 {
		f.beats(SweepInterval, a)
		wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed while the agent waits")
	}
	wantInt(t, int(store.seats.Load()), 0, "looks at every lease while nothing changes")
	f.present("node-b", time.Hour, placement.NodeProfile{Closed: true, Lacks: []placement.Thing{aSignIn}})
	a.Sweep(f.ctx)
	wantInt(t, int(store.seats.Load()), 1, "looks once a node joined")
	if n := strings.Count(said.String(), "seats_wait_for_a_sign_in"); n != 1 || !strings.Contains(said.String(), "node-c") {
		t.Errorf("it is said %d times, want once, with the node it waits for:\n%s", n, said.String())
	}

	needs["talks"] = placement.Needs{}
	f.beats(SweepInterval, a)
	wantStrings(t, a.Sweep(f.ctx).Claimed, []string{"talks"}, "claimed once its model needs no sign-in")
}

// NO AGENT WAITS FOR A NODE THAT SOMEBODY REMOVED, which is not to come back: it starts at the next pass,
// and says what it is refused. One that was on another waits for that.
//
// Mutations, each red: go by the lease that names the removed node; take every node for a removed one; look for
// nothing more once the agent waited.
func TestNoAgentWaitsForARemovedNode(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	f.seedHint("talks", "node-c")
	f.seedHint("thinks", "node-d")
	needs := map[string]placement.Needs{"talks": signedBy(aSignIn), "thinks": signedBy(aSignIn)}
	var here machine
	here.without(aSignIn)
	removed := ""
	a := f.newHost("node-a", Config{Seats: needing(needs), Lacks: here.read,
		Removed: func(node string) bool { return node == removed }})
	for range 2 {
		wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed while both nodes may come back")
		f.beats(SweepInterval, a)
	}
	removed = "node-c"
	wantStrings(t, a.Sweep(f.ctx).Claimed, []string{"talks"}, "claimed once node-c was removed")
}

// WHERE NOBODY CAN RUN AN AGENT, THE LOG SAYS WHAT WHICH NODE IS WITHOUT, of that agent alone: "no node
// matches" would send whoever reads it to the placement, which is fine.
//
// Not parallel: it replaces the package's logger.
//
// Mutations: say it of nobody; say it of every agent that lacks something.
func TestASeatNobodyCanRunIsSaidWithWhatIsMissing(t *testing.T) {
	var said bytes.Buffer
	was := log
	log = slog.New(slog.NewTextHandler(&said, nil))
	t.Cleanup(func() { log = was })
	f := newFleet(t)
	codex := placement.ProgramThing.Named("codex")
	var here machine
	here.without(aContainer, codex)
	f.present("node-b", time.Hour, placement.NodeProfile{Lacks: []placement.Thing{aContainer}})
	a := f.newHost("node-a", Config{Lacks: here.read, Seats: needing(map[string]placement.Needs{
		"box": inCell(aContainer), "ceo": inCell(codex)})})
	wantStrings(t, a.Sweep(f.ctx).Claimed, nil, "claimed where one agent waits and the other is node-b's")
	line := said.String()
	if !strings.Contains(line, "msg=seats_unplaceable") ||
		!strings.Contains(line, "box:map[node-a:[cell:container] node-b:[cell:container]]") || strings.Contains(line, "ceo:") {
		t.Errorf("it says:\n%s\nwant what box misses on both nodes, and nothing of ceo", line)
	}
}
