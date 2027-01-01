package seat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"reflect"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// sweepLoop re-evaluates placement on its own cadence, separate from the
// heartbeat because the two answer different questions: the heartbeat keeps
// what this node has, the sweep looks for what it should take — and at once
// when [Host.Resweep] asks, at most once per interval.
//
// THE INTERVAL STARTS AGAIN after an asked-for pass, so it stands in for the
// tick and the claim limit still bounds the rate however many applies ask. An
// ask inside the last honoured one's interval waits for the tick. Wall-clock,
// never the injected clock the leases are judged by.
//
// A WITHHELD PASS SPENDS NOTHING when it gave nothing back ([SweepResult.idle]),
// or the ask that says the gate has opened ([Config.Ready]) would wait.
func (h *Host) sweepLoop(ctx context.Context, asks <-chan struct{}) {
	ticker := time.NewTicker(h.sweepEvery)
	defer ticker.Stop()
	var asked time.Time
	for {
		honoured := false
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-asks:
			if !asked.IsZero() && time.Since(asked) < h.sweepEvery {
				continue
			}
			asked, honoured = time.Now(), true
			ticker.Reset(h.sweepEvery)
		}
		var result SweepResult
		h.safely("seat_sweep_tick_failed", func() { result = h.Sweep(ctx) })
		if honoured && result.idle() {
			asked = time.Time{}
		}
	}
}

// Resweep asks for a placement pass now rather than at the sweep's next tick,
// without waiting for it. For a change to the seats [Config.Seats] answers
// (a role added or removed, a placement moved, a node's first company), which
// the tick would see up to [SweepInterval] later, and for the claim gate
// opening ([Config.Ready]), which only the gate's owner can see.
//
// DROPPED BY A HOST THAT IS NOT RUNNING, whose [Host.Start] begins with a pass
// of its own. Kept, an ask made before the start would run a second pass with
// nothing new to see and spend the one ask an interval honours, so the first
// apply after boot would wait for the tick. Coalesced while running: an ask
// that finds one pending adds nothing, and one inside the interval of the last
// honoured waits for the tick ([Host.sweepLoop]).
func (h *Host) Resweep() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.resweep == nil {
		return
	}
	select {
	case h.resweep <- struct{}{}:
	default:
	}
}

// --- the sweep ------------------------------------------------------------

