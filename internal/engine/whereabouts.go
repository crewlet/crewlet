package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHERE A NODE IS TAKES TWO RECORDS TO SAY (ADR-3395). Its presence lease says that it takes
// work. One that takes none holds no lease, and its engine may run on for days: it stands on
// the record of the nodes away ([coord.NodesAway]) instead. So what is decided from a node
// being gone, or asked of the process that runs it, asks both here.
//
// ONE THAT WAS STOPPED IS GONE for all that is decided so (ADR-3625): its engine is down and stays
// so. The record still says who stopped it and which process takes the word to start it, kept
// apart here for whoever asks for that.

// whereabouts is what the two say of one node.
type whereabouts struct {
	// held is its presence lease, nil where it holds none.
	held *coord.Lease
	// away is its entry among the nodes away, nil where none stands or the node is stopped.
	away *coord.NodeAway
	// stopped is that entry of a node that is stopped, whether or not anybody answers for it
	// still. Nil where the node has started since, and holds its presence.
	stopped *coord.NodeAway
}

// entry is the node's entry where that has the last word, and nil where its lease has.
//
// OF TWO PROCESSES THE RECORD NAMES THE LATER ONE: a process is on it from its start on,
// before it claims the presence, and the lease of one that was killed stands until it lapses.
func (w whereabouts) entry() *coord.NodeAway {
	if w.held != nil && w.away != nil && w.held.Owner == w.away.Boot {
		return nil
	}
	return w.away
}

// engine is the process that runs the node's engine, taking work or not, and false where
// none does.
func (w whereabouts) engine() (process string, runs bool) {
	switch n := w.entry(); {
	case n != nil && n.Runs():
		return n.Boot, true
	case n == nil && w.held != nil:
		return w.held.Owner, true
	}
	return "", false
}

// fails reports whether the node can't run its engine, however often that is tried: what keeps it from it is on its entry
// until the engine runs.
func (w whereabouts) fails() bool {
	n := w.entry()
	return n != nil && n.Failed != nil
}

// startsAgain reports whether the node is started again or starting, however many starts of it
// have failed: what is on its disk is there again once one succeeds.
func (w whereabouts) startsAgain() bool {
	n := w.entry()
	return n != nil && (n.Reason == coord.AwayRestart || n.Reason == coord.AwayStart)
}

// profile is what the node, called id, does as it takes work: by its presence, or by its entry where it is on its way down or back, which says its
// roles and no labels. False where neither says it, and for one that can't run its engine, whose roles the company does without already.
func (w whereabouts) profile(id string) (placement.NodeProfile, bool) {
	switch {
	case w.held != nil:
		return placement.FromLease(*w.held)
	case w.away != nil && w.away.Roles != "" && !w.fails():
		return placement.NodeProfile{ID: id, Roles: placement.RolesOf(w.away.Roles)}, true
	}
	return placement.NodeProfile{}, false
}

// liveData reports whether the node holds its presence as a data node.
func (w whereabouts) liveData() bool {
	if w.held == nil {
		return false
	}
	profile, ok := placement.FromLease(*w.held)
	return ok && profile.HoldsData()
}

// whereIs reads both for node. One that can't be read is an error, never a node that is gone, and
// where that is the lease alone it comes with what the record says.
//
// THE RECORD IS READ FIRST: a node comes off it once it holds its lease, so one that does both
// meanwhile isn't found under the lease of the process before it. And it is read AGAIN where
// neither says anything, since a node that goes is on it before it gives its lease up.
func (e *Engine) whereIs(ctx context.Context, node string) (whereabouts, error) {
	at, err := e.entryOf(ctx, node)
	if err != nil {
		return whereabouts{}, err
	}
	held, err := e.presenceOf(ctx, node)
	switch {
	case err != nil:
		return at, err
	case held != nil:
		return whereabouts{held: held, away: at.away}, nil
	case at.away == nil && at.stopped == nil:
		return e.entryOf(ctx, node)
	}
	return at, nil
}

