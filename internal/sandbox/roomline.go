package sandbox

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A TURN TAKES ITS RUN'S ROOM BEFORE IT STARTS (ADR-3163), on the node's machine or, for
// a box that is a pod, in its namespace's quota (kube_room.go): a delivery that would
// start one asks for what its run needs ([Coordinator.ClaimRoom]) and, where there is
// none yet, waits aside on its seat's inbox under [RoomKey], where newer messages still
// join it. A launch that waits holds its seat's slot and the node's turn; mail holds none.
//
// THE SEATS WHOSE MAIL WAITS STAND IN LINE, one line to a place, the fewest runs first and
// then the longest wait. One that does not fit stops those behind it, or lighter runs
// could pass it for ever. As room frees, those at the head that fit together are CALLED:
// their mail is handed back and asks again, and each keeps its place until it has. A seat
// with a run going leaves an idle one here room to start ([roomJudge.idleNeeds]).

// RoomKey is the key a delivery waits aside under for its run's room. It is no run's
// ([RunKey]), and no conversation key holds a slash before its source's colon.
const RoomKey = "node/room"

// roomCallLife is how long a called seat keeps its place for its mail to ask: THIRTY
// SECONDS. Handed back, a delivery asks once its seat's inbox has let it through, in
// milliseconds unless the seat is dispatching another, which may take minutes: the
// room is then for whoever is next, and the mail asks when it comes.
const roomCallLife = 30 * time.Second

// podRoomEvery is how often the line is judged again while a seat waits for a pod:
// FIFTEEN SECONDS, the pace a node reads its own machine at. No other node says when a
// box of its own ends, so the quota is read again.
const podRoomEvery = 15 * time.Second

// RunRoom is the room a run needs to start, in the one place its box is made.
type RunRoom struct {
	// Host is what it holds of the node's machine, nothing for a box made elsewhere.
	Host BoxRoom
	// Pod says that its box is a pod, held to its namespace's quota, and Used is the most
	// its agent's last boxes used, which sizes it ([kubeSizeFor]).
	Pod  bool
	Used coord.BoxUse
}

// most is the room that has space for either of r and o: for a box that is a pod, one at
// the least size, which any may start at.
func (r RunRoom) most(o RunRoom) RunRoom {
	return RunRoom{Host: r.Host.most(o.Host), Pod: r.Pod || o.Pod}
}

// RoomAsk is a turn about to start: its seat, the wakes it starts on, and the room its
// run needs, nothing for one that waits for none.
type RoomAsk struct {
	Handle string
	Wakes  []string
	Needs  RunRoom
}

// SeatStart is what the engine knows of a seat's next turn ([CoordinatorOptions.SeatStart]):
// the room its run would need, whatever holds it, and whether something other than room
// keeps one from starting now, as a pause does.
type SeatStart struct {
	Needs RunRoom
	Held  bool
}

// roomLine is the seats whose mail waits for room, by handle, and the room given to
// turns whose launch has not taken it. Under the coordinator's mu; kick asks for the
// line to be judged again ([Coordinator.keepRoomLine]).
type roomLine struct {
	seats  map[string]*roomSeat
	claims map[*RoomClaim]struct{}
	kick   chan struct{}
	// podsLack is what the namespace's quota was last short of for the first in line.
	podsLack podAmounts
}

// roomSeat is a seat's mail waiting for room: since when each wake has waited, by its
// id, and when the seat was last called, zero for one that has asked since. WHAT ITS RUN
// NEEDS, AND WHERE, IS THE ENGINE'S TO SAY AS THE LINE IS JUDGED ([SeatStart.Needs]), and
// no figure of its asking: its company may have made its boxes smaller, or moved them,
// since.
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

// waits is since when each of wakes has waited.
func (s *roomSeat) waits(wakes []string) map[string]time.Time {
	waits := make(map[string]time.Time, len(wakes))
	for _, wake := range wakes {
		waits[wake] = s.wakes[wake]
	}
	return waits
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
	// room is what it holds of the node's machine, and box what the run's box takes of
	// its namespace's quota, whichever of the two needs says.
	room  *BoxAdmission
	box   podAmounts
	needs RunRoom
	// waited is since when each wake it was given for had waited.
	waited map[string]time.Time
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
	if r.needs.Pod {
		r.c.kickRoomLine()
	}
}

// KeepPlace puts what r was given for back in line with the wait it had, for a turn whose
// create found the quota full: another node's box took that room first. Its delivery
// comes back spaced as a failed one is, and asks again.
func (r *RoomClaim) KeepPlace() {
	if r == nil || !r.needs.Pod || len(r.waited) == 0 {
		return
	}
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	seat := r.c.room.seats[r.handle]
	if seat == nil {
		seat = &roomSeat{wakes: map[string]time.Time{}}
		r.c.room.seats[r.handle] = seat
	}
	maps.Copy(seat.wakes, r.waited)
}