// Sweep runs one placement pass: this node's own part of how the fleet's seats
// are spread ([placement.Spread]), rate-limited, in BOTH directions.
//
// Claiming alone is only half of placement, and the half that does nothing
// for a fleet that grows: a node that booted alone holds every seat, and a peer
// that joins later finds none free, held by a node with no reason to let go.
// Scaling out would then do nothing at all until something died.
func (h *Host) Sweep(ctx context.Context) SweepResult {
	h.sweepMu.Lock()
	defer h.sweepMu.Unlock()

	seats, ok := h.currentSeats()
	if !ok {
		// The org could not be read. Returning an empty seat list here
		// would decommission every role on this node — the one misreading
		// with a catastrophic direction — so the pass does nothing at all
		// and the next one tries again.
		h.seen.spread.Forget()
		last, _ := h.LastSweep()
		return last
	}

	draining := h.Draining()

	// WHETHER THIS NODE CAN SERVE ITS SEATS AT ALL, asked BEFORE the plan,
	// because the answer changes the plan: a node that cannot serve its
	// seats' work gives every one of them back and claims none, so it is not
	// placing seats, and it says so to its peers ([placement.NodeProfile.Withdrawn])
	// rather than leaving a seat to wait for it.
	//
	// It is a separate question from the readiness gate because the two have
	// opposite directions: readiness withholds CLAIMS and deliberately keeps
	// what is held, and this gives back what is held whether or not anything is
	// claimable. See [Config.Serviceable]. Not asked while draining, which gives
	// everything back anyway.
	var unfit bool
	var unfitReason string
	if !draining {
		unfit, unfitReason = h.unserviceable(ctx)
	}

	// AND WHETHER IT TAKES ANY NOW, as its peers are to know before they deal a
	// free seat to it.
	peers, older, read := h.roster(ctx)
	withheld := !draining && (unfit || !h.admits(ctx))
	var blocked bool
	var floor int
	if !draining && !unfit {
		blocked, floor = h.heldBack(ctx, older)
	}
	h.setStanding(ctx, unfit, withheld || blocked)
	me := h.self()
	plan := placement.Compute(seats, me, peers)

	byHandle := make(map[string]placement.Seat, len(seats))
	runnable := make(map[uuid.UUID]struct{}, len(seats)) // here, withdrawn or not
	for _, s := range seats {
		byHandle[s.Handle] = s
		if me.Fit(s) < placement.Unfit {
			runnable[s.ID] = struct{}{}
		}
	}
	h.mu.Lock()
	h.plan = plan
	h.failures.Keep(func(id uuid.UUID) bool { _, may := runnable[id]; return may })
	h.mu.Unlock()
	eligible := make(map[string]struct{}, len(plan.Eligible))
	for _, handle := range plan.Eligible {
		eligible[handle] = struct{}{}
	}

	// EVERY SEAT THIS PASS GIVES UP goes through letGo. One whose turn is still at work
	// is kept, and released by the pass that finds none ([Host.Release]), so a release
	// is logged and counted once it is PROVEN, never as it is asked for: Release also
	// reports false when teardown could not be confirmed and the seat went undead,
	// still leased and still renewed.
	var released []string
	going := map[string]struct{}{}
	letGo := func(handle string, reason ReleaseReason) bool {
		going[handle] = struct{}{}
		return h.Release(ctx, handle, reason)
	}
	for _, handle := range h.Held() {
		seat, still := byHandle[handle]
		if !still {
			// A role the org no longer has: a live config apply deleted it,
			// and holding its lease afterwards would look like ownership of
			// something that no longer exists.
			if letGo(handle, ReasonRoleGone) {
				log.InfoContext(ctx, "seat_released_role_gone", "seat", handle)
				released = append(released, handle)
			}
			continue
		}
		if unfit {
			// Eligible for nothing while withdrawn, which is not a
			// placement change: the unserviceable shed below gives it back
			// under its own reason.
			continue
		}
		if _, may := eligible[handle]; !may {
			// Still a seat, no longer OURS to run: the placement selector
			// changed under a live apply, or this node's labels or roles
			// did, or the machine lost what its work runs in. No spare room
			// makes it ours again, and holding it means an eligible peer
			// cannot take it.
			if letGo(handle, ReasonPlacement) {
				log.InfoContext(ctx, "seat_released_not_placeable_here", "seat", handle, "node", h.nodeID,
					"placement", seat.Placement.String(), "missing_here", seat.Needs.Missing(me.Lacks))
				released = append(released, handle)
			}
			continue
		}
		if h.leavingFor(handle) == ReasonUnprepared {
			// Asked by whoever failed to prepare it, with its turn at work then.
			if letGo(handle, ReasonUnprepared) {
				released = append(released, handle)
			}
		}
	}

	// A node that cannot serve its seats' work gives back EVERY seat, so it has no
	// part left in how the rest are spread.
	if unfit {
		for _, handle := range h.Held() {
			if letGo(handle, ReasonUnserviceable) {
				released = append(released, handle)
			}
		}
		// EVERY PASS while it holds, at WARN: this is a node running no
		// work at all, and an operator looking at an idle node needs the
		// reason on the node rather than in a fleet-wide alarm they have to
		// go and correlate.
		log.WarnContext(ctx, "seats_shed_unserviceable", "node", h.nodeID,
			"reason", unfitReason, "released", len(released),
			"hint", "this node cannot serve its seats' work at all, so its "+
				"seats move to a peer that can; it reclaims them when this "+
				"clears")
	}

	h.keepAllBut(going)

	// NOTHING IS TAKEN OR GIVEN ON A ROSTER THIS PASS COULD NOT READ: what falls to
	// this node rests on who else is there, and the last one known may be a node
	// short or a node over.
	var claimed []string
	full := read && h.fleetHoldsEverySeat(len(plan.Placeable())-h.stillWaiting(plan), peers)
	closed := withheld || blocked
	if !read || draining || unfit {
		h.seen.spread.Forget()
	} else {
		part := h.look(ctx, plan, !full && !closed)
		// GIVEN BACK EVEN WHILE THIS NODE TAKES NONE, or a fleet whose oldest
		// member waits for its copy to catch up could not even out onto a newer.
		released = append(released, h.giveAway(ctx, part.Give)...)
		if !closed {
			var refused bool
			if claimed, refused = h.claim(ctx, byHandle, part.Claim); refused {
				// An older node that is draining has no row, so only the gate knew
				// of it: peers are told not to wait for this one either.
				blocked, floor = h.heldBack(ctx, 0)
				h.setStanding(ctx, false, blocked)
			}
		}
	}
	if full {
		floor = 0 // nothing is free, so nothing is held back
	} else if blocked {
		log.WarnContext(ctx, "seat_claims_blocked_by_older_protocol", "node", h.nodeID,
			"fleet_floor", floor, "this_node", h.protocol,
			"hint", "an older-protocol node is still live or still holds seats; this node will claim nothing "+
				"until it drains. Finish the rolling upgrade — do NOT roll back across a protocol "+
				"bump without stopping the fleet first.")
	}

	if withheld {
		// EVERY PASS, at debug: this is a state a node sits in for
		// minutes on a large company, and an operator asking why a fresh
		// node is holding nothing needs one line that says so rather
		// than a healthy-looking sweep with an empty claim list.
		//
		// UNDER THE LOCK, like every other read of this map. It is only a
		// log field, which is exactly why it was easy to write without
		// one — and `len` on a map is a read the detector counts: a
		// release running concurrently deletes from it, and the two
		// raced in CI.
		h.mu.Lock()
		holding := len(h.held)
		h.mu.Unlock()
		log.DebugContext(ctx, "seat_claims_withheld", "node", h.nodeID,
			"held", holding,
			"hint", "this node is not ready to run new seats yet; it keeps what "+
				"it holds and claims nothing until it is")
	}

	if len(plan.Unplaceable) > 0 {
		log.WarnContext(ctx, "seats_unplaceable", "node", h.nodeID, "seats", plan.Unplaceable,
			"missing", missingFor(plan, seats, plan.Unplaceable),
			"hint", "no live node placing seats can run these seats, so nothing is serving them: none "+
				"matches their placement, or those that do are without what `missing` names. Start a node "+
				"that can (or bring back one that has withdrawn), put there what is missing, or widen "+
				"the selector.")
	}

	h.pruneSeatLocks(byHandle)

	h.mu.Lock()
	result := SweepResult{
		Held:              len(h.held),
		LiveNodes:         len(plan.Nodes),
		Claimed:           claimed,
		Lost:              released,
		Unplaceable:       plan.Unplaceable,
		BlockedByProtocol: floor,
		Withheld:          withheld,
		FleetFull:         full,
	}
	// A copy, never &result: a heartbeat appends to the stored record, and
	// the value returned here would otherwise be the same object.
	stored := result.clone()
	h.last = &stored
	h.mu.Unlock()

	if len(claimed) > 0 || len(released) > 0 || floor > 0 {
		log.InfoContext(ctx, "seat_sweep", "node", h.nodeID, "held", result.Held,
			"live_nodes", result.LiveNodes, "claimed", claimed, "released", released,
			"blocked_by_protocol", floor)
	}
	return result
}

// setStanding records how this node stands ([Host.stand]), and tells its peers the
// moment that changes rather than at the next heartbeat.
//
// THE PEERS ARE WHO NEED IT. A node that cannot serve its seats gives them all
// back and claims none, but its presence lease stays live — it is still a
// member of the fleet — and a peer that went on counting it would leave free
// seats to a node that never takes one, and never call a seat only it matches
// unplaceable. One that takes none for now keeps what it holds, and its peers deal
// it no more than what was its own. And one whose machine lost what a seat runs in
// gives that seat up, which would be dealt straight back to it.
func (h *Host) setStanding(ctx context.Context, withdrawn, closed bool) {
	if h.stand(withdrawn, closed) {
		h.renewNodePresence(ctx)
	}
}

// stand records whether this node has stepped out of placement, whether it takes any seat now,
// and what its machine lacks, and reports whether any of it is news.
func (h *Host) stand(withdrawn, closed bool) (news bool) {
	var lacking []placement.Thing
	if h.lacks != nil {
		lacking = h.lacks()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	news = h.withdrawn != withdrawn || h.closed != closed || !slices.Equal(h.lacking, lacking)
	h.withdrawn, h.closed, h.lacking = withdrawn, closed, lacking
	return news
}

// currentSeats reads the org, converting a panicking provider into a pass
// that does nothing rather than one that reads "the company has no seats".
func (h *Host) currentSeats() (seats []placement.Seat, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			contained := panics.Recovered(panics.ScopeSeat, r)
			log.Error("seat_lookup_failed", "node", h.nodeID, "panic", r,
				"stack", contained.Stack,
				"hint", "the org could not be read, so this pass changed nothing; releasing "+
					"every seat on an unreadable org would decommission the whole node")
			seats, ok = nil, false
		}
	}()
	return h.seats(), true
}

