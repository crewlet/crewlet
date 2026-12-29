package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/statelog"
)

// nodeRemovalsDutyName is the fleet singleton that sees to the removals, on the `worker:{duty}` lease ([Engine.workerDuty]). It may be
// the very node that goes: another one goes on from the record once it is down.
const nodeRemovalsDutyName = "node-removals"

const (
	// nodeRemovalsLook is how often each node looks while nothing is under way, and the longest the holder waits while something is. A
	// request ends the wait.
	nodeRemovalsLook = 30 * time.Second

	// nodeRemovalsStep is how soon the holder looks again after anything was done, and twice as long after each look that finds nothing
	// new, up to nodeRemovalsLook: a small stream is with another server in a second or two, a large one in a quarter of an hour, and a
	// node may take hours to finish its work.
	nodeRemovalsStep = time.Second

	// nodeRemovalsPass bounds one look and all that it does to half the lease it is made under, as [fleetSettingsPass] does, and
	// nodeRemovalsKeep is what of that is left for the record.
	nodeRemovalsPass = 45 * time.Second
	nodeRemovalsKeep = 10 * time.Second

	// nodeRemovalsDutyTTL is three looks, the ratio every singleton here uses.
	nodeRemovalsDutyTTL = 3 * nodeRemovalsLook
)

// removalHands is the fleet as the duty sees it and what it does there: declared here, so that a test can be one.
type removalHands interface {
	fleetSight(ctx context.Context) (*fleetSight, error)
	copiesOn(ctx context.Context, fleet *fleetSight, nodes ...string) error

	// move has another server take the copy of stream that peer keeps, and leave has the broker's servers count the node no more.
	move(ctx context.Context, stream, peer string) error
	leave(ctx context.Context, is coord.NodeRemoval) error
	// order gives the node o, or what stands in for it.
	order(ctx context.Context, node string, o NodeOrder) error
	// gate has every state log count the node no more, or again.
	gate(ctx context.Context, is coord.NodeRemoval, evict bool) (GateResult, error)
}

// nodeRemovalsDuty is this node's part in the removals: the duty while it holds it.
type nodeRemovalsDuty struct {
	claim   schedule.DutyFunc // nil on a node with no fleet, which always holds it
	claimed time.Time         // when it last asked, by this machine's clock

	// declines is why this node leaves the duty to another now ([Engine.declinesRemovals]), nil where nothing is ever in the way, and
	// giveBack gives up the claim it may hold then ([Engine.workerGiveBack]).
	declines func(context.Context) declineReason
	declined dutyDecline
	giveBack func(context.Context) (bool, error)

	// tells is told of each change of a removal: what a server leaves of the streams' copies is another duty's to see to.
	tells func()

	records coord.NodeRemovals
	hands   removalHands
	node    string // this one
	clock   func() fleettime.Clock

	// seen is every stream there is, by name, as of the last look, nil while no node is to go.
	seen map[string]seenStream
	// told is what each node was last told by this one, and quiet how many looks in a row found nothing new.
	told  map[string]NodeOrder
	quiet int

	heard       chan struct{}
	loop, watch *loop
}

// startNodeRemovals looks from now on, on every node that may hold the duty.
func (e *Engine) startNodeRemovals(ctx context.Context) {
	if e.backends == nil || e.backends.Fleet == nil {
		return
	}
	e.nodeRemovals = &nodeRemovalsDuty{claim: e.workerDuty(nodeRemovalsDutyName, nodeRemovalsDutyTTL), records: e.backends.Fleet,
		declines: e.declinesRemovals, giveBack: e.workerGiveBack(nodeRemovalsDutyName), tells: e.fleetSettings.wake, hands: removalByEngine{e},
		node: e.id, clock: e.FleetTime}
	e.nodeRemovals.start(ctx)
}

// declinesRemovals is why this node leaves the removals to another now, the zero value where it doesn't. WHOM THE STATE LOGS COUNT it reads from
// its own copies of them (ADR-0079) and writes to them itself, so it has to have all that they say, and be counted by them.
func (e *Engine) declinesRemovals(ctx context.Context) declineReason {
	var carry []string // the logs that say whom they evicted
	for _, domain := range registeredDomains() {
		if domain.ClaimsIdentity() {
			carry = append(carry, domain.Name())
		}
	}
	if out := copyDeclineReason(ctx, nodeRemovalsDecline, e.copyOutOfService, carry); out.key != "" {
		return out
	}
	if out := unansweredDeclineReason(ctx, nodeRemovalsDecline, e.copyUnanswered, carry); out.key != "" {
		return out
	}
	return evictedDeclineReason(nodeRemovalsDecline, e.readEvictions(ctx).on(e.id))
}