// roomGiven is the room on the node turn was given as it started, nil for a turn given
// none. What its launch takes of it is no longer there for the claim to release. Room for
// a pod is given back here where cell makes none, its company having moved its boxes
// since: the launch may wait on this machine, and another's box would wait for it.
func (c *Coordinator) roomGiven(turn string, cell Placement) *BoxAdmission {
	c.mu.Lock()
	defer c.mu.Unlock()
	claim := c.claimOfLocked(turn)
	if claim == nil {
		return nil
	}
	if claim.needs.Pod && cell != Kubernetes {
		claim.releaseLocked()
	}
	return claim.room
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
// needs none or the node keeps none. An error that is not [ErrNoRoom] is a place that did
// not say what it has.
//
// [ErrNoRoom] where there is none yet: the seat is in line, and its delivery waits
// aside under [RoomKey] until the seat is called; again says that every wake of it
// waited before. A DELIVERY NEVER PASSES ITS SEAT'S OLDER MAIL: while that waits, one
// that has not waited joins it, even where its place does not say what it has, and the
// whole is handed back in the order it came.
func (c *Coordinator) ClaimRoom(ctx context.Context, ask RoomAsk) (claim *RoomClaim, again bool, err error) {
	if !ask.Needs.Pod && !c.boxBudget.keeps() {
		return nil, false, nil
	}
	if ask.Handle == "" || len(ask.Wakes) == 0 {
		return nil, false, errors.New("sandbox: a turn asking for room names its seat and the wakes it starts on")
	}
	j, unread := c.judgeRoom(ctx, ask.Needs.Pod)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	seat := c.room.seats[ask.Handle]
	if seat == nil {
		seat = &roomSeat{wakes: map[string]time.Time{}}
	}
	since, waited := seat.since(ask.Wakes, now)
	passes := !waited && len(seat.wakes) > 0 && !seat.lapsed(now)
	if unread != nil && !passes {
		c.leaveRoomLineLocked(ask.Handle, ask.Wakes) // Its turn starts.
		return nil, false, unread
	}
	again = !slices.ContainsFunc(ask.Wakes, func(wake string) bool { _, known := seat.wakes[wake]; return !known })
	turn := roomTurn{handle: ask.Handle, needs: ask.Needs, since: since}
	for _, wake := range ask.Wakes {
		if _, known := seat.wakes[wake]; !known {
			seat.wakes[wake] = now
		}
	}
	if !passes {
		if claim, err = j.claim(turn); err == nil {
			if claim != nil {
				claim.waited = seat.waits(ask.Wakes)
			}
			c.leaveRoomLineLocked(ask.Handle, ask.Wakes)
			return claim, false, nil
		}
	}
	seat.called = time.Time{}
	c.room.seats[ask.Handle] = seat
	if passes || ask.Needs.Pod {
		// A pod's line is looked at from here on, whatever else goes on ([podRoomEvery]).
		c.kickRoomLine()
	}
	if !again && unread == nil {
		j.sayWaits(ctx, turn)
	}
	return nil, again, ErrNoRoom
}

// RoomNow takes the room a run of handle's seat needs for a turn somebody waits for, as
// a meet's is: now, else [ErrNoRoom], and no place in line. turn is the one a meet's
// start runs ([Coordinator.BindMeetClaim]), "" for one not named yet. Any other error is
// a place that did not say what it has.
func (c *Coordinator) RoomNow(ctx context.Context, handle, turn string, needs RunRoom) (*RoomClaim, error) {
	if !needs.Pod && !c.boxBudget.keeps() {
		return nil, nil
	}
	j, err := c.judgeRoom(ctx, needs.Pod)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	claim, err := j.claim(roomTurn{handle: handle, turn: turn, needs: needs, since: j.now})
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
// room now, for a caller that asks before it decides: turn, "" for one not named yet, whose
// slot a meet's claim may hold already. Nothing is taken. An error is a place that did not
// say what it has.
func (c *Coordinator) HasRoom(ctx context.Context, handle, turn string, needs RunRoom) (bool, error) {
	if needs == (RunRoom{}) || !needs.Pod && !c.boxBudget.keeps() {
		return true, nil
	}
	j, err := c.judgeRoom(ctx, needs.Pod)
	if err != nil {
		return false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ask, first := j.ask(roomTurn{handle: handle, turn: turn, needs: needs, since: j.now})
	return first && j.fits(ask), nil
}

// roomJudge is one judging of a line, by what the engine says of each seat at one time:
// the line for the node's machine, by its budget ([BoxBudget]), or, where pod is set, the
// one for the boxes' namespace, by what was just read of it. All but its making is under
// the coordinator's mu.
type roomJudge struct {
	c      *Coordinator
	starts map[string]SeatStart
	now    time.Time
	pod    bool
	pods   podRoom
}

// judgeRoom makes a judging of one place's line, off mu: what it asks the store, the
// cluster and the engine takes time, or locks of their own.
func (c *Coordinator) judgeRoom(ctx context.Context, pod bool) (*roomJudge, error) {
	j := &roomJudge{c: c, pod: pod}
	var err error
	if pod {
		j.pods, err = c.readPods(ctx)
	} else {
		err = c.boxesCounted(ctx)
	}
	if err != nil {
		return nil, err
	}
	j.starts, j.now = c.seatStarts(), c.now()
	return j, nil
}

// podsLeft is what the namespace has left beside the boxes of the turns given room in it
// that its quota has not counted.
func (j *roomJudge) podsLeft() podRoom {
	left := j.pods
	for claim := range j.c.room.claims {
		if !left.made[claim.turn] {
			left = left.without(claim.box)
		}
	}
	return left
}

// fits reports whether t's run has room now.
func (j *roomJudge) fits(t turnRoom) bool {
	if !j.pod {
		return !j.c.boxBudget.keeps() || j.c.boxBudget.fits(t)
	}
	_, lacks := j.podsLeft().lacks(t)
	return lacks == (podAmounts{})
}

// claim takes the room turn's run needs where it has some now, else [ErrNoRoom]; nil
// where it needs none.
func (j *roomJudge) claim(turn roomTurn) (*RoomClaim, error) {
	if turn.needs == (RunRoom{}) {
		return nil, nil
	}
	ask, first := j.ask(turn)
	if !first {
		return nil, ErrNoRoom
	}
	claim := &RoomClaim{c: j.c, handle: turn.handle, needs: turn.needs}
	if j.pod {
		box, lacks := j.podsLeft().lacks(ask)
		if lacks != (podAmounts{}) {
			return nil, ErrNoRoom
		}
		claim.box = box
		j.c.boxBudget.podWaited(j.now.Sub(turn.since))
	} else {
		if claim.room = j.c.boxBudget.take(ask); claim.room == nil {
			return nil, ErrNoRoom
		}
		j.c.boxBudget.waited(true, j.now.Sub(turn.since))
	}
	j.c.room.claims[claim] = struct{}{}
	return claim, nil
}

// sayWaits logs that turn's messages wait, with what its place has.
func (j *roomJudge) sayWaits(ctx context.Context, turn roomTurn) {
	if j.pod {
		_, lacks := j.podsLeft().lacks(turn.asks(nil, RunRoom{}))
		log.InfoContext(ctx, "sandbox_turn_waits_for_quota", "agent", turn.handle, "short", lacks.String(),
			"detail", "the quota of the boxes' namespace has no room yet for the run's box beside those of the "+
				"agents before it in line, so the message waits on its agent's inbox; it starts once there is, "+
				"the agents with the fewest runs first")
		return
	}
	log.InfoContext(ctx, "sandbox_turn_waits_for_room", "agent", turn.handle, "needs", turn.needs.Host,
		"held", j.c.boxBudget.Held(), "others", j.c.boxBudget.Others(), "room", j.c.boxBudget.Room(),
		"detail", "the node has no room for the run yet, so the message waits on its agent's inbox; "+
			"it starts once there is, the agents with the fewest runs first")
}

// ask is what turn asks its place for, where it stands in line, first whether every seat
// before it there has room. Its own seat's place is the one it asks at.
func (j *roomJudge) ask(turn roomTurn) (ask turnRoom, first bool) {
	turn.running = j.c.runningLocked(turn.handle)
	if j.c.meetClaimOfLocked(turn.handle, turn.turn) {
		turn.running-- // Its own slot, which its meet's claim holds.
	}
	ahead := slices.DeleteFunc(j.line(), func(t roomTurn) bool {
		return t.handle == turn.handle || turn.compare(t) < 0
	})
	idle := j.idleNeeds(turn.handle)
	beside := j.fitting(ahead, idle)
	return turn.asks(beside, idle), len(beside) == len(ahead)
}

// roomTurn is a seat's next turn as the line judges it: the room its run needs, how
// many runs the seat has, and since when its mail has waited; turn is its id where a
// meet's claim already holds its slot.
type roomTurn struct {
	handle, turn string
	needs        RunRoom
	running      int
	since        time.Time
}

// compare is the line's order.
func (t roomTurn) compare(o roomTurn) int {
	return cmp.Or(cmp.Compare(t.running, o.running), t.since.Compare(o.since), strings.Compare(t.handle, o.handle))
}

// asks is what t asks its place for, behind turns that need beside.
func (t roomTurn) asks(beside []RunRoom, idle RunRoom) turnRoom {
	ask := turnRoom{needs: t.needs, beside: beside}
	if t.running > 0 {
		ask.further, ask.leaves = true, idle
	}
	return ask
}

// line is the seats in line for the judged place, in order: those whose mail waits for
// room alone, and not for a call that lapsed, each by what its run needs as the engine
// has it now; one whose run needs none any more waits for none.
func (j *roomJudge) line() []roomTurn {
	var line []roomTurn
	for handle, seat := range j.c.room.seats {
		start := j.starts[handle]
		if start.Needs != (RunRoom{}) && start.Needs.Pod == j.pod && !seat.lapsed(j.now) &&
			j.c.mayStartLocked(handle, start) {
			line = append(line, roomTurn{handle: handle, needs: start.Needs, running: j.c.runningLocked(handle),
				since: seat.oldest()})
		}
	}
	slices.SortFunc(line, roomTurn.compare)
	return line
}

// fitting is what those at the head of line need that have room together.
func (j *roomJudge) fitting(line []roomTurn, idle RunRoom) []RunRoom {
	var needs []RunRoom
	for _, turn := range line {
		if !j.fits(turn.asks(needs, idle)) {
			break
		}
		needs = append(needs, turn.needs)
	}
	return needs
}

// mayStartLocked reports whether a turn of handle's seat could start now, room aside:
// nothing holds it ([SeatStart.Held]), it owes no answer, and it is below its cap.
// Under mu.
func (c *Coordinator) mayStartLocked(handle string, start SeatStart) bool {
	return !start.Held && len(c.owed[handle]) == 0 && c.runningLocked(handle) < c.capOf(handle)
}

// idleNeeds is the most room any idle seat's first run would take now, in either place,
// which a further run of another leaves free where it goes. Idle is a seat of this node's
// but ask's that has no run and could start one, none of its mail in line; one whose run
// has no room as it is holds nobody back.
func (j *roomJudge) idleNeeds(ask string) RunRoom {
	var most RunRoom
	for handle, start := range j.starts {
		seat := j.c.room.seats[handle]
		waits := seat != nil && !seat.lapsed(j.now)
		if handle != ask && !waits && j.c.runningLocked(handle) == 0 && j.c.mayStartLocked(handle, start) &&
			j.fits(turnRoom{needs: start.Needs}) {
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
// within seconds; and while a seat waits for a pod it looks again on its own
// ([podRoomEvery]).
func (c *Coordinator) keepRoomLine(ctx context.Context) {
	var again <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.room.kick:
		case <-again:
		}
		again = nil
		if c.callForRoom(ctx) {
			again = time.After(podRoomEvery)
		}
	}
}

// callForRoom calls the seats at the head of each line that have room together, and those
// whose run needs none any more, and reports whether any waits for a pod.
func (c *Coordinator) callForRoom(ctx context.Context) bool {
	c.mu.Lock()
	waiting := len(c.room.seats) > 0
	c.mu.Unlock()
	if !waiting {
		return false
	}
	starts := c.seatStarts()
	c.mu.Lock()
	now := c.now()
	var host, pods bool
	var called []string
	for handle, seat := range c.room.seats {
		switch start, here := starts[handle]; {
		case start.Needs.Pod:
			pods = true
		case start.Needs != (RunRoom{}):
			host = true
		case here && seat.called.IsZero() && c.mayStartLocked(handle, start):
			seat.called = now
			called = append(called, handle)
		}
	}
	c.mu.Unlock()
	c.callSeats(called)
	if host {
		c.callLine(ctx, false)
	}
	if pods {
		c.callLine(ctx, true)
	}
	return pods
}

// callLine calls the seats at the head of one place's line that have room together.
func (c *Coordinator) callLine(ctx context.Context, pod bool) {
	j, err := c.judgeRoom(ctx, pod)
	if err != nil {
		log.DebugContext(ctx, "sandbox_room_unread", "pods", pod, "error", err.Error(),
			"detail", "those waiting stay in line until the next look")
		return
	}
	c.mu.Lock()
	line := j.line()
	var called []string
	for i := range j.fitting(line, j.idleNeeds("")) {
		if seat := c.room.seats[line[i].handle]; seat.called.IsZero() {
			seat.called = j.now
			called = append(called, line[i].handle)
		}
	}
	if pod && len(line) > 0 {
		_, c.room.podsLack = j.podsLeft().lacks(line[0].asks(nil, RunRoom{}))
	}
	c.mu.Unlock()
	c.callSeats(called)
}

// callSeats hands back the mail of each seat just called. OFF THIS CALL, since the
// in-memory queue runs what is handed back before it answers.
func (c *Coordinator) callSeats(handles []string) {
	for _, handle := range handles {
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
