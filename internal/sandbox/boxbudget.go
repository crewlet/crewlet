package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// THE NODE'S BOX BUDGET (#1771, #3093): the room on the node's machine its boxes'
// runs are admitted against, in memory (internal/nodebudget's Lines.Boxes) and
// processors. A launch that does not fit waits in arrival order, so a heavy one is
// never passed by lighter ones behind it. NOTHING IT WAITS FOR MAY WAIT ON IT: it
// holds its turn's slot and its seat's control topic, both of which a finished run's
// collection takes, and that run's next launch queues behind it. So a run holds its
// room while its job is at work, and gives it back on the poll that finds the job over
// ([BoxBudget.JobOver]). What the runs hold is DERIVED, not only kept by events: every
// pass that lists them hands the budget what their rows say ([BoxBudget.Recount]), so
// a release missed heals at the next, counted. Keyed by box, not turn: a host's sweep
// kills a turn's old box while its new one runs.

// BoxRoom is what a run at work holds of its node's machine, or a node has for its
// runs.
//
// THE TWO ARE NOT ALIKE. Running out of memory kills a run, so a run holds the most
// it may need. Running short of processors only slows runs down, so it holds what it
// uses on average.
type BoxRoom struct {
	// Memory is in bytes and CPU in thousandths of a core.
	Memory int64 `json:"memory_bytes,omitempty"`
	CPU    int64 `json:"cpu_millicores,omitempty"`
}

func (r BoxRoom) plus(o BoxRoom) BoxRoom {
	return BoxRoom{Memory: r.Memory + o.Memory, CPU: r.CPU + o.CPU}
}
func (r BoxRoom) minus(o BoxRoom) BoxRoom {
	return BoxRoom{Memory: r.Memory - o.Memory, CPU: r.CPU - o.CPU}
}

// past is how far r goes past room, each nothing where it does not. Room for no
// processors is a machine whose cores were not read, which hold nothing back.
func (r BoxRoom) past(room BoxRoom) BoxRoom {
	over := BoxRoom{Memory: max(0, r.Memory-room.Memory)}
	if room.CPU > 0 {
		over.CPU = max(0, r.CPU-room.CPU)
	}
	return over
}

// Within is r held to room: a run that may need more than the whole of it is given
// the whole of it, and so runs alone rather than never.
func (r BoxRoom) Within(room BoxRoom) BoxRoom { return r.minus(r.past(room)) }

// LogValue is r on a log line.
func (r BoxRoom) LogValue() slog.Value {
	return slog.GroupValue(slog.Int64("memory_mib", r.Memory>>20), slog.Int64("cpu_millicores", r.CPU))
}

// ErrBoxTooHeavy is a launch holding more than the node has for all its boxes: no
// release lets it in, so the caller weighs it lighter ([BoxRoom.Within]) or refuses
// it.
var ErrBoxTooHeavy = errors.New("sandbox: the run needs more room than the node has for its boxes")

// BoxMeter is told what the budget measures: each wait and how it ended, what is
// held whenever it moves, and the bytes each correction a recount made moved.
type BoxMeter interface {
	BoxWaited(granted bool, waited time.Duration)
	BoxHeld(held BoxRoom)
	BoxCorrected(bytes int64)
}

// BoxBudget is one node's box budget. The zero room admits everything and holds
// nothing: a node keeping no memory for its boxes.
type BoxBudget struct {
	room  BoxRoom
	meter BoxMeter
	now   func() time.Time

	mu sync.Mutex
	// bound is what each box holds for the job at work in it, by its id.
	bound map[string]BoxHold
	// over is the job each box was last in, where this node knows it is over and
	// the box's row may not say so yet ([BoxBudget.JobOver]): no recount gives the
	// box that job's room back. One found at work after all is taken out
	// ([BoxBudget.JobAtWork]).
	over map[string]string
	// counted is whether a recount has read what the node's runs hold since this
	// budget was made ([BoxBudget.Counted]).
	counted bool
	// gen counts the budget's moves of a box, and changed is the one each
	// box last moved at, so a recount leaves alone a box that moved after its
	// listing was asked for ([BoxBudget.Mark]).
	gen     uint64
	changed map[string]uint64
	// granted is what admissions not yet bound to a run hold.
	granted map[*BoxAdmission]BoxRoom
	// queue is the waiting admissions, in arrival order.
	queue []*boxWaiter
}

