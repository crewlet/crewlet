package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/words"
)

// THE KEEPER SEES TO A GROWTH, since it alone has the record while it runs, and is the last of the three to go. It has the two others
// finish their work and wait for the data, and goes down itself once both do. UNTIL THEN NOTHING STANDS STILL: where one of them doesn't
// get ready, the growth has failed and the two go back to work. What follows is no engine's (fleetgrowcarry.go), and the one that runs on
// the keeper after that says on the record what became of it.
//
// WHICH OF ITS TWO FILES THE KEEPER GOES BY SAYS THAT, and no clock: as a member of the cluster it is where the data has moved to.

// nodeGrows has a node take part in a growth: it keeps what it is in the middle of, and restarts for it. It is no order of its own
// ([NodeOps]), and only what sees to a growth gives it.
const nodeGrows NodeOp = "grow"

const (
	// growLook is how often a server looks while nothing is under way: for its old places, which go in time. A change of the record
	// ends the wait.
	growLook = time.Hour

	// growStep is how often the keeper looks while it waits for the two: what it waits for is the end of an agent's turn, and a start.
	growStep = 5 * time.Second

	// growPass bounds one look, in which each of the two is asked, and then both at once whether they wait.
	growPass = 2 * time.Minute

	// growMeetWait bounds the question whether the two wait: the keeper's own broker for it starts within a second or two, and has to
	// find both.
	growMeetWait = 30 * time.Second

	// growReady is how long a server may take from when its engine is down until it waits for the data: a start of its process, which
	// takes seconds, and the next tries where one fails ([growAgain]).
	growReady = 5 * time.Minute

	// growKeepsOld is how long a server keeps the places that the data was in before the company grew. Nothing reads them. They are
	// there for a person who misses something, and go then, since nothing that is erased from the company is erased there.
	growKeepsOld = 7 * 24 * time.Hour
)

// growHands is the fleet as the keeper sees it and what it does there: declared here, so that a test can be one.
type growHands interface {
	// note is what this server is in the middle of, nil for nothing, and forget ends that.
	note() (*growNote, error)
	forget() error
	// member reports whether this server's broker is one of a cluster.
	member() bool
	// where is each of nodes.
	where(ctx context.Context, nodes []string) (map[string]whereabouts, error)
	// waiting is which of the two others of g wait for the data now.
	waiting(ctx context.Context, g coord.FleetGrowth) ([]string, error)
	// grow has node take part in g.
	grow(ctx context.Context, node string, g coord.FleetGrowth) error
	// clear removes the places that n says the data was in.
	clear(n *growNote) error
}

// growDuty is this server's part in a growth while its engine runs.
type growDuty struct {
	node    string
	records coord.FleetGrowths
	hands   growHands
	clock   func() fleettime.Clock
	now     func() time.Time
	// down is since when this server has seen each of the two without an engine and not waiting.
	down map[string]time.Time
	loop *wakeful
}

// startFleetGrowth looks from now on.
func (e *Engine) startFleetGrowth(ctx context.Context) {
	if e.backends == nil || e.backends.Fleet == nil {
		return
	}
	d := &growDuty{node: e.id, records: e.backends.Fleet, hands: growByEngine{e}, clock: e.FleetTime, now: time.Now, down: map[string]time.Time{}}
	e.growth = d
	said := ""
	d.loop = newWakeful()
	startWakeful(ctx, d.loop, "fleet_growth", d.records.WatchFleetGrowth, func(u coord.FleetGrowthUpdate) bool { return u.Current },
		func(ctx context.Context) time.Duration {
			next, err := d.look(ctx)
			if ctx.Err() == nil {
				said = sayFailing(ctx, said, err, "fleet_growth_not_looked_at", "fleet_growth_looked_at_again",
					"a growth of the company's servers stays as it is until this server can look")
			}
			return next
		}, nil)
}

// stopFleetGrowth ends it, waiting out a look in flight. Nil-safe.
func (e *Engine) stopFleetGrowth() {
	if d := e.growth; d != nil {
		d.loop.stop()
		e.growth = nil
	}
}