// pruneSeatLocks drops locks for seats this node neither holds nor could
// claim. One mutex accumulated per handle ever seen, including every seat
// removed by a live config apply — unbounded growth in a long-lived process
// that reconfigures often.
func (h *Host) pruneSeatLocks(seats map[string]placement.Seat) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for handle, lock := range h.seatLocks {
		if _, keep := seats[handle]; keep {
			continue
		}
		if _, keep := h.held[handle]; keep {
			continue
		}
		if _, keep := h.undead[handle]; keep {
			continue
		}
		// Never drop one somebody is queued on: the next caller would mint
		// a second mutex for the same seat and the two would not exclude
		// each other, which is the whole reason the lock exists.
		if lock.waiters == 0 {
			delete(h.seatLocks, handle)
		}
	}
}

// --- this node's part ------------------------------------------------------

// look works out what this node takes and gives now ([placement.Spread]), nothing
// where nothing can have changed it. free is that a seat it could take is free.
//
// NOT ON EVERY PASS. A look lists every seat's lease and what it uses, two messages a
// seat on every node, and the rows this pass has already read say whether a seat is free
// and whether any node changed. So a node looks where one it could take is free, where the
// rows are not the ones it last looked at, where a move of its own is still to come, and
// every [LookInterval], since what agents use moves without any row changing.
//
// A LOOK THAT COULD NOT BE READ WHOLE IS NONE: a seat dealt without its lease's
// last node, or on half the leases, falls elsewhere than its peers have it. What the
// agents use is the exception ([placement.Look.Unread]).
func (h *Host) look(ctx context.Context, plan placement.Plan, free bool) placement.Arrangement {
	if len(plan.Eligible) == 0 {
		return placement.Arrangement{} // it may run none of them, so it has no part
	}
	now := h.now()
	if !free && !h.seen.unsettled && elapsed(now, h.seen.at) < LookInterval &&
		reflect.DeepEqual(plan.Nodes, h.seen.nodes) {
		h.seen.spread.Forget()
		return placement.Arrangement{}
	}
	unread := func(err error) placement.Arrangement {
		log.WarnContext(ctx, "seat_holders_unavailable", "node", h.nodeID, "error", err)
		h.seen.spread.Forget()
		return placement.Arrangement{}
	}
	holders, err := h.holders(ctx, plan)
	if err != nil {
		return unread(err)
	}
	// AFTER THE LEASES. A node that gives a seat away names its next one and then
	// lets go, so a hint read before a lease that is gone may still name the giver.
	var last map[string]string
	if len(holders) < len(plan.Placeable()) {
		if last, err = h.lastNodes(ctx, plan); err != nil {
			return unread(err)
		}
	}
	loads, err := h.readLoads(ctx)
	part := h.seen.spread.Arrange(now, plan, placement.Look{
		Holders: holders, Last: last, Staying: h.staying(holders), Loads: loads, Unread: err != nil})
	h.seen.at, h.seen.nodes, h.seen.unsettled = now, plan.Nodes, part.Unsettled
	h.noteWaiting(ctx, plan, part.Waiting, last)
	return part
}

// noteWaiting keeps which free seats wait for the node they were on, and says it as that changes.
func (h *Host) noteWaiting(ctx context.Context, plan placement.Plan, waiting []string, last map[string]string) {
	waits := make(map[string]string, len(waiting))
	for _, handle := range waiting {
		waits[handle] = last[handle]
	}
	if len(waits) > 0 && !maps.Equal(waits, h.seen.waiting) {
		log.WarnContext(ctx, "seats_wait_for_a_sign_in", "node", h.nodeID, "waiting_for", waits,
			"missing", missingFor(plan, plan.Placeable(), waiting),
			"hint", "no live node is signed in to what these seats' models use, so each waits for the node it "+
				"was on rather than have every turn refused on another. Sign in one of the nodes that "+
				"`missing` names, or bring that node back, or remove it if it is gone for good.")
	}
	h.seen.waiting = waits
}

// missingFor is what keeps each of the named seats from the nodes ([placement.Plan.KeptFrom]).
func missingFor(plan placement.Plan, seats []placement.Seat, named []string) map[string]map[string][]placement.Thing {
	out := map[string]map[string][]placement.Thing{}
	for _, seat := range seats {
		if missing := plan.KeptFrom(seat); len(missing) > 0 && slices.Contains(named, seat.Handle) {
			out[seat.Handle] = missing
		}
	}
	return out
}

// holders is the node that holds each held seat, by handle: by the seats' leases
// for every other node, and BY THIS NODE'S OWN BOOKS FOR ITS OWN, which are ahead
// of any listing.
//
// A LEASE OF ITS OWN THAT ITS BOOKS DO NOT HAVE is of a claim whose answer was lost, and the
// seat is free to it; or, naming another node, of a seat it gave away and could not let go
// of. That one is held until it lapses: as a free seat it would lie, and the node it names,
// which every other node reads it as kept from, would be given none for it.
func (h *Host) holders(ctx context.Context, plan placement.Plan) (map[string]string, error) {
	leases, err := h.backend.ListLive(ctx, coord.ClassSeat)
	if err != nil {
		return nil, err
	}
	at := make(map[string]string, len(leases))
	for _, lease := range leases {
		if lease.Owner != h.owner || lease.Preferred != h.nodeID {
			at[lease.Resource] = incarnation.Node(lease.Owner)
		}
	}
	out := make(map[string]string, len(leases))
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, seat := range plan.Placeable() {
		if h.holdsLeaseLocked(seat.Handle) {
			out[seat.Handle] = h.nodeID
		} else if node, held := at[coord.SeatResource(seat.ID)]; held {
			out[seat.Handle] = node
		}
	}
	return out, nil
}

// lastNodes is the node each seat's lease last named, by handle, less any that somebody removed.
func (h *Host) lastNodes(ctx context.Context, plan placement.Plan) (map[string]string, error) {
	named, err := h.backend.PreferredNodes(ctx, coord.ClassSeat)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(named))
	for _, seat := range plan.Placeable() {
		if node, ok := named[coord.SeatResource(seat.ID)]; ok && !h.removed(node) {
			out[seat.Handle] = node
		}
	}
	return out, nil
}