// BoxHold is what a box holds of its node's machine: the room of the job in it, by
// the launch that started that job; no room once the job is over.
type BoxHold struct {
	Launch string
	Room   BoxRoom
}

// boxWaiter is one admission waiting for room, handed its grant on ready.
type boxWaiter struct {
	needs BoxRoom
	ready chan *BoxAdmission
}

// BoxAdmission is one launch's hold: given back by [BoxAdmission.Release] where
// the launch opens no box, or moved onto the run by [BoxAdmission.Bind].
type BoxAdmission struct {
	b     *BoxBudget
	holds BoxRoom
}

// NewBoxBudget is a budget of room told to meter (nil measures nothing).
func NewBoxBudget(room BoxRoom, meter BoxMeter) *BoxBudget {
	b := &BoxBudget{room: room, meter: meter, now: time.Now, bound: map[string]BoxHold{},
		over: map[string]string{}, changed: map[string]uint64{}, granted: map[*BoxAdmission]BoxRoom{}}
	if meter != nil {
		meter.BoxHeld(BoxRoom{})
	}
	return b
}

// Room is what the budget admits against; the zero room where it keeps none.
func (b *BoxBudget) Room() BoxRoom {
	if b == nil {
		return BoxRoom{}
	}
	return b.room
}

// keeps reports whether the budget holds anything back.
func (b *BoxBudget) keeps() bool { return b.Room().Memory > 0 }

// Admit waits, within ctx and in arrival order, for the room needs asks,
// calling waiting once where it has to wait. A budget with no room of its own
// admits at once and holds nothing.
func (b *BoxBudget) Admit(ctx context.Context, needs BoxRoom, waiting func()) (*BoxAdmission, error) {
	if !b.keeps() {
		return &BoxAdmission{}, nil
	}
	if needs.Memory <= 0 || needs.CPU < 0 || needs.past(b.room) != (BoxRoom{}) {
		return nil, fmt.Errorf("%w: %d bytes and %d millicores of %d and %d", ErrBoxTooHeavy, needs.Memory,
			needs.CPU, b.room.Memory, b.room.CPU)
	}
	began := b.now()
	b.mu.Lock()
	if len(b.queue) == 0 && b.fitsLocked(needs) {
		a := b.grantLocked(needs)
		b.mu.Unlock()
		b.waited(true, began)
		return a, nil
	}
	w := &boxWaiter{needs: needs, ready: make(chan *BoxAdmission, 1)}
	b.queue = append(b.queue, w)
	b.mu.Unlock()
	if waiting != nil {
		waiting()
	}
	select {
	case a := <-w.ready:
		b.waited(true, began)
		return a, nil
	case <-ctx.Done():
		b.mu.Lock()
		select {
		case a := <-w.ready:
			// GRANTED AS IT GAVE UP: the room it was handed is given on.
			delete(b.granted, a)
			b.dispatchLocked()
			b.heldChangedLocked()
		default:
			b.dropLocked(w)
		}
		b.mu.Unlock()
		b.waited(false, began)
		return nil, ctx.Err()
	}
}

