package sandbox

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

// A TURN TAKES ITS RUN'S ROOM BEFORE IT STARTS (ADR-3163): a delivery that would start
// one asks for what its run needs ([Coordinator.ClaimRoom]) and, where the node has not
// got it, waits aside on its seat's inbox under [RoomKey], where newer messages still
// join it. A launch that waits holds its seat's slot and the node's turn; mail holds
// nothing.
//
// THE SEATS WHOSE MAIL WAITS STAND IN LINE, the fewest runs first and then the longest
// wait. One that does not fit stops those behind it, or lighter runs could pass it for
// ever. As room frees, those at the head that fit together are CALLED: their mail is
// handed back and asks again, and each keeps its place until it has. A seat with a run
// going leaves an idle one here room to start ([Coordinator.idleNeedsLocked]).

// RoomKey is the key a delivery waits aside under for room on the node. It is no run's
// ([RunKey]), and no conversation key holds a slash before its source's colon.
const RoomKey = "node/room"

// roomCallLife is how long a called seat keeps its place for its mail to ask: THIRTY
// SECONDS. Handed back, a delivery asks once its seat's inbox has let it through, in
// milliseconds unless the seat is dispatching another, which may take minutes: the
// room is then for whoever is next, and the mail asks when it comes.
const roomCallLife = 30 * time.Second

// RoomAsk is a turn about to start: its seat, the wakes it starts on, and the room its
// run needs, nothing for one that takes none of this node's.
type RoomAsk struct {
	Handle string
	Wakes  []string
	Needs  BoxRoom
}

// SeatStart is what the engine knows of a seat's next turn ([CoordinatorOptions.SeatStart]):
// the room its run would need, and whether something other than room keeps one from
// starting now, as a pause does.
type SeatStart struct {
	Needs BoxRoom
	Held  bool
}

// roomLine is the seats whose mail waits for room, by handle, and the room given to
// turns whose launch has not taken it. Under the coordinator's mu; kick asks for the
// line to be judged again ([Coordinator.keepRoomLine]).
type roomLine struct {
	seats  map[string]*roomSeat
	claims map[*RoomClaim]struct{}
	kick   chan struct{}
}

// roomSeat is a seat's mail waiting for room: since when each wake has waited, by its
// id, and when the seat was last called, zero for one that has asked since. WHAT ITS RUN
// NEEDS IS THE ENGINE'S TO SAY AS THE LINE IS JUDGED ([SeatStart.Needs]), and no figure
// of its asking: its company may have made its boxes smaller, or moved them, since.
type roomSeat struct {
	wakes  map[string]time.Time
	called time.Time
}

// since is when the first of wakes began to wait, and whether any did before now.
func (s *roomSeat) since(wakes []string, now time.Time) (first time.Time, any bool) {
	first = now
	for _, wake := range wakes {
		if at, waits := s.wakes[wake]; waits {
			first, any = earlier(first, at), true
		}
	}
	return first, any
}

// oldest is when the seat's mail began to wait.
func (s *roomSeat) oldest() time.Time {
	return slices.MinFunc(slices.Collect(maps.Values(s.wakes)), time.Time.Compare)
}