// staying is the seats this node has the lease of and cannot give to another now: one with a
// turn at work, one whose teardown is unproven, one it gave away already, and one its last
// process still has the lease of. None is still being taken: that is this pass's own work, and
// comes after.
func (h *Host) staying(holders map[string]string) map[string]struct{} {
	out := map[string]struct{}{}
	for handle, node := range holders {
		if node != h.nodeID {
			continue
		}
		// Asked before the lock: whoever answers may be asking this host something.
		working := h.atWork != nil && h.atWork(handle)
		h.mu.Lock()
		_, held := h.held[handle]
		h.mu.Unlock()
		if working || !held {
			out[handle] = struct{}{}
		}
	}
	return out
}

// readLoads is what each seat's runs use ([Config.Loads]), and what was read before beside the
// error where it cannot be read now. Where nobody measures it every seat weighs alike.
//
// IN EVERY LOOK, as the leases are: two nodes that go by averages of different ages work out
// different moves, and give a seat back and forth.
func (h *Host) readLoads(ctx context.Context) (map[uuid.UUID]placement.Load, error) {
	if h.loads == nil {
		return nil, nil
	}
	loads, err := h.loads(ctx)
	if err != nil {
		log.WarnContext(ctx, "seat_loads_unavailable", "node", h.nodeID, "error", err,
			"hint", "free seats are dealt by what was last read of what agents use; where nothing "+
				"was, by number. No seat is moved until it can be read")
		return h.seen.loads, err
	}
	h.seen.loads = loads
	return loads, nil
}

// giveAway hands each seat to the node its move names, and reports those that left.
//
// ONE WHOSE TURN BEGAN SINCE THIS NODE LOOKED STAYS ([Host.closeForItsTurns]). THE NODE IS
// NAMED IN THE LEASE as it is let go ([Host.finishRelease]), so every node deals the free
// seat to the same one.
func (h *Host) giveAway(ctx context.Context, moves []placement.Move) []string {
	var gone []string
	for _, m := range moves {
		// A teardown that could not be proven keeps the lease, so no peer can take
		// the seat, and reporting it as given would claim room this node has not made.
		if !h.releaseTo(ctx, m.Seat, ReasonRebalance, m.To) {
			continue
		}
		log.InfoContext(ctx, "seat_given_away", "seat", m.Seat, "node", h.nodeID, "to", m.To, "for", m.For,
			"from_level", math.Round(m.Level*100)/100, "to_level", math.Round(m.ToLevel*100)/100)
		gone = append(gone, m.Seat)
	}
	return gone
}

// claim takes the free seats that fell to this node, in their order and at most
// [Config.ClaimLimit] of them, and reports whether the mixed-version gate refused.
//
// A GATE REFUSAL ENDS THE PASS: the gate is fleet-wide (coord.Refusal). A seat this node
// could not start or keep waits out its backoff.
//
// THE PEERS ARE TOLD AT ONCE that this node takes seats and, as it is done, which it took: a
// start can take a minute, in which it is given no more ([placement.NodeProfile.Starting]),
// and a peer that counted them as free would go on listing every seat's lease. What a pass
// gives back is told by the release itself ([Host.finishRelease]).
func (h *Host) claim(ctx context.Context, byHandle map[string]placement.Seat, handles []string) (claimed []string, refused bool) {
	defer func() {
		h.mu.Lock()
		said := h.starting
		h.starting = false
		putOff, why := h.putOff, h.putOffFor
		h.putOff, h.putOffFor = nil, nil
		h.mu.Unlock()
		if len(putOff) > 0 {
			// ONE LINE A PASS, naming them all: one cause said once a seat reads as many.
			log.WarnContext(ctx, "seat_acquire_put_off", "seats", putOff, "count", len(putOff),
				"error", why, "retry_in_s", h.acquireBackoff.Seconds())
		}
		if said || len(claimed) > 0 {
			h.renewNodePresence(ctx)
		}
	}()
	now := h.now()
	h.mu.Lock()
	maps.DeleteFunc(h.acquireBackoffs, func(_ string, until time.Time) bool { return !until.After(now) })
	handles = slices.DeleteFunc(slices.Clone(handles), func(handle string) bool {
		_, waits := h.acquireBackoffs[handle]
		return waits
	})
	h.mu.Unlock()

	for _, handle := range handles {
		if len(claimed) >= h.claimLimit {
			break
		}
		h.sayStarting(ctx, byHandle[handle].ID)
		took, why, stop := h.tryClaim(ctx, byHandle[handle])
		if took {
			claimed = append(claimed, handle)
		}
		if why == coord.RefusedProtocol {
			h.seen.refused = true
			return claimed, true
		}
		if stop {
			break
		}
	}
	return claimed, false
}

// sayStarting tells the peers that this pass takes seats, before the first it takes.
//
// NOT OF ONE THIS NODE LATELY FAILED TO START ([placement.Failures.Count]): it is tried again
// every [AcquireBackoff] for as long as no node can start it, and each time the fleet would
// put off what it was about to even out.
func (h *Host) sayStarting(ctx context.Context, seat uuid.UUID) {
	h.mu.Lock()
	say := !h.starting && h.failures.Count(h.now(), seat) == 0
	h.starting = h.starting || say
	h.mu.Unlock()
	if say {
		h.renewNodePresence(ctx)
	}
}

