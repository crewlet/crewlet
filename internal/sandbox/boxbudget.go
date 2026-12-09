package sandbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// THE NODE'S BOX BUDGET (#1771): the line of the node's memory its boxes'
// harness runs are admitted against (internal/nodebudget's Lines.Boxes), each
// run holding its weight from its admission until its box is gone. A launch
// that does not fit waits in arrival order, so a heavy one is never passed by
// lighter ones behind it. What the runs hold is DERIVED, not only kept by
// events: every pass that lists the node's runs hands the budget their weights
// ([BoxBudget.Recount]), so a teardown that missed its release heals at the
// next pass, counted, rather than holding the line for ever. Keyed by box, not
// turn: a host's sweep kills a turn's old box while its new one runs.

// ErrBoxTooHeavy is a launch weighing more than the whole line: no release
// lets it in, so the caller weighs it lighter (the session not continued) or
// refuses it.
var ErrBoxTooHeavy = errors.New("sandbox: the run weighs more than the node keeps for its boxes' harness runs")

// BoxMeter is told what the budget measures: each wait and how it ended, the
// bytes held whenever they move, and each correction a recount made.
type BoxMeter interface {
	BoxWaited(admitted bool, waited time.Duration)
	BoxHeld(bytes int64)
	BoxCorrected(bytes int64)
	BoxReclaimed()
}

// BoxBudget is one node's box budget. The zero line admits everything and
// holds nothing: a node keeping no line for its boxes.
type BoxBudget struct {
	line  int64
	meter BoxMeter
	now   func() time.Time

	mu sync.Mutex
	// bound is each box's weight, by its id.
	bound map[string]int64
	// gen counts the budget's binds and releases, and changed is the one each
	// box last moved at, so a recount leaves alone a box that moved after its
	// listing was asked for ([BoxBudget.Mark]).
	gen     uint64
	changed map[string]uint64
	// granted is what admissions not yet bound to a run hold.
	granted map[*BoxAdmission]int64
	// queue is the waiting admissions, in arrival order.
	queue []*boxWaiter
}

// boxWaiter is one admission waiting for room, handed its grant on ready.
type boxWaiter struct {
	own    string
	weight int64
	ready  chan *BoxAdmission
}

// BoxAdmission is one launch's hold: given back by [BoxAdmission.Release] where
// the launch opens no box, or moved onto the run by [BoxAdmission.Bind].
type BoxAdmission struct {
	b      *BoxBudget
	weight int64
}

// NewBoxBudget is a budget of line bytes told to meter (nil measures nothing).
func NewBoxBudget(line int64, meter BoxMeter) *BoxBudget {
	b := &BoxBudget{line: line, meter: meter, now: time.Now, bound: map[string]int64{},
		changed: map[string]uint64{}, granted: map[*BoxAdmission]int64{}}
	if meter != nil {
		meter.BoxHeld(0)
	}
	return b
}

// Line is the bytes the budget admits against; zero where it keeps none.
func (b *BoxBudget) Line() int64 {
	if b == nil {
		return 0
	}
	return b.line
}

// Admit waits, within ctx and in arrival order, for weight bytes of the line,
// calling waiting once where it has to wait. own is the box on this node the
// launch's row names, "" for none, which is not in its way: the launch
// continues in it, holding this weight in its place, or reclaims it
// ([Coordinator.acquire]). A budget with no line admits at once and holds
// nothing.
func (b *BoxBudget) Admit(ctx context.Context, own string, weight int64, waiting func()) (*BoxAdmission, error) {
	if b == nil || b.line == 0 {
		return &BoxAdmission{}, nil
	}
	if weight <= 0 || weight > b.line {
		return nil, fmt.Errorf("%w: %d bytes of a line of %d", ErrBoxTooHeavy, weight, b.line)
	}
	began := b.now()
	b.mu.Lock()
	if len(b.queue) == 0 && b.fitsLocked(own, weight) {
		a := b.grantLocked(weight)
		b.mu.Unlock()
		b.waited(true, began)
		return a, nil
	}
	w := &boxWaiter{own: own, weight: weight, ready: make(chan *BoxAdmission, 1)}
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
// beside what is held; zero where none waits.
func (b *BoxBudget) Short() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.queue) == 0 {
		return 0
	}
	w := b.queue[0]
	return max(0, b.heldLocked()-b.bound[w.own]+w.weight-b.line)
}