// lapsed reports whether the seat was called and its mail has not asked in time.
func (s *roomSeat) lapsed(now time.Time) bool {
	return !s.called.IsZero() && now.Sub(s.called) >= roomCallLife
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// RoomClaim is the room a turn was given for its run as it started, held until its
// launch takes it ([Coordinator.admitBox]) or it is released. Nil holds none.
type RoomClaim struct {
	c            *Coordinator
	handle, turn string
	// meets says a meet's claim holds a slot of the seat for the same run.
	meets bool
	room  *BoxAdmission
}

// Bind names the turn whose launch takes the room.
func (r *RoomClaim) Bind(turn string) {
	if r == nil {
		return
	}
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	r.turn = turn
}

// Release gives the room back unless a launch took it: deferred by whoever was given
// it, on every way out of the turn's start.
func (r *RoomClaim) Release() {
	if r == nil {
		return
	}
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	r.releaseLocked()
}

func (r *RoomClaim) releaseLocked() {
	if r == nil {
		return
	}
	delete(r.c.room.claims, r)
	r.room.Release()
}

// roomGiven is the room turn was given as it started, nil for a turn given none. What
// its launch takes of it is no longer there for the claim to release.
func (c *Coordinator) roomGiven(turn string) *BoxAdmission {
	c.mu.Lock()
	defer c.mu.Unlock()
	if claim := c.claimOfLocked(turn); claim != nil {
		return claim.room
	}
	return nil
}

// claimOfLocked is the room given to turn, nil for none: a claim bound to no turn yet
// is nobody's. Under mu.
func (c *Coordinator) claimOfLocked(turn string) *RoomClaim {
	for claim := range c.room.claims {
		if turn != "" && claim.turn == turn {
			return claim
		}
	}
	return nil
}

// ClaimRoom takes the room ask's run needs for the turn about to start, nil where it
// needs none or the node keeps none.
//
// [ErrNoRoom] where there is none yet: the seat is in line, and its delivery waits
// aside under [RoomKey] until the seat is called; again says that every wake of it
// waited before. A DELIVERY NEVER PASSES ITS SEAT'S OLDER MAIL: while that waits, one
// that has not waited joins it, and the whole is handed back in the order it came.
func (c *Coordinator) ClaimRoom(ctx context.Context, ask RoomAsk) (claim *RoomClaim, again bool, err error) {
	if !c.boxBudget.keeps() {
		return nil, false, nil
	}
	if ask.Handle == "" || len(ask.Wakes) == 0 {
		return nil, false, errors.New("sandbox: a turn asking for room names its seat and the wakes it starts on")
	}
	if err = c.boxesCounted(ctx); err != nil {
		return nil, false, err
	}
	starts := c.seatStarts()
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	seat := c.room.seats[ask.Handle]
	if seat == nil {
		seat = &roomSeat{wakes: map[string]time.Time{}}
	}
	since, waited := seat.since(ask.Wakes, now)
	passes := !waited && len(seat.wakes) > 0 && !seat.lapsed(now)
	if !passes {
		claim, err = c.takeRoomLocked(roomTurn{handle: ask.Handle, needs: ask.Needs, since: since}, starts, now)
		if err == nil {
			c.leaveRoomLineLocked(ask.Handle, ask.Wakes)
			return claim, false, nil
		}
	}
	again = !slices.ContainsFunc(ask.Wakes, func(wake string) bool { _, known := seat.wakes[wake]; return !known })
	for _, wake := range ask.Wakes {
		if _, known := seat.wakes[wake]; !known {
			seat.wakes[wake] = now
		}
	}
	seat.called = time.Time{}
	c.room.seats[ask.Handle] = seat
	if passes {
		c.kickRoomLine()
	}
	if !again {
		log.InfoContext(ctx, "sandbox_turn_waits_for_room", "agent", ask.Handle, "needs", ask.Needs,
			"held", c.boxBudget.Held(), "others", c.boxBudget.Others(), "room", c.boxBudget.Room(),
			"detail", "the node has no room for the run yet, so the message waits on its agent's inbox; "+
				"it starts once there is, the agents with the fewest runs first")
	}
	return nil, again, ErrNoRoom
}

// RoomNow takes the room a run of handle's seat needs for a turn somebody waits for, as
// a meet's is: now, else [ErrNoRoom], and no place in line. turn is the one a meet's
// start runs ([Coordinator.BindMeetClaim]), "" for one not named yet.
func (c *Coordinator) RoomNow(ctx context.Context, handle, turn string, needs BoxRoom) (*RoomClaim, error) {
	if !c.boxBudget.keeps() {
		return nil, nil
	}
	if err := c.boxesCounted(ctx); err != nil {
		return nil, err
	}
	starts := c.seatStarts()
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	claim, err := c.takeRoomLocked(roomTurn{handle: handle, turn: turn, needs: needs, since: now}, starts, now)
	if claim != nil {
		claim.turn, claim.meets = turn, c.meetClaimOfLocked(handle, turn)
	}
	return claim, err
}

// LetRoomGo gives back the room turn was given, and reports whether it had any.
func (c *Coordinator) LetRoomGo(turn string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	claim := c.claimOfLocked(turn)
	claim.releaseLocked()
	return claim != nil
}

// HasRoom reports whether a turn of handle's seat whose run needs needs would be given
// room now, for a caller that asks before it decides. Nothing is taken.
func (c *Coordinator) HasRoom(handle string, needs BoxRoom) bool {
	if !c.boxBudget.keeps() || needs == (BoxRoom{}) {
		return true
	}
	starts := c.seatStarts()
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	ask, first := c.askLocked(roomTurn{handle: handle, needs: needs, since: now}, starts, now)
	return first && c.boxBudget.fits(ask)
}

// takeRoomLocked takes the room turn's run needs where it has some now, else
// [ErrNoRoom]; nil where it needs none. Under mu, starts read before it.
func (c *Coordinator) takeRoomLocked(turn roomTurn, starts map[string]SeatStart, now time.Time) (*RoomClaim, error) {
	if turn.needs == (BoxRoom{}) {
		return nil, nil
	}
	ask, first := c.askLocked(turn, starts, now)
	if !first {
		return nil, ErrNoRoom
	}
	room := c.boxBudget.take(ask)
	if room == nil {
		return nil, ErrNoRoom
	}
	c.boxBudget.waited(true, now.Sub(turn.since))
	claim := &RoomClaim{c: c, handle: turn.handle, room: room}
	c.room.claims[claim] = struct{}{}
	return claim, nil
}

// askLocked is what turn asks the budget for, in its place in line, first whether
// every seat before it there has room. Its own seat's place is the one it asks at.
// Under mu.
func (c *Coordinator) askLocked(turn roomTurn, starts map[string]SeatStart, now time.Time) (ask turnRoom, first bool) {
	turn.running = c.runningLocked(turn.handle)
	if c.meetClaimOfLocked(turn.handle, turn.turn) {
		turn.running-- // Its own slot, which its meet's claim holds.
	}
	ahead := slices.DeleteFunc(c.inLineLocked(starts, now), func(t roomTurn) bool {
		return t.handle == turn.handle || turn.compare(t) < 0
	})
	idle := c.idleNeedsLocked(starts, now, turn.handle)
	fit, beside := c.fittingLocked(ahead, idle)
	return turn.asks(beside, idle), fit == len(ahead)
}

// roomTurn is a seat's next turn as the line judges it: the room its run needs, how
// many runs the seat has, and since when its mail has waited; turn is its id where a
// meet's claim already holds its slot.
type roomTurn struct {
	handle, turn string
	needs        BoxRoom
	running      int
	since        time.Time
}

// compare is the line's order.
func (t roomTurn) compare(o roomTurn) int {
	return cmp.Or(cmp.Compare(t.running, o.running), t.since.Compare(o.since), strings.Compare(t.handle, o.handle))
}

// asks is what t asks the budget for, behind turns that need beside.
func (t roomTurn) asks(beside, idle BoxRoom) turnRoom {
	ask := turnRoom{needs: t.needs, beside: beside}
	if t.running > 0 {
		ask.further, ask.leaves = true, idle
	}
	return ask
}

// inLineLocked is the seats in line, in order: those whose mail waits for room alone,
// and not for a call that lapsed, each by what its run needs as the engine has it now;
// one whose run needs none any more waits for none. Under mu.
func (c *Coordinator) inLineLocked(starts map[string]SeatStart, now time.Time) []roomTurn {
	var line []roomTurn
	for handle, seat := range c.room.seats {
		start := starts[handle]
		if start.Needs != (BoxRoom{}) && !seat.lapsed(now) && c.mayStartLocked(handle, start) {
			line = append(line, roomTurn{handle: handle, needs: start.Needs, running: c.runningLocked(handle),
				since: seat.oldest()})
		}
	}
	slices.SortFunc(line, roomTurn.compare)
	return line
}

// fittingLocked is how many at the head of line have room together, and what they
// need. Under mu.
func (c *Coordinator) fittingLocked(line []roomTurn, idle BoxRoom) (fit int, needs BoxRoom) {
	for _, turn := range line {
		if !c.boxBudget.fits(turn.asks(needs, idle)) {
			break
		}
		fit, needs = fit+1, needs.plus(turn.needs)
	}
	return fit, needs
}

// mayStartLocked reports whether a turn of handle's seat could start now, room aside:
// nothing holds it ([SeatStart.Held]), it owes no answer, and it is below its cap.
// Under mu.
func (c *Coordinator) mayStartLocked(handle string, start SeatStart) bool {
	return !start.Held && len(c.owed[handle]) == 0 && c.runningLocked(handle) < c.capOf(handle)
}

// idleNeedsLocked is the most room any idle seat's first run would take now, which a
// further run of another leaves free. Idle is a seat of this node's but ask's that has
// no run and could start one, none of its mail in line; one whose run has no room as
// it is holds nobody back. Under mu.
func (c *Coordinator) idleNeedsLocked(starts map[string]SeatStart, now time.Time, ask string) BoxRoom {
	var most BoxRoom
	for handle, start := range starts {
		seat := c.room.seats[handle]
		waits := seat != nil && !seat.lapsed(now)
		if handle != ask && !waits && c.runningLocked(handle) == 0 && c.mayStartLocked(handle, start) &&
			c.boxBudget.fits(turnRoom{needs: start.Needs}) {
			most = most.most(start.Needs)
		}
	}
	return most
}

// runningLocked is how many runs handle's seat has: each slot held or reserved, and
// each turn given room whose launch has reserved none yet. Under mu.
func (c *Coordinator) runningLocked(handle string) int {
	running := c.runs[handle].holding + c.reserved[handle]
	for claim := range c.room.claims {
		if claim.handle == handle && !claim.meets && !c.slotOfLocked(claim.turn) {
			running++
		}
	}
	return running
}

// seatStarts asks the engine about each seat this node holds, outside mu: its answers
// take the engine's own locks.
func (c *Coordinator) seatStarts() map[string]SeatStart {
	c.mu.Lock()
	handles := slices.Collect(maps.Keys(c.inboxes))
	c.mu.Unlock()
	starts := make(map[string]SeatStart, len(handles))
	for _, handle := range handles {
		starts[handle] = SeatStart{}
		if c.seatStart != nil {
			starts[handle] = c.seatStart(handle)
		}
	}
	return starts
}

// LeaveRoomLine takes handle's wakes out of the line: they are gone, or wait for
// something else.
func (c *Coordinator) LeaveRoomLine(handle string, wakes []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.room.seats[handle] != nil {
		c.leaveRoomLineLocked(handle, wakes)
		c.kickRoomLine()
	}
}

func (c *Coordinator) leaveRoomLineLocked(handle string, wakes []string) {
	seat := c.room.seats[handle]
	if seat == nil {
		return
	}
	for _, wake := range wakes {
		delete(seat.wakes, wake)
	}
	if len(seat.wakes) == 0 {
		delete(c.room.seats, handle)
	}
}

// kickRoomLine has the line judged again, and never blocks: the budget tells it under
// its own lock.
func (c *Coordinator) kickRoomLine() {
	select {
	case c.room.kick <- struct{}{}:
	default:
	}
}

// keepRoomLine calls the seats there is room for, whenever that may have changed,
// until ctx ends. EVERY READING OF THE MACHINE AND EVERY RECOUNT KICKS IT, so what
// says nothing when it changes, as a pause that ends or a call that lapses, is seen
// within seconds.
func (c *Coordinator) keepRoomLine(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.room.kick:
			c.callForRoom()
		}
	}
}