// tryClaim takes one seat, reporting whether it was established, why it was
// refused if it was, and whether the pass must stop claiming altogether.
func (h *Host) tryClaim(ctx context.Context, seat placement.Seat) (took bool, refused coord.Refusal, stop bool) {
	handle := seat.Handle
	// A SEAT WITH NO ID CANNOT BE CLAIMED, and refusing here is what keeps
	// that loud: its lease resource, its mailbox subject and its consumer
	// group are all built from the id, so claiming it would take a lease
	// nothing can name and attach a consumer to a subject nothing publishes
	// to — a seat that reads as served and receives nothing.
	if handle == "" || seat.ID == uuid.Nil {
		log.WarnContext(ctx, "seat_claim_unidentified", "seat", handle,
			"hint", "this seat has no derivable id, so it has no lease and no "+
				"mailbox; a human seat is never claimed, and an agent seat "+
				"without one is a company whose name or handle derives nothing")
		return false, "", false
	}
	unlock := h.lockSeat(handle)
	defer unlock()

	h.mu.Lock()
	_, alreadyHeld := h.held[handle]
	_, alreadyDead := h.undead[handle]
	draining := h.draining
	h.mu.Unlock()
	// A DRAIN THAT BEGAN AFTER THIS PASS READ THE HOST ends the pass. The
	// pass decided to claim from a host that was not draining, and a drain
	// begun since has handed its seats back — under this same seat lock, so
	// a claim waiting on it would take straight back the seat the drain had
	// just let go, onto a node that is leaving: attached after the drain's
	// quiesce, held through the teardown, and, when the stop cancelled the
	// pass mid-acquire, left to lapse on its TTL.
	if draining {
		return false, "", true
	}
	if alreadyHeld || alreadyDead {
		return false, "", false // re-claimed under us while we waited
	}

	// BEFORE THE CALL, as a renew and the presence claim take theirs: the
	// store counts the lease's TTL from the moment it grants it, somewhere
	// inside this call, so a stamp read once a slow store has answered is
	// later than the store's by the round trip — and turn admission
	// ([Host.MayStart]), [Host.Provable] and the unreachable-store grace
	// would all credit this node with that much time it never held, on the
	// one stamp nothing has renewed since.
	asked := h.now()
	lease, refused, err := h.backend.TryAcquire(ctx, coord.SeatResource(seat.ID), coord.AcquireOptions{
		Owner: h.owner,
		TTL:   h.ttl,
		// The STABLE node id, not the incarnation: the hint has to survive
		// this process to be worth anything.
		Preferred: h.nodeID,
		Protocol:  h.protocol,
		// No meta. A seat lease says nothing about what a node IS, and a
		// payload sent here would be a second, staler answer to the
		// question the presence row already answers.
	})
	if err != nil {
		// The store is unreachable, which says nothing about who owns what.
		// Stop claiming — never take a seat on unknown state — and report
		// what this pass actually got. Distinct from a nil lease, which is
		// a real refusal by a peer and only skips THIS seat.
		log.WarnContext(ctx, "seat_claim_unavailable", "seat", handle, "error", err)
		return false, "", true
	}
	if lease == nil {
		return false, refused, false
	}

	// Held from here so the heartbeat renews it while the hook runs, but
	// ESTABLISHING so nothing may start a turn on it yet. See heldSeat.
	//
	// UNLESS A DRAIN BEGAN WHILE THE LEASE WAS BEING TAKEN, decided under
	// the lock [Host.BeginDrain] sets its flag under: a seat entered here
	// before the flag is one the drain's release reads in the held set and
	// gives back, and once the flag is set nothing is entered — so no claim
	// can slip between the drain's decision and its release. The lease
	// just taken goes straight back, with nothing attached to it, as a step
	// of the drain's stop ([Host.drainStop]).
	h.mu.Lock()
	if h.draining {
		drainStop := h.drainStop
		h.mu.Unlock()
		h.giveBackUnattached(WithStopBudget(ctx, drainStop), handle, *lease)
		return false, "", true
	}

	// ON A CONTEXT OF ITS OWN, which the heartbeat and a drain can end without
	// this seat's lock ([heldSeat.cut]): a lease lost or a drain begun while
	// the hook runs CUTS it, where they used to wait on the lock for a hook
	// with no total. SETTLED once this claim has established the seat or
	// given it back, which is what a drain that cut it waits for
	// ([Host.AwaitCut]).
	hookCtx, cut := context.WithCancel(ctx)
	defer cut()
	settled := make(chan struct{})
	defer close(settled)
	entry := &heldSeat{seat: seat, lease: *lease, renewedAt: asked, establishing: true,
		cut: cut, settled: settled}
	h.held[handle] = entry
	h.mu.Unlock()
	log.InfoContext(ctx, "seat_claimed", "seat", handle, "epoch", lease.Epoch)

	err = h.notifyAcquire(hookCtx, seat, *lease)
	// THE CUT IS READ AND THE SEAT ESTABLISHED UNDER ONE LOCK, the one a cut is
	// made under, so a seat is either cut or established and never both. A
	// CUT SEAT IS NEVER ESTABLISHED, whatever its hook returned: a hook that
	// ignored its context and finished is building on a lease that is lost or
	// being given back.
	h.mu.Lock()
	cutBy, drainStop := entry.cutBy, h.drainStop
	if cutBy == "" && err == nil {
		entry.establishing = false
		entry.cut = nil
		h.failures.Started(h.now(), seat.ID)
	}
	h.mu.Unlock()
	if cutBy != "" && err == nil {
		err = fmt.Errorf("%w: %s", errSeatCut, cutBy)
	}

	if err != nil {
		// A seat whose takeover pipeline failed must not stay claimed: it
		// would look owned to the fleet while nothing runs it. Give it
		// straight back so a peer can try — and back off here, because
		// retrying a config-shaped failure every 5 s spins at the cost of
		// an MCP fork each time.
		//
		// A CUT IS SAID AS ONE, not as a hook that failed: a drain's is the
		// node leaving, and a lost lease's is a peer holding the seat. Neither
		// is a failure of the start: whether this node could have kept the
		// lease, the heartbeat that cut it has said ([heldSeat.unkept]).
		switch cutBy {
		case cutDrained:
			log.InfoContext(ctx, "seat_acquire_cut", "seat", handle, "epoch", lease.Epoch,
				"cause", string(cutBy), "error", err)
		case cutLeaseLost:
			log.WarnContext(ctx, "seat_acquire_cut", "seat", handle, "epoch", lease.Epoch,
				"cause", string(cutBy), "error", err,
				"hint", "the seat's lease was lost while it was being taken, so a peer may "+
					"hold it; this node gives it back")
		default:
			putOff := errors.Is(err, ErrPutOff)
			if !putOff {
				log.ErrorContext(ctx, "seat_acquire_hook_failed", "seat", handle, "epoch", lease.Epoch, "error", err)
			}
			h.mu.Lock()
			if putOff {
				if len(h.putOff) == 0 {
					h.putOffFor = err
				}
				h.putOff = append(h.putOff, handle)
			}
			h.standBackLocked(seat)
			h.mu.Unlock()
		}
		// Fenced, and already inside this seat's lock. The reason tells the
		// hook the seat was never fully established, so it must tolerate
		// half-spawned children and a consumer that was never attached.
		//
		// NOT ON THE PASS'S CONTEXT, for the reason [Host.Stop] gives: a hook
		// commonly fails because the host is stopping, and a give-back that
		// inherits the cancelled pass releases nothing.
		//
		// A SEAT A DRAIN CUT is given back as a step of the drain's stop
		// ([Host.drainStop]): on an allowance of its own, a stop against an
		// unreachable store would spend one more per seat cut. Any other
		// give-back here is bounded as one that begins a stop.
		stop := context.WithoutCancel(ctx)
		if cutBy == cutDrained {
			stop = WithStopBudget(stop, drainStop)
		}
		h.releaseLocked(WithinStop(stop, h.ttl), handle, ReasonAcquireFailed, "")
		return false, "", false
	}

	// THE EDGE INTO ADMISSION, said out loud: nothing else reports it, and
	// whatever the acquire hook was refused while the seat established is
	// waiting on exactly this. See [Hooks.OnEstablished].
	h.notifyEstablished(ctx, seat, *lease)

	// Counted as claimed only once the seat is ESTABLISHED. The hook gives
	// a failed takeover straight back — a bad MCP command, a credential
	// resolving to nothing — so counting it earlier meant a seat nothing
	// runs still burned a claim slot and still logged as claimed.
	return true, "", false
}