// entryOf is what the record of the nodes away alone says of node.
func (e *Engine) entryOf(ctx context.Context, node string) (whereabouts, error) {
	away, err := e.nodesAway(ctx)
	if err != nil {
		return whereabouts{}, err
	}
	switch n, on := away.Of(node); {
	case on && n.State == coord.AwayStopped:
		return whereabouts{stopped: &n}, nil
	case on && n.Standing(e.FleetTime()):
		return whereabouts{away: &n}, nil
	}
	return whereabouts{}, nil
}

// fleetWhere is where every node of the fleet is.
type fleetWhere struct {
	// nodes is each that holds its presence or stands among the nodes away, by id. One that is
	// stopped does neither, and is in stopped alone.
	nodes   map[string]whereabouts
	stopped map[string]coord.NodeAway
	// away is that record as it was read last, and now the time by which its entries stood or didn't.
	away coord.NodesAway
	now  fleettime.Clock
}

// whereAll reads both for every node ([readWhere]).
func (e *Engine) whereAll(ctx context.Context) (fleetWhere, error) {
	return readWhere(ctx, e.nodesAway, e.presences, e.FleetTime)
}

// readWhere is where every node is, by the record of the nodes away and the presence leases, at what clock says it is once
// both are read. One that can't be read is an error, never an empty one.
//
// THE RECORD IS READ ON BOTH SIDES OF THE LEASES, as [Engine.whereIs] does for one that neither
// names.
func readWhere(ctx context.Context, record func(context.Context) (coord.NodesAway, error),
	leases func(context.Context) ([]coord.Lease, error), clock func() fleettime.Clock) (fleetWhere, error) {

	before, err := record(ctx)
	if err != nil {
		return fleetWhere{}, err
	}
	held, err := leases(ctx)
	if err != nil {
		return fleetWhere{}, err
	}
	after, err := record(ctx)
	if err != nil {
		return fleetWhere{}, err
	}
	all := fleetWhere{nodes: map[string]whereabouts{}, stopped: map[string]coord.NodeAway{}, away: after}
	for _, lease := range held {
		if node, ok := coord.NodeID(lease.Resource); ok {
			all.nodes[node] = whereabouts{held: &lease}
		}
	}
	now := clock()
	all.now = now
	for _, n := range slices.Concat(before.Others("", now), after.Others("", now)) {
		if last, on := after.Of(n.Node); on && last.State == coord.AwayStopped {
			continue // It was on its way down as the leases were read, and is down.
		}
		at := all.nodes[n.Node]
		at.away = &n
		all.nodes[n.Node] = at
	}
	for _, n := range after.Now(now) {
		if _, on := all.nodes[n.Node]; !on && n.State == coord.AwayStopped {
			all.stopped[n.Node] = n
		}
	}
	return all, nil
}

// runningNode is a node whose engine runs, taking work or not.
type runningNode struct {
	whereabouts
	id string

	// says is what it last said of itself: its status, or as much of that as its entry among the nodes away has, where that has the last word.
	says coord.NodeStatusRecord
}

// seesToData reports whether the node may hold a duty over the company's data: it has that, and runs its duties.
func (n runningNode) seesToData() bool {
	does, known := n.profile(n.id)
	return known && does.HoldsData() && does.RunsWorkers()
}

// othersRunning is each of them but this one, in the order of their ids, with the rows of their status that read asks for. THIS NODE IS LEFT OUT
// since it knows better: what the fleet has of it is older, and there is none before its presence is there.
func (e *Engine) othersRunning(ctx context.Context, read coord.NodeStatusRead) ([]runningNode, error) {
	all, err := e.whereAll(ctx)
	if err != nil {
		return nil, err
	}
	records, err := e.backends.Fleet.NodeStatusRecords(ctx, read)
	if err != nil {
		return nil, fmt.Errorf("read what the nodes say of themselves: %w", err)
	}
	var held []coord.Lease
	for _, at := range all.nodes {
		if at.held != nil {
			held = append(held, *at.held)
		}
	}
	status := coord.LiveNodeStatuses(records, held)
	var out []runningNode
	for _, id := range slices.Sorted(maps.Keys(all.nodes)) {
		at := all.nodes[id]
		if _, runs := at.engine(); !runs || id == e.id {
			continue
		}
		is := runningNode{whereabouts: at, id: id, says: status[id]}
		if entry := at.entry(); entry != nil {
			is.says = coord.NodeStatusRecord{Node: id, Files: entry.Files, Keys: entry.Keys}
		}
		out = append(out, is)
	}
	return out, nil
}