// stopNodeRemovals ends it, waiting out a look in flight. Nil-safe.
func (e *Engine) stopNodeRemovals() {
	if d := e.nodeRemovals; d != nil {
		d.stop()
		e.nodeRemovals = nil
	}
}

// start has it look from now on, and as soon as the record changes.
func (d *nodeRemovalsDuty) start(ctx context.Context) {
	d.heard = make(chan struct{}, 1)
	said := ""
	d.loop = startLoop(ctx, d.wait, func(ctx context.Context) time.Duration {
		next, err := d.look(ctx)
		if ctx.Err() == nil {
			said = sayFailing(ctx, said, err, "node_removals_not_looked_at", "node_removals_looked_at_again",
				"a node that is to go, or to come back, stays as it is until a node can look")
		}
		return next
	})
	attempt := 0
	d.watch = startLoop(ctx, sleep, func(ctx context.Context) time.Duration {
		attempt++
		if d.hear(ctx) {
			attempt = 1
		}
		return backoff.Doubling(attempt, seatPauseRewatchBase, seatPauseRewatchCeiling)
	})
}

// stop ends that, waiting out a look in flight.
func (d *nodeRemovalsDuty) stop() {
	d.watch.stop()
	d.loop.stop()
}

// wait is [sleep], ended early by a change of the record.
func (d *nodeRemovalsDuty) wait(ctx context.Context, span time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, span)
	defer cancel()
	select {
	case <-ctx.Done():
	case <-d.heard:
	}
}

// hear wakes the loop at each change until the watch ends, reporting whether it ever gave a complete answer. A change it misses is
// found at the next look.
func (d *nodeRemovalsDuty) hear(ctx context.Context) (current bool) {
	updates, err := d.records.WatchNodeRemovals(ctx)
	if err != nil {
		return false
	}
	for u := range updates {
		current = current || u.Current
		select {
		case d.heard <- struct{}{}:
		default:
		}
		if d.tells != nil {
			d.tells()
		}
	}
	return current
}

// look takes one look, and answers when the next is due.
func (d *nodeRemovalsDuty) look(ctx context.Context) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, nodeRemovalsPass)
	defer cancel()
	all, err := removalsInOrder(ctx, d.records)
	if err != nil {
		return nodeRemovalsLook, err
	}
	held := false
	if len(all) > 0 {
		held, err = d.holds(ctx)
	}
	if err != nil || !held {
		d.claimed, d.seen, d.told, d.quiet = time.Time{}, nil, nil, 0
		return nodeRemovalsLook, err
	}
	all, news, err := d.bring(ctx, all)
	if d.quiet++; news {
		d.quiet = 1
	}
	if err != nil || !slices.ContainsFunc(all, func(is coord.NodeRemoval) bool { return is.Step != coord.RemovalOut }) {
		return nodeRemovalsLook, err
	}
	return backoff.Doubling(d.quiet, nodeRemovalsStep, nodeRemovalsLook), nil
}

// now is the fleet's time.
func (d *nodeRemovalsDuty) now() time.Time { return coord.CutAt(d.clock()) }

// holds reports whether the duty is this node's, by a claim of now or of the last [nodeRemovalsLook]. One that this node has a reason to
// leave to another it gives back.
func (d *nodeRemovalsDuty) holds(ctx context.Context) (bool, error) {
	if d.declines != nil && d.declined.record(ctx, nodeRemovalsDecline, d.declines(ctx)) {
		d.declined.giveBack(ctx, nodeRemovalsDecline, d.giveBack)
		return false, nil
	}
	if d.claim == nil || !d.claimed.IsZero() && time.Since(d.claimed) < nodeRemovalsLook {
		return true, nil
	}
	d.claimed = time.Now()
	return d.claim(ctx)
}