// giveBackUnattached hands back a seat lease this node took and never
// entered in its held set, so nothing — no hook, no consumer — was attached to
// it. The caller holds the seat's lock.
//
// On a context free of the pass's cancellation, bounded as every give-back of
// a stop is ([WithinStop]), because the pass that took it is one a stopping
// host cancels; past the bound the lease lapses on its TTL, the outcome of not
// trying.
func (h *Host) giveBackUnattached(ctx context.Context, handle string, lease coord.Lease) {
	stepCtx, done := StopStep(WithinStop(context.WithoutCancel(ctx), h.ttl))
	defer done()
	if _, err := h.backend.Release(stepCtx, lease.Resource, h.owner, lease.Epoch); err != nil {
		log.WarnContext(ctx, "seat_release_unavailable", "seat", handle, "error", err)
	}
}

// heldBack reports whether an older-protocol node keeps this one from taking any
// seat, and at which protocol (zero where the fleet's floor could not be read).
// older is the lowest below this node's among the live nodes' rows, zero for none.
//
// THE FLOOR IS ASKED ONLY ONCE THE GATE HAS REFUSED A CLAIM, for a node that is
// draining and so has no row: it spans every live lease, so asked each sweep the
// node took in the fleet's heartbeats (about 670 messages a second at ten thousand
// seats).
func (h *Host) heldBack(ctx context.Context, older int) (blocked bool, floor int) {
	if older > 0 {
		return true, older
	}
	if !h.seen.refused {
		return false, 0
	}
	floor, found, err := h.backend.FleetProtocolFloor(ctx)
	switch {
	case err != nil:
		// The gate DID refuse, and nothing says it would not again.
		log.WarnContext(ctx, "fleet_protocol_floor_unavailable", "node", h.nodeID, "error", err)
		return true, 0
	case !found || floor >= h.protocol:
		h.seen.refused = false
		return false, 0
	}
	return true, floor
}

// --- membership -----------------------------------------------------------

// roster reads the live nodes' rows, and the lowest protocol below this node's
// among them (zero for none).
//
// When they cannot be read the LAST KNOWN ones come back, and false: good enough to
// say which seats this node may keep and which nobody may run, and not good enough
// to take a seat or give one away by.
func (h *Host) roster(ctx context.Context) (live []placement.NodeProfile, older int, read bool) {
	leases, err := h.backend.ListLive(ctx, coord.ClassNode)
	if err != nil {
		h.mu.Lock()
		live = slices.Clone(h.liveProfiles)
		h.mu.Unlock()
		log.WarnContext(ctx, "seat_roster_unavailable", "node", h.nodeID,
			"assumed_live_nodes", max(1, len(live)), "error", err)
		return live, 0, false
	}
	live = make([]placement.NodeProfile, 0, len(leases))
	for _, lease := range leases {
		if profile, ok := placement.FromLease(lease); ok {
			live = append(live, profile)
		}
		if lease.Protocol < h.protocol && (older == 0 || lease.Protocol < older) {
			older = lease.Protocol
		}
	}
	h.mu.Lock()
	h.liveProfiles = live
	h.mu.Unlock()
	h.checkFleetRoles(append(slices.Clone(live), h.profile))
	return live, older, true
}

// self is this node as its peers are to see it now: what it is, and how it stands.
func (h *Host) self() placement.NodeProfile {
	me := h.profile
	if h.room != nil {
		me.Room = h.room()
	}
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	me.Withdrawn, me.Closed, me.Starting, me.Lacks = h.withdrawn, h.closed, h.starting, h.lacking
	me.Held = h.placedLocked()
	me.Failed, me.Failing = h.failures.Row(now), h.failures.Failing(now, h.plan)
	return me
}

// fleetHoldsEverySeat reports whether the live nodes placing seats, by their
// own counts, hold every one of the placeable seats — in which case there is none
// to look for.
//
// Safe to be wrong: a claim is still the lease's compare-and-set, and it errs
// toward LOOKING. It reads FULL with a seat free only while a count outlives what
// its node holds, which a renewal or release ([Host.finishRelease]) corrects. Only
// leases on placeable seats count, or an undead seat whose role is gone would stand
// in for a free one ([Host.placedLocked]). OWN COUNT FROM MEMORY, never this node's
// own row, a renewal old.
func (h *Host) fleetHoldsEverySeat(placeable int, peers []placement.NodeProfile) bool {
	h.mu.Lock()
	held := h.placedLocked()
	h.mu.Unlock()
	for _, p := range peers {
		if p.ID != h.nodeID && p.RunsSeats() {
			held += p.Held
		}
	}
	return held >= placeable
}

// holdsLeaseLocked reports whether this node has the seat's lease in the store: it
// runs the seat, or could not prove its teardown. The caller holds h.mu.
func (h *Host) holdsLeaseLocked(handle string) bool {
	_, held := h.held[handle]
	_, undead := h.undead[handle]
	return held || undead
}

// placedLocked is how many seat leases this node holds on seats some live node
// may run ([placement.Plan.Placeable]): the seats it runs and the undead ones it is
// still renewing, less any lease on a seat outside that set. The caller holds h.mu.
func (h *Host) placedLocked() int {
	n := 0
	for _, seat := range h.plan.Placeable() {
		if h.holdsLeaseLocked(seat.Handle) {
			n++
		}
	}
	return n
}