// fleetOnce is where every node is, read as it is first asked for and that from then on: all of one change is judged by one
// reading. WITHIN placeWait, or who the others are leaves no time to check the changed file's start in, and holds even a
// change that is forced: while a list of streams is stopped no lease is read at all.
type fleetOnce func() (fleetWhere, error)

func readOnce(ctx context.Context, all func(context.Context) (fleetWhere, error)) fleetOnce {
	return sync.OnceValues(func() (fleetWhere, error) {
		within, done := context.WithTimeout(ctx, placeWait)
		defer done()
		return all(within)
	})
}

// atWorkBeside is every node but the one called id that takes work, by what its presence says of it. One that
// drains or was drained holds none: it is on its way to doing nothing.
func (f fleetWhere) atWorkBeside(id string) []placement.NodeProfile {
	var others []placement.NodeProfile
	for node, at := range f.nodes {
		if node == id || at.held == nil || at.entry() != nil {
			continue
		}
		if profile, ok := placement.FromLease(*at.held); ok {
			others = append(others, profile)
		}
	}
	return others
}

// namesBeside is every node but the one called id, those that are stopped after the others.
func (f fleetWhere) namesBeside(id string) []string {
	names := slices.Concat(slices.Sorted(maps.Keys(f.nodes)), slices.Sorted(maps.Keys(f.stopped)))
	return slices.DeleteFunc(names, func(node string) bool { return node == id })
}

// whereHeard is whereAll for the members of group by their own brokers' word in place of the leases,
// which nodes that run lose while a list of streams is stopped: heard is the process that runs each
// that answered, by its peer id. One that is up and gave no answer runs as an unnamed process, which
// nobody counts on ([others.sure]).
//
// THE RECORD HAS THE LAST WORD even on that very process: a broker answers from before its engine
// starts, where a lease is claimed after.
func (e *Engine) whereHeard(ctx context.Context, group jetstream.MetaGroup, heard map[string]string) (fleetWhere, error) {
	away, err := e.nodesAway(ctx)
	if err != nil {
		return fleetWhere{}, err
	}
	all := fleetWhere{nodes: map[string]whereabouts{}, stopped: map[string]coord.NodeAway{}, away: away}
	for _, p := range group.Peers {
		if p.Name != "" && !p.Offline {
			all.nodes[p.Name] = whereabouts{held: &coord.Lease{Resource: coord.NodeResource(p.Name), Owner: heard[p.Peer]}}
		}
	}
	now := e.FleetTime()
	all.now = now
	for _, n := range away.Now(now) {
		switch {
		case n.State == coord.AwayStopped:
			delete(all.nodes, n.Node)
			all.stopped[n.Node] = n
		case n.Standing(now):
			all.nodes[n.Node] = whereabouts{away: &n}
		}
	}
	return all, nil
}

// liveData is every data node that holds its presence, as a counted set takes them
// ([statelog.CountedSet]).
func (f fleetWhere) liveData() []statelog.Presence {
	var ids []string
	for node, at := range f.nodes {
		if at.liveData() {
			ids = append(ids, node)
		}
	}
	slices.Sort(ids)
	return presencesOf(ids)
}

// entries is each node's entry that has the last word on where it is, by the node's id: a
// stopped one's among them.
func (f fleetWhere) entries() map[string]coord.NodeAway {
	out := maps.Clone(f.stopped)
	for node, at := range f.nodes {
		if n := at.entry(); n != nil {
			out[node] = *n
		}
	}
	return out
}