// Holds reports the weight box holds; zero where it holds none.
func (b *BoxBudget) Holds(box string) int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bound[box]
}

// Bind moves a's hold onto box, which holds it until it is gone
// ([BoxBudget.Release]); a box already holding a weight (one kept from the
// job before) holds the new one instead.
func (a *BoxAdmission) Bind(box string) {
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
	b.bound[box] = w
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

// Weight is a's hold in bytes.
func (a *BoxAdmission) Weight() int64 {
	if a == nil {
		return 0
	}
	return a.weight
}

// Release gives back the weight box holds, the box gone.
func (b *BoxBudget) Release(box string) {
	if b == nil || b.line == 0 || box == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.bound[box]; !ok {
		return
	}
	delete(b.bound, box)
	b.movedLocked(box)
	b.dispatchLocked()
	b.heldChangedLocked()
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
// it corrected: a box the budget held that no row names now (a teardown that
// missed its release), or one a row names that the budget did not hold.
// Metered here, logged by the caller; zero where the budget agreed. A box
// bound or released since mark is the budget's word, not the listing's: the
// listing may predate the move.
func (b *BoxBudget) Recount(mark uint64, held map[string]int64) int64 {
	if b == nil || b.line == 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var corrected int64
	for box, w := range b.bound {
		if b.changed[box] <= mark {
			if got := held[box]; got != w {
				corrected += abs(w - got)
				if got == 0 {
					delete(b.bound, box)
				} else {
					b.bound[box] = got
				}
			}
		}
	}
	for box, w := range held {
		if _, ok := b.bound[box]; !ok && b.changed[box] <= mark {
			corrected += w
			b.bound[box] = w
		}
	}
	// A MOVE THE LISTING HAS CAUGHT UP WITH is the listing's again.
	for box, at := range b.changed {
		if at <= mark {
			delete(b.changed, box)
		}
	}
	if corrected == 0 {
		return 0
	}
	if b.meter != nil {
		b.meter.BoxCorrected(corrected)
	}
	b.dispatchLocked()
	b.heldChangedLocked()
	return corrected
}

// Held is the bytes the budget holds now: every run's and every admission's.
func (b *BoxBudget) Held() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heldLocked()
}

// fitsLocked reports whether weight fits for a launch whose own box is own,
// set aside ([BoxBudget.Admit]).
func (b *BoxBudget) fitsLocked(own string, weight int64) bool {
	return b.heldLocked()-b.bound[own]+weight <= b.line
}

func (b *BoxBudget) heldLocked() int64 {
	var n int64
	for _, w := range b.bound {
		n += w
	}
	for _, w := range b.granted {
		n += w
	}
	return n
}

// movedLocked records that box was bound or released now.
func (b *BoxBudget) movedLocked(box string) {
	b.gen++
	b.changed[box] = b.gen
}

// reclaimed meters a paused box reclaimed for the head of the queue.
func (b *BoxBudget) reclaimed() {
	if b != nil && b.meter != nil {
		b.meter.BoxReclaimed()
	}
}

// grantLocked holds weight for a new admission.
func (b *BoxBudget) grantLocked(weight int64) *BoxAdmission {
	a := &BoxAdmission{b: b, weight: weight}
	b.granted[a] = weight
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
		if !b.fitsLocked(w.own, w.weight) {
			return
		}
		b.queue = b.queue[1:]
		w.ready <- b.grantLocked(w.weight)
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

func (b *BoxBudget) waited(admitted bool, began time.Time) {
	if b.meter != nil {
		b.meter.BoxWaited(admitted, b.now().Sub(began))
	}
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}