// look takes one look, and answers when the next is due.
func (d *growDuty) look(ctx context.Context) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, growPass)
	defer cancel()
	g, found, err := d.records.FleetGrowth(ctx)
	if err != nil {
		return growStep, fmt.Errorf("engine: read the company's growth: %w", err)
	}
	note, err := d.hands.note()
	if err != nil {
		return growLook, err
	}
	ours := found && g.Keeper == d.node
	switch {
	case ours && g.Step != coord.FleetGrowthDone && (note != nil && note.Step == growOver && note.ID == g.ID || !g.Step.Over() && d.hands.member()):
		// BY THE STATE OF THE WORLD, whatever the record says: somebody may have called it off as the keeper went down.
		g.Step, g.Waits, g.Why = coord.FleetGrowthDone, "", ""
		return growStep, d.keep(ctx, g)
	case note != nil && note.Step == growOver:
		return growLook, d.tidy(note)
	case note != nil && note.Step == growFails:
		if ours && note.ID == g.ID && !g.Step.Over() {
			if err = d.fails(ctx, g, note.Why); err != nil {
				return growStep, err
			}
		}
		return growLook, d.hands.forget()
	case note != nil && (!found || note.ID != g.ID || g.Step.Over()): // It was called off before this server went.
		return growLook, d.hands.forget()
	case !ours || g.Step.Over():
		d.down = map[string]time.Time{}
		return growLook, nil
	case g.Step == coord.FleetGrowthPrepares:
		return growStep, d.prepares(ctx, g)
	}
	return growStep, d.goes(ctx, g)
}

// prepares has the two others get ready, and the keeper go once both are.
func (d *growDuty) prepares(ctx context.Context, g coord.FleetGrowth) error {
	two := othersOf(g)
	at, err := d.hands.where(ctx, two)
	if err != nil {
		return err
	}
	var down []string
	var waits []words.Said
	for _, node := range two {
		_, runs := at[node].engine()
		switch {
		case !runs:
			down = append(down, node)
			continue
		case restarts(at[node]) && !g.Now: // One that isn't to wait is told so, if it was told to take part before that.
			waits = append(waits, words.Said(node+" finishes its agents' work"))
		default:
			if err = d.hands.grow(ctx, node, g); err != nil && refusesFleetGrowth(err) {
				return d.fails(ctx, g, node+" can't take part: "+whyFleetGrowth(err))
			}
			if err != nil {
				waits = append(waits, words.Said(node+" wasn't told yet: "+whyFleetGrowth(err)))
			} else {
				waits = append(waits, words.Said(node+" was told to get ready"))
			}
		}
		delete(d.down, node)
	}
	var ready []string
	var unasked error
	if len(down) > 0 {
		ready, unasked = d.hands.waiting(ctx, g)
	}
	for _, node := range down {
		if slices.Contains(ready, node) {
			delete(d.down, node)
			continue
		}
		since, seen := d.down[node]
		if !seen {
			since = d.now()
			d.down[node] = since
		}
		if d.now().Sub(since) >= growReady {
			why := "its log says why"
			if unasked != nil {
				why = "it couldn't be asked: " + unasked.Error()
			}
			return d.fails(ctx, g, fmt.Sprintf("%s isn't ready to take the data %s after it went down for that: %s", node,
				words.Count(int(growReady/time.Minute), "minute", "minutes"), why))
		}
		waits = append(waits, words.Said(node+" gets ready"))
	}
	if len(waits) > 0 {
		return d.says(ctx, g, words.And(waits))
	}
	g.Step, g.Waits = coord.FleetGrowthMoves, ""
	if err = d.keep(ctx, g); err != nil {
		return err
	}
	d.loop.wake()
	return nil
}

// restarts reports whether the server at w is on its way down to come back. One that was drained isn't, and is told to.
func restarts(w whereabouts) bool {
	is := w.entry()
	return is != nil && is.Reason == coord.AwayRestart
}

// goes has the keeper itself finish its work and go down for the data to move. It is told at each look: told again, it goes on.
func (d *growDuty) goes(ctx context.Context, g coord.FleetGrowth) error {
	err := d.hands.grow(ctx, d.node, g)
	switch {
	case err != nil && refusesFleetGrowth(err):
		return d.fails(ctx, g, d.node+" can't take part: "+whyFleetGrowth(err))
	case err != nil:
		return d.says(ctx, g, whyFleetGrowth(err))
	}
	return d.says(ctx, g, d.node+" finishes its agents' work")
}