// bring brings each of all on as far as it can be now, and answers them as they stand then and whether anything is new.
//
// THOSE THAT RUN GO ONE AFTER ANOTHER, IN THE ORDER THEY WERE ASKED FOR: of two that went at once each would be given the other's copies, and
// the broker's servers might be too few for a while to decide anything. ONE THAT IS DOWN WAITS FOR NONE OF THEM, since it is given nothing and
// each of them may have to wait for just this one: while anything is done for it they stand back, and no longer. One that is out, or comes
// back, holds no other up.
func (d *nodeRemovalsDuty) bring(ctx context.Context, all []coord.NodeRemoval) (stand []coord.NodeRemoval, news bool, err error) {
	asks, cancel := context.WithTimeout(ctx, nodeRemovalsPass-nodeRemovalsKeep)
	defer cancel()
	fleet, unread := d.hands.fleetSight(asks)
	inTurn := []coord.NodeRemoval{} // each that comes back, then each that is down, and then those that run
	if unread != nil {
		inTurn = all
	} else {
		var down, runs, asked []coord.NodeRemoval
		for _, is := range all {
			switch n := fleet.of(is.Node, nil); {
			case is.Step == coord.RemovalReturns:
				inTurn = append(inTurn, is)
			case is.Step == coord.RemovalOut && n.gone():
				stand = append(stand, is)
			case n.there():
				runs = append(runs, is)
			default:
				down = append(down, is)
			}
		}
		inTurn = slices.Concat(inTurn, down, runs)
		if asked = slices.Concat(down, runs[:min(1, len(runs))]); len(asked) == 0 {
			d.seen = nil // It says nothing of how they come along by the time another one is to go.
		} else if unread = d.hands.copiesOn(asks, fleet, nodesOf(asked)...); unread == nil {
			d.take(fleet)
		}
	}
	var errs []error
	turn := "" // the node whose removal those that run stand back for
	for _, is := range inTurn {
		next, returns := removalNext{step: is.Step, copies: is.Copies}, is.Step == coord.RemovalReturns
		runs := !returns && fleet != nil && fleet.of(is.Node, nil).there()
		switch {
		case fleet == nil && is.Step == coord.RemovalOut:
			stand = append(stand, is)
			continue
		case runs && turn != "":
			next.behind = turn
		case fleet == nil || !returns && unread != nil:
			next.waits = "how it stands couldn't be told: " + removalSays(unread)
		default:
			next = fleet.of(is.Node, d.seen).next(is, d.told[is.Node], wentBefore(all, is.Node), d.now())
		}
		next.runs = runs && fleet.of(is.Node, nil).answers()
		if turn == "" && (runs || !returns && next.deed != "") {
			turn = is.Node
		}
		stands, came, failed := d.does(ctx, asks, is, next)
		errs, news = append(errs, failed), news || came
		if stands.Node != "" { // Else it is back.
			stand = append(stand, stands)
		}
	}
	return stand, news, errors.Join(errs...)
}

// nodesOf is the node of each of all.
func nodesOf(all []coord.NodeRemoval) []string {
	out := make([]string, len(all))
	for i, is := range all {
		out[i] = is.Node
	}
	return out
}

// take is what the holder knows of the streams from now on, as [fleetSettingsDuty.take] is.
func (d *nodeRemovalsDuty) take(fleet *fleetSight) {
	was := d.seen
	d.seen = make(map[string]seenStream, len(fleet.streams))
	for _, s := range fleet.streams {
		last := was[s.Name]
		if s.Unread != nil {
			last.Name, last.Unread = s.Name, s.Unread
			d.seen[s.Name] = last
			continue
		}
		is := seenStream{FleetStream: s, read: true}
		is.full, is.lacking = fleet.servers.copiesOf(s)
		is.since(last, d.now())
		d.seen[s.Name] = is
	}
}