// callForRoom calls the seats at the head of the line that have room together, and those
// whose run needs none any more, each one's mail handed back to its inbox. OFF THIS CALL,
// since the in-memory queue runs what is handed back before it answers.
func (c *Coordinator) callForRoom() {
	c.mu.Lock()
	waiting := len(c.room.seats) > 0
	c.mu.Unlock()
	if !waiting {
		return
	}
	starts := c.seatStarts()
	c.mu.Lock()
	now := c.now()
	line := c.inLineLocked(starts, now)
	fit, _ := c.fittingLocked(line, c.idleNeedsLocked(starts, now, ""))
	var called []string
	for handle, seat := range c.room.seats {
		start, here := starts[handle]
		free := here && start.Needs == (BoxRoom{}) && c.mayStartLocked(handle, start)
		first := slices.ContainsFunc(line[:fit], func(t roomTurn) bool { return t.handle == handle })
		if seat.called.IsZero() && (free || first) {
			seat.called = now
			called = append(called, handle)
		}
	}
	c.mu.Unlock()
	for _, handle := range called {
		c.Detach(func(ctx context.Context) { c.callSeat(ctx, handle) })
	}
}

// callSeat hands back handle's mail that waits for room. One that could not be is
// called again when the line is next judged.
func (c *Coordinator) callSeat(ctx context.Context, handle string) {
	n, err := c.HandBack(ctx, handle, RoomKey)
	if err != nil {
		log.WarnContext(ctx, "sandbox_room_call_failed", "agent", handle, "error", err.Error(),
			"detail", "the mail waiting for room stays aside and is handed back at the next try")
		c.mu.Lock()
		if seat := c.room.seats[handle]; seat != nil {
			seat.called = time.Time{}
		}
		c.mu.Unlock()
		return
	}
	log.DebugContext(ctx, "sandbox_room_called", "agent", handle, "deliveries", n)
}