// says has the record say what g waits for, and writes nothing where it does already.
func (d *growDuty) says(ctx context.Context, g coord.FleetGrowth, waits string) error {
	waits = coord.FitText(waits, coord.MaxFleetGrowthSaysBytes)
	if g.Waits == waits {
		return nil
	}
	g.Waits = waits
	return d.keep(ctx, g)
}

// fails ends g with why.
func (d *growDuty) fails(ctx context.Context, g coord.FleetGrowth, why string) error {
	g.Step, g.Waits, g.Why = coord.FleetGrowthFailed, "", coord.FitText(why, coord.MaxFleetGrowthSaysBytes)
	d.down = map[string]time.Time{}
	return d.keep(ctx, g)
}

// keep writes g as of now. ONE THAT MOVED MEANWHILE was called off, and the change of it wakes the next look.
func (d *growDuty) keep(ctx context.Context, g coord.FleetGrowth) error {
	g.Since = d.clock().Started()
	if _, taken, err := d.records.SetFleetGrowth(ctx, g); err != nil {
		return fmt.Errorf("engine: write how far the company's growth is: %w", err)
	} else if taken {
		log.InfoContext(ctx, "fleet_growth_step", "growth", g.ID, "step", string(g.Step), "waits", g.Waits, "why", g.Why)
	}
	return nil
}

// tidy removes the places that the data was in, once they have been kept for long enough.
func (d *growDuty) tidy(note *growNote) error {
	if d.now().Sub(note.Since) < growKeepsOld {
		return nil
	}
	if err := d.hands.clear(note); err != nil {
		return fmt.Errorf("engine: remove where the company's data was before it grew: %w", err)
	}
	log.Info("fleet_growth_old_places_removed", "node", d.node, "places", note.Old)
	return d.hands.forget()
}

// othersOf is the nodes of g but its keeper.
func othersOf(g coord.FleetGrowth) (two []string) {
	for _, s := range g.Servers {
		if s.Node != g.Keeper {
			two = append(two, s.Node)
		}
	}
	return two
}

// refusesFleetGrowth reports whether err is that a server can't take part, rather than that it couldn't be told.
func refusesFleetGrowth(err error) bool {
	if _, refuses := errors.AsType[*SettingsRefusal](err); refuses {
		return true
	}
	return isRefused(err) || errors.Is(err, errFleetGrowthUnfit) || errors.Is(err, ErrNodeStopping)
}

// errFleetGrowthUnfit is a server that has no place for the data.
var errFleetGrowthUnfit = errors.New("engine: the server has no place for the company's data")

// whyFleetGrowth is err in a sentence's words.
func whyFleetGrowth(err error) string {
	type why interface{ Why() string }
	var says why
	if errors.As(err, &says) {
		return says.Why()
	}
	return err.Error()
}

// growByEngine is the fleet as the keeper's engine sees it.
type growByEngine struct{ e *Engine }

func (h growByEngine) note() (*growNote, error) { return growNoteOf(h.e.settingsFile, h.e.id) }
func (h growByEngine) forget() error            { return h.e.settingsFile.File.SetMoving(h.e.id, nil) }
func (h growByEngine) member() bool             { return h.e.boot.Stream.Cluster.Name != "" }

func (h growByEngine) clear(n *growNote) error {
	err := clearPlaces(n.Old)
	if len(n.Old) > 0 {
		err = errors.Join(err, nodestart.Beside(n.Old[0]).Remove())
	}
	return err
}

func (h growByEngine) where(ctx context.Context, nodes []string) (map[string]whereabouts, error) {
	all, err := h.e.whereAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read which servers run: %w", err)
	}
	out := maps.Clone(all.nodes)
	maps.DeleteFunc(out, func(node string, _ whereabouts) bool { return !slices.Contains(nodes, node) })
	return out, nil
}