// does has the record say where the removal stands, does what comes next, and has it say what that came to: the record as it is then, the
// zero one where it is gone, and whether anything is new. What it does, it does within asks.
//
// THE STEP IS ON THE RECORD BEFORE ANYTHING IS DONE FOR IT: the node goes by it as it starts, and may do so at any moment.
func (d *nodeRemovalsDuty) does(ctx, asks context.Context, was coord.NodeRemoval, next removalNext) (_ coord.NodeRemoval, news bool, _ error) {
	is := was
	// WHAT IT ALONE HAS WAS GIVEN UP OF A NODE THAT WOULDN'T START AGAIN: of one that runs it is given to others, however it ends then.
	is.WithoutCopies = is.WithoutCopies && !next.runs
	if is.Step, is.Copies = next.step, next.copies; is.Step != was.Step {
		is.StaysOut = is.StaysOut || is.Step.Left()
		is.Waits, is.Unless, is.Behind = "", "", ""
		kept, ok, err := d.keep(ctx, was, is)
		if err != nil || !ok {
			return kept, false, err
		}
		log.InfoContext(ctx, "node_removal_step", "node", is.Node, "step", string(is.Step), "was", string(was.Step), "by", is.By)
		was, is, news = kept, kept, true
	}
	is.Waits, is.Unless, is.Behind = next.waits, next.unless, next.behind
	did := true
	switch next.deed {
	case "":
		did = false
	case removalMoves:
		is.Waits = d.move(asks, is.Node, next)
	case removalStops:
		is.Waits = d.tell(asks, is, NodeStop)
	case removalStarts:
		is.Waits = d.tell(asks, is, NodeStart)
	case removalRestarts:
		is.Waits = d.tell(asks, is, NodeRestart)
	case removalLeaves:
		is.Waits = removalSays(d.hands.leave(asks, is))
	case removalEvicts, removalReadmits:
		is.Waits, is.OpID, did = d.gate(asks, was, next.deed == removalEvicts)
	case removalDrops:
		gone, err := d.records.DropNodeRemoval(ctx, is.Node, is.Version)
		if err != nil || !gone {
			return was, news, err
		}
		delete(d.told, is.Node) // Another removal of it tells it anew.
		log.InfoContext(ctx, "node_taken_back", "node", is.Node, "by", is.By, "by_kind", string(is.ByKind), "operator_id", is.OperatorID)
		return coord.NodeRemoval{}, true, nil
	}
	kept, ok, err := d.keep(ctx, was, is)
	return kept, news || ok || did && is.Waits == "", err
}

// keep has the record say is, where that isn't what was says: what it says then, and whether that is new.
func (d *nodeRemovalsDuty) keep(ctx context.Context, was, is coord.NodeRemoval) (coord.NodeRemoval, bool, error) {
	is.Waits = coord.FitText(is.Waits, coord.MaxRemovalWaitsBytes)
	came := is.Step != was.Step || is.Copies != was.Copies || (is.Waits == "") != (was.Waits == "")
	if !came && is.Waits == was.Waits && is.Unless == was.Unless && is.Behind == was.Behind && is.OpID == was.OpID &&
		is.WithoutCopies == was.WithoutCopies {
		return was, false, nil
	}
	if came {
		is.Since = d.clock().Started()
	}
	if is.Waits != "" && is.Waits != was.Waits {
		log.InfoContext(ctx, "node_removal_waits", "node", is.Node, "step", string(is.Step), "waits", is.Waits)
	}
	kept, ok, err := d.records.SetNodeRemoval(ctx, is)
	switch {
	case err != nil:
		return was, false, fmt.Errorf("keep how far the removal of %s has come: %w", is.Node, err)
	case !ok:
		return was, false, nil // Somebody hurried it or took it back, and the next look goes by that.
	}
	return kept, true, nil
}

// move has another server take the copy of the first of the streams that one does, and answers why none could, "" where one goes.
func (d *nodeRemovalsDuty) move(ctx context.Context, node string, next removalNext) (why string) {
	for _, stream := range next.streams {
		switch err := d.hands.move(ctx, stream, next.peer); {
		case err == nil:
			log.InfoContext(ctx, "node_removal_moves", "node", node, "stream", stream)
			return ""
		case errors.Is(err, jetstream.ErrNowhereElse):
			why = cmp.Or(why, "the broker finds no other server for "+stream)
		default:
			why = cmp.Or(why, stream+" can't leave it yet: "+cmp.Or(brokerRefuses(err), removalSays(err)))
		}
	}
	return why
}

// tell gives the node what the removal has it do, and answers what keeps it from that.
func (d *nodeRemovalsDuty) tell(ctx context.Context, is coord.NodeRemoval, op NodeOp) (why string) {
	order := removalOrder(is, op)
	switch err := d.hands.order(ctx, is.Node, order); {
	case err == nil:
	case op == NodeStart && errors.Is(err, ErrNodeStarting):
	case op == NodeRestart && errors.Is(err, ErrNodeRestarting):
	case op != NodeStart && errors.Is(err, ErrNodeStopping): // One that is to come back is started once it is down.
	default:
		return is.Node + " can't " + string(op) + " yet: " + removalSays(err)
	}
	if d.told == nil {
		d.told = map[string]NodeOrder{}
	}
	d.told[is.Node] = order
	return ""
}