// checkFleetRoles says something when the fleet has nobody doing one of the
// jobs.
//
// A node's roles subtract a duty from THAT NODE, never the company, so node by
// node a fleet can reach a shape where a whole job is done by nobody and no
// config is wrong; the symptoms are silent absences. Edge-triggered: said once,
// and again when it comes back.
//
// ONLY A ROLE THE COMPANY NEEDS ([Config.RoleNeeded]). One that stops being
// needed while unmanned says fleet_role_unneeded, never fleet_role_manned: an
// operator who turned code off must not read that a Gitlet node came back.
func (h *Host) checkFleetRoles(live []placement.NodeProfile) {
	edges := h.fleetRoleEdges(live)
	ids := map[string]struct{}{}
	for _, node := range live {
		ids[node.ID] = struct{}{}
	}
	for _, role := range edges.unmanned {
		log.Warn("fleet_role_unmanned", "node", h.nodeID, "role", string(role),
			"live_nodes", len(ids), "hint", unmannedHints[role])
	}
	for _, role := range edges.unneeded {
		log.Info("fleet_role_unneeded", "node", h.nodeID, "role", string(role),
			"detail", "the company no longer needs this role")
	}
	for _, role := range edges.manned {
		log.Info("fleet_role_manned", "node", h.nodeID, "role", string(role))
	}
}

// roleEdges is what one sweep of the unmanned-role check has to say, each list
// sorted: the roles that became unmanned, the roles that were unmanned and now
// have a node, and the roles that were unmanned and are no longer needed.
type roleEdges struct {
	unmanned, manned, unneeded []placement.NodeRole
}

// fleetRoleEdges is [Host.checkFleetRoles]' decision, apart from its lines: the
// roles the company needs that no live node performs, compared with the last
// sweep's — the edge detector's state, which it moves.
func (h *Host) fleetRoleEdges(live []placement.NodeProfile) roleEdges {
	unmanned := map[placement.NodeRole]struct{}{}
	needed := map[placement.NodeRole]bool{}
	for _, role := range placement.Vocabulary() {
		needed[role] = h.NeedsRole(role)
		if !needed[role] {
			// NEITHER MANNED NOR UNMANNED: nothing is missing.
			continue
		}
		manned := false
		for _, node := range live {
			if node.Roles.Has(role) {
				manned = true
				break
			}
		}
		if !manned {
			unmanned[role] = struct{}{}
		}
	}

	h.mu.Lock()
	was := h.unmannedRoles
	h.unmannedRoles = unmanned
	h.mu.Unlock()

	var out roleEdges
	for _, role := range slices.Sorted(maps.Keys(unmanned)) {
		if _, known := was[role]; !known {
			out.unmanned = append(out.unmanned, role)
		}
	}
	for _, role := range slices.Sorted(maps.Keys(was)) {
		switch _, still := unmanned[role]; {
		case still:
		case !needed[role]:
			out.unneeded = append(out.unneeded, role)
		default:
			out.manned = append(out.manned, role)
		}
	}
	return out
}

// PresenceMeta is what a node's presence lease carries: its profile, what it is and
// how it stands ([placement.NodeProfile.Meta]), then, on a Gitlet node, what its git
// cache gives its background work ([coord.GitBackgroundKey]; nil on a node without
// the gitlet role, which writes no key), and its status core under its own key
// ([coord.StatusKey]; nil where the node did not say, which writes none).
//
// PURE, AND THE ONE ASSEMBLER: the beat builds its presence through it, and so
// does internal/engine's TestThePresenceLeaseAtItsWorstFitsItsBound, which
// derives [coord.MaxLeaseMetaBytes] from every input at its limit — so the
// bound and the beat cannot assemble a presence two ways.
func PresenceMeta(profile placement.NodeProfile, gitBackground *int64, status *coord.NodeStatus) map[string]any {
	// [placement.NodeProfile.Meta] returns a fresh map per call, so the
	// payload is built for this beat and belongs to no one else.
	meta := profile.Meta()
	if gitBackground != nil {
		meta[coord.GitBackgroundKey] = *gitBackground
	}
	if status != nil {
		meta[coord.StatusKey] = status.Meta()
	}
	return meta
}

// presenceMeta is what this node advertises to its peers ([PresenceMeta]),
// both halves re-sent on every heartbeat. A node with no status hook publishes
// only the placement half, so readers tell "did not say" from "said zero".
// How the node stands ([Host.self]) and a Gitlet node's budget, zero included
// ([coord.GitBackgroundKey]), are written unconditionally: the host's own facts. The hook is BOUNDED, since a wedged
// store would hold this presence-renewing beat until the watchdog shot the
// process; one that does not answer ([Config].Status) publishes the placement
// half alone. AND THE WHOLE IS MEASURED: the store refuses a Meta past
// [coord.MaxLeaseMetaBytes] and a refused beat renews nothing, so such a status
// is dropped like an unanswered hook, said at ERROR; only the column is lost.
func (h *Host) presenceMeta(ctx context.Context, logger *slog.Logger) map[string]any {
	var git *int64
	if h.gitBackground != nil {
		budget := h.gitBackground()
		git = &budget
	}
	me := h.self()
	placed := PresenceMeta(me, git, nil)
	if h.status == nil {
		return placed
	}
	hookCtx, cancel := context.WithTimeout(ctx, h.statusBudget())
	defer cancel()
	// NOT ctx.Err() after the call. Whether the hook answered is the
	// hook's fact: the clock read here cannot tell a hook the deadline
	// cut short from one that had already returned its whole answer when
	// the goroutine was descheduled past the deadline.
	status, err := h.status(hookCtx)
	if err != nil {
		return placed
	}
	whole := PresenceMeta(me, git, &status)
	size, err := coord.LeaseMetaBytes(whole)
	if err == nil && size <= coord.MaxLeaseMetaBytes {
		return whole
	}
	// Each attribute only where it says something: a size for a presence
	// that measured, an error for one that did not.
	why := slog.Int("bytes", size)
	if err != nil {
		why = slog.Any("error", err)
	}
	logger.ErrorContext(ctx, "node_presence_status_dropped", "node", h.nodeID,
		why, "bound", coord.MaxLeaseMetaBytes,
		"hint", "this node's presence was published without its status, which would carry it "+
			"past what a lease holds; shrinking node.labels makes room, and a status this "+
			"large beside labels Tier A allows is an engine defect worth reporting")
	return placed
}