// anotherNode reports whether is holds of a node other than this one, given what its heartbeat states
// of it. ONE THAT IS ONLY AWAY STATES NOTHING: it has no lease to say it on, and it runs or comes
// back as a build that nobody can tell. A fleet that can't be read is an error, never one with
// no other node.
func (e *Engine) anotherNode(ctx context.Context, is func(status coord.NodeStatus, said bool) bool) (bool, error) {
	if e.backends == nil {
		return false, nil
	}
	where, err := e.whereAll(ctx)
	if err != nil {
		return false, err
	}
	self := e.selfNode()
	for node, at := range where.nodes {
		var status coord.NodeStatus
		var said bool
		if at.entry() == nil {
			status, said = coord.StatusFromMeta(at.held.Meta)
		}
		if (self == "" || node != self) && is(status, said) {
			return true, nil
		}
	}
	return false, nil
}

// nodeSeen is how the fleet still sees node, which an eviction of it is judged on.
//
// A LEASE COUNTS ONLY FOR A DATA NODE, the one kind with a copy of a log to fence. An entry
// counts whatever its node does, which it needn't say, unless the node stays down ([Engine.staysAway]).
func (e *Engine) nodeSeen(ctx context.Context, node string) (statelog.NodeSeen, error) {
	at, err := e.whereIs(ctx, node)
	if err != nil {
		return statelog.NodeSeen{}, err
	}
	if n := at.entry(); n != nil {
		if stays, err := e.staysAway(ctx, *n); err != nil || stays {
			return statelog.NodeSeen{}, err
		}
		return statelog.NodeSeen{Away: awayAs(*n)}, nil
	}
	return statelog.NodeSeen{Live: at.liveData()}, nil
}

// presences is every node's presence lease, none for an engine that has no lease store.
func (e *Engine) presences(ctx context.Context) ([]coord.Lease, error) {
	if e.backends.Coord == nil {
		return nil, nil
	}
	held, err := e.backends.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return nil, fmt.Errorf("engine: list the live nodes: %w", err)
	}
	return held, nil
}

// presenceOf is node's presence lease, nil where it holds none.
func (e *Engine) presenceOf(ctx context.Context, node string) (*coord.Lease, error) {
	if e.backends.Coord == nil {
		return nil, nil
	}
	lease, err := e.backends.Coord.Get(ctx, coord.NodeResource(node))
	if err != nil {
		return nil, fmt.Errorf("engine: read node %s's presence: %w", node, err)
	}
	return lease, nil
}

// nodeRoster is the fleet's roster as the sandbox's waiter and box meter ask it.
type nodeRoster struct{ e *Engine }

// Silent is how long node has run no engine ([Engine.silentFor]): nothing for one that drains or
// was drained, which takes no work and drives the boxes it launched. One that is down, starts or
// can't run its engine drives none, and is silent as an absent one is.
func (r nodeRoster) Silent(ctx context.Context, node string) (time.Duration, error) {
	at, err := r.e.whereIs(ctx, node)
	if err != nil {
		return 0, err
	}
	return r.e.silentFor(ctx, node, at)
}

// boxHost is node as the holder of a seat asks about it whose settled run left its box there
// ([sandbox.CoordinatorOptions.BoxHost]). ONE SOMEBODY EVICTED IS GONE, whatever it does, as for a
// kept box that is to move ([Engine.moveKept]), and one that runs no engine is waited for by the
// same rule ([Engine.awaited]), BUT FOR ONE THAT IS STARTED AGAIN, here for the host grace alone: the
// holder's wait takes one of its seat's slots, where a message that wants a kept box takes none.
func (e *Engine) boxHost(ctx context.Context, node string) (sandbox.BoxHost, error) {
	if e.evictedKeeper(ctx, node) {
		return sandbox.BoxHost{}, nil
	}
	at, err := e.whereIs(ctx, node)
	if err != nil {
		return sandbox.BoxHost{}, err
	}
	if boot, runs := at.engine(); runs {
		return sandbox.BoxHost{Boot: boot}, nil
	}
	awaited, err := e.awaited(ctx, node, at)
	if err == nil && at.startsAgain() {
		_, left, unread := e.graceLeft(ctx, node, at)
		if unread != nil || left <= 0 {
			return sandbox.BoxHost{}, unread
		}
		awaited.why += fmt.Sprintf(", and is given up in %s", left.Round(time.Second))
	}
	return sandbox.BoxHost{Awaited: awaited.why}, err
}