// waiting asks over a broker of the cluster to come, which goes again: it proves the way there as well.
func (h growByEngine) waiting(ctx context.Context, g coord.FleetGrowth) ([]string, error) {
	plan, err := h.e.growPlan(g)
	if err != nil {
		return nil, err
	}
	_, _, is, err := h.e.settingsFile.become(h.e.settingsReader(), func(b *config.Bootstrap) (map[string]any, error) {
		patch, _, err := plan.patch(h.e.id, b)
		return patch, err
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, growMeetWait)
	defer cancel()
	broker, err := openRestoreWait(ctx, is)
	if err != nil {
		return nil, err
	}
	defer broker.Close()
	two := othersOf(g)
	have, err := (&restoreCluster{}).ask(ctx, broker.Conn(), wantHere, func(have map[string]restoreServer) bool { return len(have) >= len(two) })
	if err != nil && ctx.Err() == nil {
		return nil, err
	}
	return slices.Collect(maps.Keys(have)), nil
}

// growPlan is g's plan, by this server's file.
func (e *Engine) growPlan(g coord.FleetGrowth) (growPlan, error) {
	is, err := e.settingsFile.read(e.settingsReader())
	switch {
	case err != nil:
		return growPlan{}, err
	case is.holds == nil:
		return growPlan{}, is.says.Refusal
	}
	return growPlanOf(g, e.boot, is.says.Settings), nil
}

func (h growByEngine) grow(ctx context.Context, node string, g coord.FleetGrowth) error {
	plan, err := h.e.growPlan(g)
	if err != nil {
		return err
	}
	by := iam.Actor{Name: g.By, Kind: g.ByKind, OperatorID: g.OperatorID}
	if node == h.e.id {
		_, err = h.e.takesFleetGrowth(ctx, plan, NodeOrder{Now: g.Now, By: by}, h.e.id)
		return err
	}
	req := orderRequest(NodeOrder{Op: nodeGrows, Now: g.Now, By: by})
	req.Plan = &plan
	reply, err := h.e.FleetNodes().passOn(ctx, node, req)
	switch {
	case err != nil:
		return err
	case reply.Code != "" || reply.Entry == nil:
		return reply.refusal()
	}
	return nil
}

// takesFleetGrowth has this server take part as plan says: it is in the middle of it from here on, and restarts for that. o's Op is this
// method's to say, and from is the node that took the request.
func (e *Engine) takesFleetGrowth(ctx context.Context, plan growPlan, o NodeOrder, from string) (coord.NodeAway, error) {
	o.Op, o.Grows = NodeRestart, true
	done, err := e.orders.taking.take(ctx)
	if err != nil {
		return coord.NodeAway{}, err
	}
	defer done()
	t, err := e.takes(o)
	switch {
	case err != nil:
		return coord.NodeAway{}, err
	case t.before != nil && t.before.Reason == coord.AwayStop:
		return coord.NodeAway{}, ErrNodeStopping // Which it isn't asked to come back from.
	}
	last, err := growNoteOf(e.settingsFile, e.id)
	switch {
	case err != nil:
		return coord.NodeAway{}, err
	case last == nil || last.ID != plan.ID || !t.again:
	case o.Now && !e.orders.hurry.is():
		return e.carryOut(ctx, t, from, func() error { return nil })
	default:
		return t.entry, nil
	}
	note, text, err := e.growTrial(plan)
	if err != nil {
		return coord.NodeAway{}, err
	}
	if err = e.settingsFile.startsWith(ctx, e.id, text); err != nil {
		return coord.NodeAway{}, err
	}
	return e.carryOut(ctx, t, from, func() error { return note.keep(e.settingsFile, e.id) })
}

// growTrial is what this server would be in the middle of by plan, and what its settings file would hold once that is over. An error is
// why it can't take part.
func (e *Engine) growTrial(plan growPlan) (*growNote, []byte, error) {
	note := &growNote{ID: plan.ID, Keeper: plan.Keeper, Step: growWaits}
	_, text, _, err := e.settingsFile.become(e.settingsReader(), func(b *config.Bootstrap) (patch map[string]any, err error) {
		note.Patch, note.growPlaces, err = plan.patch(e.id, b)
		if err == nil && e.id == plan.Keeper {
			note.Backup, err = plan.backupDir(b)
		}
		return note.Patch, err
	})
	if err != nil {
		return nil, nil, err
	}
	if err = note.canBeMade(); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errFleetGrowthUnfit, err)
	}
	return note, text, nil
}
