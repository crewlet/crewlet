package sandbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// THE NODE'S BOX BUDGET (#1771): the line of the node's memory its boxes'
// harness runs are admitted against (internal/nodebudget's Lines.Boxes). A launch
// that does not fit waits in arrival order, so a heavy one is never passed by
// lighter ones behind it. NOTHING IT WAITS FOR MAY WAIT ON IT: it holds its turn's
// slot and its seat's control topic, both of which a finished run's collection
// takes, and that run's next launch queues behind it. So a run holds its weight
// while its job is at work, and gives it back on the poll that finds the job over
// ([BoxBudget.JobOver]). What the runs hold is DERIVED, not only kept by events:
// every pass that lists them hands the budget what their rows say
// ([BoxBudget.Recount]), so a release missed heals at the next, counted. Keyed by
// box, not turn: a host's sweep kills a turn's old box while its new one runs.

// ErrBoxTooHeavy is a launch weighing more than the whole line: no release
// lets it in, so the caller weighs it lighter (the session not continued) or
// refuses it.
var ErrBoxTooHeavy = errors.New("sandbox: the run weighs more than the node keeps for its boxes' harness runs")

// BoxMeter is told what the budget measures: each wait and how it ended, the
// bytes held whenever they move, and each correction a recount made.
type BoxMeter interface {
	BoxWaited(granted bool, waited time.Duration)
	BoxHeld(bytes int64)
	BoxCorrected(bytes int64)
}

// BoxBudget is one node's box budget. The zero line admits everything and
// holds nothing: a node keeping no line for its boxes.
type BoxBudget struct {
	line  int64
	meter BoxMeter
	now   func() time.Time

	mu sync.Mutex
	// bound is what each box holds for the job at work in it, by its id.
	bound map[string]BoxHold
	// over is the job each box was last in, where this node knows it is over and
	// the box's row may not say so yet ([BoxBudget.JobOver]): no recount gives the
	// box that job's weight back.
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
	granted map[*BoxAdmission]int64
	// queue is the waiting admissions, in arrival order.
	queue []*boxWaiter
}

// BoxHold is what a box holds of the line: the weight of the job in it, by the
// launch that started that job; no weight once the job is over.
type BoxHold struct {
	Launch string
	Weight int64
}

// boxWaiter is one admission waiting for room, handed its grant on ready.
type boxWaiter struct {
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
	b := &BoxBudget{line: line, meter: meter, now: time.Now, bound: map[string]BoxHold{},
		over: map[string]string{}, changed: map[string]uint64{}, granted: map[*BoxAdmission]int64{}}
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
// calling waiting once where it has to wait. A budget with no line admits at
// once and holds nothing.
func (b *BoxBudget) Admit(ctx context.Context, weight int64, waiting func()) (*BoxAdmission, error) {
	if b == nil || b.line == 0 {
		return &BoxAdmission{}, nil
	}
	if weight <= 0 || weight > b.line {
		return nil, fmt.Errorf("%w: %d bytes of a line of %d", ErrBoxTooHeavy, weight, b.line)
	}
	began := b.now()
	b.mu.Lock()
	if len(b.queue) == 0 && b.fitsLocked(weight) {
		a := b.grantLocked(weight)
		b.mu.Unlock()
		b.waited(true, began)
		return a, nil
	}
	w := &boxWaiter{weight: weight, ready: make(chan *BoxAdmission, 1)}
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

// Holds reports the weight box holds; zero where it holds none.
func (b *BoxBudget) Holds(box string) int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bound[box].Weight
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
	b.bound[box] = BoxHold{Launch: launch, Weight: w}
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

// Weight is a's hold in bytes.
func (a *BoxAdmission) Weight() int64 {
	if a == nil {
		return 0
	}
	return a.weight
}

// JobOver gives back what box holds for launch, whose job is over or was ended
// by its node: its harness is gone or about to be, whatever the box is kept for.
// A box at work on a later launch keeps what it holds for that one.
func (b *BoxBudget) JobOver(box, launch string) {
	if b == nil || b.line == 0 || box == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	held, bound := b.bound[box]
	switch {
	case bound && held.Launch == launch:
		b.giveBackLocked(box, launch)
	case !bound && b.over[box] != launch:
		b.over[box] = launch
		b.movedLocked(box)
	}
}

// Release gives back the weight box holds, the box gone and its job with it.
func (b *BoxBudget) Release(box string) {
	if b == nil || b.line == 0 || box == "" {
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
// it corrected: a weight held for a job no row names (a release missed), or one
// missing for a job at work. No correction are a row saying the job it names is
// over, and what the node's first count finds at work from before it started.
// Metered here, logged by the caller. A box that moved since mark is the
// budget's word, not the listing's, which may predate the move; so is a job the
// budget knows is over, whatever its row says.
func (b *BoxBudget) Recount(mark uint64, held map[string]BoxHold) int64 {
	if b == nil || b.line == 0 {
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
		if now.Weight != 0 || held[box].Launch != was.Launch {
			corrected += abs(was.Weight - now.Weight)
		}
		if now.Weight == 0 {
			delete(b.bound, box)
		} else {
			b.bound[box] = now
		}
	}
	for box := range held {
		if _, bound := b.bound[box]; bound || b.changed[box] > mark {
			continue
		}
		if now := b.atWorkLocked(box, held); now.Weight != 0 {
			if !first {
				corrected += now.Weight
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
	if b == nil || b.line == 0 {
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

// Held is the bytes the budget holds now: every run's and every admission's.
func (b *BoxBudget) Held() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heldLocked()
}

// fitsLocked reports whether weight fits beside what is held.
func (b *BoxBudget) fitsLocked(weight int64) bool { return b.heldLocked()+weight <= b.line }

func (b *BoxBudget) heldLocked() int64 {
	var n int64
	for _, hold := range b.bound {
		n += hold.Weight
	}
	for _, w := range b.granted {
		n += w
	}
	return n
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

// movedLocked records that box was bound, or its job over, now.
func (b *BoxBudget) movedLocked(box string) {
	b.gen++
	b.changed[box] = b.gen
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
		if !b.fitsLocked(w.weight) {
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