// removalOrder is op as the removal has the node do it.
func removalOrder(is coord.NodeRemoval, op NodeOp) NodeOrder {
	order := NodeOrder{Op: op, By: iam.Actor{Name: is.By, Kind: is.ByKind, OperatorID: is.OperatorID}}
	if op == NodeStop {
		order.Now, order.Removes = is.Now, true
	}
	return order
}

// gate has the state logs count the node no more, or again, and answers what keeps one from it, the operation to go on with (another one
// where this can't come to anything any more), and whether any of it was done. One that has yet to catch up waits for nobody, until that
// takes longer than a node needs for it.
func (d *nodeRemovalsDuty) gate(ctx context.Context, is coord.NodeRemoval, evict bool) (why, op string, did bool) {
	result, err := d.hands.gate(ctx, is, evict)
	if _, behind := errors.AsType[*statelog.ReadmissionRefusal](err); behind {
		late := fmt.Sprintf("%s has yet to catch up with the others, and hasn't in %s: see `crewlet retention status`", is.Node,
			statelog.SpokenSpan(NodeReturnWait()))
		if is.Waits != late && !is.Since.Older(d.clock(), NodeReturnWait()) { // That it waits is news, and starts its time anew.
			late = ""
		}
		return late, is.OpID, false
	}
	if err != nil {
		return removalSays(err), is.OpID, false
	}
	for _, on := range result.Domains {
		switch remedy := on.Remedy(); {
		case remedy.IsZero():
		case remedy.Offers(statelog.GateNewGesture):
			return "", newRemovalOp(d.now()), true
		default:
			why = cmp.Or(why, fmt.Sprintf("%s sees to it, and can't finish it on the %s log yet: %s", d.node, on.Domain, remedy.Detail))
		}
	}
	return why, is.OpID, true
}

// newRemovalOp is the operation that a removal's evictions, or the readmissions after it, are.
func newRemovalOp(at time.Time) string { return statelog.NewOpID(at, "node-removal") }

// removalSays is err in a sentence's words, with what to do about it where it says so, "" for none.
func removalSays(err error) string {
	if err == nil {
		return ""
	}
	said, told := whyHeld(err)
	if !told {
		said, told = statelog.Tell(err)
	}
	if !told {
		said = strings.TrimPrefix(err.Error(), "engine: ")
	}
	if remedied, is := errors.AsType[interface {
		error
		Remedy() statelog.GateRemedy
	}](err); is {
		said += ": " + remedied.Remedy().Detail
	}
	return said
}

// removalByEngine is the fleet itself: what the duty has done this node does, or asks another one to.
type removalByEngine struct{ *Engine }

// fleetSight is it with whom the state logs count, which whoever holds the duty can tell ([Engine.declinesRemovals]).
func (h removalByEngine) fleetSight(ctx context.Context) (*fleetSight, error) {
	fleet, err := h.Engine.fleetSight(ctx)
	if err != nil {
		return nil, err
	}
	if err = h.countedByLogs(ctx, fleet); err != nil {
		return nil, err // One without that would be taken for a fleet whose logs evicted nobody.
	}
	return fleet, nil
}

func (h removalByEngine) move(ctx context.Context, stream, peer string) error {
	return h.backends.Queue.(copyMover).MoveCopy(ctx, stream, peer) // Else copiesOn would have found none.
}

func (h removalByEngine) leave(ctx context.Context, is coord.NodeRemoval) error {
	_, err := h.FleetBroker().Remove(ctx, BrokerRemoval{Node: is.Node, By: removalOrder(is, NodeStop).By})
	return err
}

func (h removalByEngine) order(ctx context.Context, node string, o NodeOrder) error {
	_, err := h.FleetNodes().Order(ctx, node, o)
	return err
}

// gate writes as who had the node removed, or has it back: judged an administrator as they asked ([NodeRemovals]), and named by every log.
func (h removalByEngine) gate(ctx context.Context, is coord.NodeRemoval, evict bool) (GateResult, error) {
	gate := h.NodeGate()
	if gate == nil {
		return GateResult{}, errors.New("engine: this node keeps no state logs, so it can't say on them whom they count")
	}
	by, err := iam.PrincipalOf(removalOrder(is, NodeStop).By, iam.GrantAdmin)
	if err != nil {
		return GateResult{}, err
	}
	req := GateRequest{Node: is.Node, OpID: is.OpID, By: by}
	if evict {
		return gate.Evict(ctx, req)
	}
	return gate.Readmit(ctx, req)
}
