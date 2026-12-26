package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// A CHANGE OF ITS SETTINGS IS ONE OF THE THINGS THAT PUT A NODE RIGHT whose engine can't run, so what stands in for that one
// takes it as the engine does (settingschange.go) and has the engine started with it at once. A node that somebody stopped
// stays so: only a start starts it, and that one tries the change, however often it was changed again until then.
//
// IT DOESN'T JUDGE what only an engine knows: which roles the company needs, so each one counts, and what room the broker's
// streams have reserved here, which the start says. Nobody is held up either: the node is down already.

// whereWait bounds reading where the other nodes are, for a change that is judged beside a check of the node's next start.
const whereWait = nodeJudgeWait - startsAgainWait

// Change has this node change its settings file as c says, asked at its own address, and answers what comes of that.
func (n *DownNode) Change(ctx context.Context, c SettingsChange) (SettingsChanged, error) {
	ctx, cancel := context.WithTimeout(ctx, NodeOrderWait())
	defer cancel()
	out, err := n.changeSettings(ctx, c, n.id)
	if err != nil {
		return SettingsChanged{}, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return settingsChanged(n.id, out, n.now), nil
}

// changeSettings judges c and has this node try it: at once, or as its engine is started where it was stopped. from is the
// node that took the request.
func (n *DownNode) changeSettings(ctx context.Context, c SettingsChange, from string) (settingsOutcome, error) {
	none := nothingMoves()
	done, err := n.changing.take(ctx)
	if err != nil {
		return none, err
	}
	defer done()
	by, err := n.triesBy()
	if err != nil {
		return none, err
	}
	judged, err := n.settings.judge(n.id, false, c)
	if err != nil || len(judged.moves) == 0 {
		return none, err
	}
	where := readOnce(ctx, n.whereAll)
	if err = judged.sparesRoles(n.profile, func(placement.NodeRole) bool { return true }, where); err != nil && !c.Force {
		return none, err
	}
	err = undecided(n.settings.startsWith(ctx, n.id, judged.text))
	if _, fails := errors.AsType[*WouldNotStart](err); err != nil && (!c.Force || fails) {
		return none, err
	}
	judged.needsKeeping = mayShutOut(n.id, judged.since, judged.is, where)
	out := judged.outcome(n.id, by, where)
	if c.Check {
		return out, nil
	}
	says, err := n.changes(ctx, judged, c.By)
	if err != nil {
		return none, err
	}
	n.logOrdered(ctx, NodeOrder{Op: nodeChangesSettings, Now: c.Now, Force: c.Force, By: c.By}, judged.paths(), says, from)
	if by == TriedByStart {
		// WHATEVER BECOMES OF THAT START, the file is changed, and whichever is the next one tries it.
		says, _ = n.saysLast(ctx)
	}
	out.entry = &says
	return out, nil
}

// triesBy is what has it try a change, for as long as it takes any order.
func (n *DownNode) triesBy() (SettingsTriedBy, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stays() {
		return TriedByNextStart, n.refuses
	}
	return TriedByStart, n.refuses
}

// changes has the file hold what was judged, and answers what this node says of itself then. ONE THAT IS TO BE STARTED WITH IT
// IS TOLD SO IN THE SAME STEP: no order comes between, that has it stay down say, and no other start.
func (n *DownNode) changes(ctx context.Context, judged settingsJudged, by iam.Actor) (coord.NodeAway, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.refuses != nil {
		return coord.NodeAway{}, n.refuses
	}
	if err := n.settings.make(n.id, judged, by, time.Now()); err != nil {
		return coord.NodeAway{}, err
	}
	if n.stays() {
		return n.told, nil
	}
	return n.does(ctx, NodeOrder{Op: NodeStart, By: by})
}

// whereAll is where every node is, as [Engine.whereAll] has it, over the way to the fleet that the loop has made. IT MAKES NONE
// OF ITS OWN: the fleet knows this node's guest by one name, and would refuse a second one or let the loop's go
// ([jetstream.OpenGuest]).
func (n *DownNode) whereAll(ctx context.Context) (fleetWhere, error) {
	n.mu.Lock()
	fleet, unreached := n.fleet, n.unreached
	n.mu.Unlock()
	switch {
	case errors.Is(unreached, jetstream.ErrNoFleet): // It is the only one.
		return fleetWhere{}, nil
	case fleet == nil:
		return fleetWhere{}, fmt.Errorf("engine: ask the fleet where its nodes are: %w",
			cmp.Or(unreached, errors.New("it isn't reached yet")))
	}
	ctx, cancel := context.WithTimeout(ctx, whereWait)
	defer cancel()
	now, err := storeTime(ctx, fleet.records)
	if err != nil {
		return fleetWhere{}, fmt.Errorf("engine: read the clock of the nodes away: %w", err)
	}
	return readWhere(ctx, fleet.records.NodesAway, fleet.presences, func() fleettime.Clock { return now })
}

// presences is every lease by which a process holds a node's presence.
func (f *fleetReached) presences(ctx context.Context) ([]coord.Lease, error) {
	live, err := f.live(ctx)
	return slices.Collect(maps.Values(live)), err
}