// Short is how much more room the admission at the head of the queue needs
// beside what is held; nothing where none waits.
func (b *BoxBudget) Short() BoxRoom {
	if b == nil {
		return BoxRoom{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.queue) == 0 {
		return BoxRoom{}
	}
	return b.heldLocked().plus(b.queue[0].needs).past(b.room)
}

// Holds reports the room box holds; nothing where it holds none.
func (b *BoxBudget) Holds(box string) BoxRoom {
	if b == nil {
		return BoxRoom{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bound[box].Room
}

// Bind moves a's hold onto box for launch, whose job is started in it. The box
// holds it until that job is over ([BoxBudget.JobOver]) or the box is gone
// ([BoxBudget.Release]), in place of anything it held for a job before.
func (a *BoxAdmission) Bind(box, launch string) {
	if a == nil || a.b == nil {
		return
	}
	b := a.b
	b.mu.Lock()
	defer b.mu.Unlock()
	w, ok := b.granted[a]
	if !ok {
		return
	}
	delete(b.granted, a)
	b.bound[box] = BoxHold{Launch: launch, Room: w}
	delete(b.over, box)
	b.movedLocked(box)
	b.dispatchLocked()
	b.heldChangedLocked()
}

// Release gives a's hold back where its launch opened no box. A bound or
// released admission gives nothing.
func (a *BoxAdmission) Release() {
	if a == nil || a.b == nil {
		return
	}
	b := a.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.granted[a]; !ok {
		return
	}
	delete(b.granted, a)
	b.dispatchLocked()
	b.heldChangedLocked()
}

// Holds is the room a holds.
func (a *BoxAdmission) Holds() BoxRoom {
	if a == nil {
		return BoxRoom{}
	}
	return a.holds
}

// JobOver gives back what box holds for launch, whose job is over or was ended
// by its node: its harness is gone or about to be, whatever the box is kept for.
// A box at work on a later launch keeps what it holds for that one.
func (b *BoxBudget) JobOver(box, launch string) {
	if !b.keeps() || box == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	held, bound := b.bound[box]
	switch {
	case bound && held.Launch == launch:
		b.giveBackLocked(box, launch)
	case !bound:
		// SAID AGAIN IS A MOVE TOO, so a poll begun before it does not have the
		// job at work after it ([BoxBudget.JobAtWork]).
		b.over[box] = launch
		b.movedLocked(box)
	}
}

// JobAtWork has box hold its room for hold's launch again: its job was taken for
// over ([BoxBudget.JobOver]) as its box went out of reach, and a poll begun after
// mark ([BoxBudget.Mark]) saw it at work. Held whatever else was let in since,
// past the node's room if need be: it is a job at work, and the next launch waits.
// A job said over since mark stays so, and a box at work on a later launch keeps
// what it holds for that one.
func (b *BoxBudget) JobAtWork(mark uint64, box string, hold BoxHold) {
	if !b.keeps() || box == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if over, known := b.over[box]; !known || over != hold.Launch || b.changed[box] > mark {
		return
	}
	delete(b.over, box)
	if hold.Room != (BoxRoom{}) {
		b.bound[box] = hold
	}
	b.movedLocked(box)
	b.heldChangedLocked()
}

// Release gives back the room box holds, the box gone and its job with it.
func (b *BoxBudget) Release(box string) {
	if !b.keeps() || box == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if held, bound := b.bound[box]; bound {
		b.giveBackLocked(box, held.Launch)
	}
}

// Mark is the budget's place now, taken before a listing of the runs is asked
// for and handed to the recount made from it ([BoxBudget.Recount]).
func (b *BoxBudget) Mark() uint64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gen
}

// Recount sets what boxes hold to held, each box on this node's host a row
// names by its id, as the listing of the runs found them, returning the bytes
// it corrected: room held for a job no row names (a release missed), or one
// missing for a job at work. No correction are a row saying the job it names is
// over, and what the node's first count finds at work from before it started.
// Metered here, logged by the caller. A box that moved since mark is the
// budget's word, not the listing's, which may predate the move; so is a job the
// budget knows is over, whatever its row says.
func (b *BoxBudget) Recount(mark uint64, held map[string]BoxHold) int64 {
	if !b.keeps() {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	first := !b.counted
	b.counted = true
	var corrected int64
	for box, was := range b.bound {
		if b.changed[box] > mark {
			continue
		}
		now := b.atWorkLocked(box, held)
		if now.Room != (BoxRoom{}) || held[box].Launch != was.Launch {
			corrected += abs(was.Room.Memory - now.Room.Memory)
		}
		if now.Room == (BoxRoom{}) {
			delete(b.bound, box)
		} else {
			b.bound[box] = now
		}
	}
	for box := range held {
		if _, bound := b.bound[box]; bound || b.changed[box] > mark {
			continue
		}
		if now := b.atWorkLocked(box, held); now.Room != (BoxRoom{}) {
			if !first {
				corrected += now.Room.Memory
			}
			b.bound[box] = now
		}
	}
	// A JOB NO ROW NAMES ANY MORE needs no remembering: its box went, or holds a
	// later launch's.
	for box, launch := range b.over {
		if b.changed[box] <= mark && held[box].Launch != launch {
			delete(b.over, box)
		}
	}
	// A MOVE THE LISTING HAS CAUGHT UP WITH is the listing's again.
	for box, at := range b.changed {
		if at <= mark {
			delete(b.changed, box)
		}
	}
	if corrected != 0 && b.meter != nil {
		b.meter.BoxCorrected(corrected)
	}
	b.dispatchLocked()
	b.heldChangedLocked()
	return corrected
}

// Counted reports whether a recount has read what the node's runs hold since
// this budget was made: before one, it holds nothing for the jobs at work from
// before the node started.
func (b *BoxBudget) Counted() bool {
	if !b.keeps() {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.counted
}

// atWorkLocked is what held has box holding, nothing for a job known over.
func (b *BoxBudget) atWorkLocked(box string, held map[string]BoxHold) BoxHold {
	hold := held[box]
	if over, known := b.over[box]; known && over == hold.Launch {
		return BoxHold{}
	}
	return hold
}

// Held is what the budget holds now: every run's and every admission's.
func (b *BoxBudget) Held() BoxRoom {
	if b == nil {
		return BoxRoom{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heldLocked()
}

// fitsLocked reports whether needs fits beside what is held.
func (b *BoxBudget) fitsLocked(needs BoxRoom) bool {
	return b.heldLocked().plus(needs).past(b.room) == (BoxRoom{})
}

func (b *BoxBudget) heldLocked() BoxRoom {
	var all BoxRoom
	for _, hold := range b.bound {
		all = all.plus(hold.Room)
	}
	for _, r := range b.granted {
		all = all.plus(r)
	}
	return all
}

// giveBackLocked frees what box holds for launch, whose job is over, and lets
// in who fits.
func (b *BoxBudget) giveBackLocked(box, launch string) {
	delete(b.bound, box)
	b.over[box] = launch
	b.movedLocked(box)
	b.dispatchLocked()
	b.heldChangedLocked()
}

// movedLocked records that box was bound, or its job over or at work after all, now.
func (b *BoxBudget) movedLocked(box string) {
	b.gen++
	b.changed[box] = b.gen
}

// grantLocked holds needs for a new admission.
func (b *BoxBudget) grantLocked(needs BoxRoom) *BoxAdmission {
	a := &BoxAdmission{b: b, holds: needs}
	b.granted[a] = needs
	b.heldChangedLocked()
	return a
}

// dispatchLocked grants the waiters at the head that fit now, in order: one
// that does not fit stops the rest behind it, so the heaviest is never passed.
// The grant is held here, before its waiter wakes, so no later dispatch hands
// the same room on.
func (b *BoxBudget) dispatchLocked() {
	for len(b.queue) > 0 {
		w := b.queue[0]
		if !b.fitsLocked(w.needs) {
			return
		}
		b.queue = b.queue[1:]
		w.ready <- b.grantLocked(w.needs)
	}
}

// dropLocked takes a waiter that gave up out of the queue, and readies those
// behind it it no longer blocks.
func (b *BoxBudget) dropLocked(w *boxWaiter) {
	for i, q := range b.queue {
		if q == w {
			b.queue = append(b.queue[:i], b.queue[i+1:]...)
			break
		}
	}
	b.dispatchLocked()
}

func (b *BoxBudget) heldChangedLocked() {
	if b.meter != nil {
		b.meter.BoxHeld(b.heldLocked())
	}
}

func (b *BoxBudget) waited(granted bool, began time.Time) {
	if b.meter != nil {
		b.meter.BoxWaited(granted, b.now().Sub(began))
	}
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}