// statusBudget is how long one beat lets the status hook run.
func (h *Host) statusBudget() time.Duration {
	d := h.heartbeat / StatusBudgetRatio
	if d <= 0 {
		// A host configured with a heartbeat under the divisor still has
		// to give the hook a turn: a zero budget expires before the call
		// starts, so the column would never be published at all.
		d = time.Millisecond
	}
	return d
}

// renewNodePresence keeps this node counted in the fleet size.
//
// NOT WHILE DRAINING: BeginDrain drops the presence lease so peers stop
// reserving capacity for a node that will never claim again, and the heartbeat
// runs on regardless, so a renew here would put the row back within a beat.
//
// It claims rather than renews because a claim is idempotent for a live
// self-held lease AND re-establishes the row after a lapse.
//
// Ungated: presence is membership, not work. Through the mixed-version gate a
// newer-protocol node would be invisible during the rolling upgrade the gate
// exists for, and so would everything it says of itself.
func (h *Host) renewNodePresence(ctx context.Context) {
	if h.Draining() {
		return
	}
	// BEFORE THE CALL, as a seat's renew takes it: what a successful claim
	// proves is the row's TTL from the moment it was asked for, and a stamp
	// taken after a slow store answered would credit this node with time it
	// never held.
	asked := h.now()
	lease, _, err := h.backend.TryAcquire(ctx, coord.NodeResource(h.nodeID), coord.AcquireOptions{
		Owner:     h.owner,
		TTL:       h.ttl,
		Preferred: h.nodeID,
		Protocol:  h.protocol,
		Ungated:   true,
		// Re-sent on EVERY renew, not written once at claim. The profile
		// describes the LIVE process, so a node that restarts with
		// different roles or labels has to be able to correct what its
		// peers believe about it without waiting for its presence lease to
		// lapse first.
		Meta: h.presenceMeta(ctx, log),
	})
	if errors.Is(err, coord.ErrValueTooLarge) {
		// A DEFINITE REFUSAL, unlike the outage every other error is, which
		// the next beat retries: this one the next beat repeats, and this
		// node is gone from its peers' count until somebody reads why.
		// presenceMeta keeps the status from reaching it, so only a
		// placement half past what Tier A allows does.
		log.ErrorContext(ctx, "node_presence_refused_too_large", "node", h.nodeID, "error", err,
			"hint", "this node's presence is past what a lease holds and was not renewed; "+
				"shrink node.labels to what Tier A allows")
		return
	}
	if err != nil {
		return
	}
	if lease == nil {
		log.WarnContext(ctx, "node_presence_refused", "node", h.nodeID,
			"hint", "another process holds this node id's presence lease; two processes "+
				"sharing one node id look like one to the fleet, which spreads its agents by what "+
				"only one of them says")
		return
	}

	h.mu.Lock()
	draining := h.draining
	claimed := false
	if !draining {
		// A NEW EPOCH, not merely a lease in hand where none was: a
		// lapsed lease stays in hand until the claim that replaces it,
		// at the epoch the store mints for a lease that lapsed.
		claimed = h.nodeLease == nil || h.nodeLease.Epoch != lease.Epoch
		h.nodeLease = lease
		h.presenceRenewedAt = asked
	}
	h.mu.Unlock()
	if draining {
		// A drain started while this claim was in flight. A
		// single-threaded scheduler cannot reach this state, because
		// BeginDrain and the heartbeat cannot overlap; here they are
		// separate goroutines, and a row put back after the drain
		// dropped it leaves
		// peers reserving capacity for a node that will never claim again.
		h.giveUpLease(ctx, *lease)
		return
	}
	if claimed && h.presenceClaimed != nil {
		h.presenceClaimed(lease.Epoch)
	}
}

func (h *Host) releaseNodePresence(ctx context.Context) {
	h.mu.Lock()
	lease := h.nodeLease
	h.nodeLease = nil
	h.mu.Unlock()
	if lease != nil {
		h.giveUpLease(ctx, *lease)
	}
}

func (h *Host) giveUpLease(ctx context.Context, lease coord.Lease) {
	// ONE STEP OF A STOP, when a stop is what asks ([StopStep]).
	ctx, done := StopStep(ctx)
	defer done()
	if _, err := h.backend.Release(ctx, lease.Resource, h.owner, lease.Epoch); err != nil {
		log.WarnContext(ctx, "node_presence_release_unavailable", "node", h.nodeID, "error", err)
	}
}

// admits reports whether this node may claim new seats.
//
// A nil gate admits, and a PANICKING one admits too: the gate is a
// convenience for the caller, and a node that stopped claiming for ever
// because a status function paniced once would be a worse failure than the
// one the gate was added to prevent. The panic is logged where it can be
// found.
func (h *Host) admits(ctx context.Context) (ok bool) {
	if h.ready == nil {
		return true
	}
	defer func() {
		if r := recover(); r != nil {
			contained := panics.Recovered(panics.ScopeSeat, r)
			log.Error("seat_ready_check_failed", "node", h.nodeID, "panic", r,
				"stack", contained.Stack,
				"hint", "the readiness gate panicked, so this pass claimed as though "+
					"the node were ready; a gate that cannot answer must not stop a "+
					"fleet placing seats for ever")
			ok = true
		}
	}()
	return h.ready(ctx)
}

// unserviceable asks [Config.Serviceable] whether held seats may stay.
//
// A nil gate keeps them, and a PANICKING one keeps them too — the same rule
// [Host.admits] states for the opposite gate, and it matters more here: a
// status function that panicked once would otherwise tear down every seat on
// the node, which is a far worse failure than the stale rows the gate exists
// to stop serving.
func (h *Host) unserviceable(ctx context.Context) (unfit bool, reason string) {
	if h.serviceable == nil {
		return false, ""
	}
	defer func() {
		if r := recover(); r != nil {
			contained := panics.Recovered(panics.ScopeSeat, r)
			log.ErrorContext(ctx, "seat_serviceable_check_failed", "node", h.nodeID,
				"panic", r, "stack", contained.Stack,
				"hint", "the serviceability gate panicked, so this pass kept every "+
					"seat; a gate that cannot answer must not shed a fleet's work")
			unfit, reason = false, ""
		}
	}()
	ok, why := h.serviceable(ctx)
	return !ok, why
}
