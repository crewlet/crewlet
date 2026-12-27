package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/queue"
)

// THE COMPANY'S HOLD, CARRIED OUT BY EVERY NODE (ADR-0205). Whatever runs the
// engine writes it on the operator limits record; every node watches that
// record and, while it holds the company, starts no new turn: each seat's
// inbox it holds is held under [inbox.HoldCompany] (taken as the seat is
// attached, and by the screening for a delivery that raced it), a recorded
// answer's resume waits ([waitHold]), a schedule's fire is recorded skipped,
// and a person's assistant question is refused. Running turns, their
// completions and their boxes end normally. Lifting the hold releases every
// inbox and readmits every waiting resume. Who has to agree on it: the whole
// company, through the record; the inbox holds are this node's alone.

// companyHoldSpec is the hold the company's hold takes on a seat's inbox, a
// stable key, and its release's log lines ([parkSpec]).
var companyHoldSpec = parkSpec{
	hold:        string(inbox.HoldCompany),
	released:    "seat_hold_released",
	notReleased: "seat_hold_not_released",
}

// errHoldUnread reports a question asked before the hold's first complete
// answer: the coordination store not heard yet, a condition a wait clears, as
// a person is told an unreachable store is (503 with its hint).
var errHoldUnread = fmt.Errorf("%w: this node has not yet read whether the company is on hold",
	coord.ErrUnavailable)

// companyHold is this node's watched copy of the company's hold, and the seat
// inboxes it holds because of it.
type companyHold struct {
	mu sync.Mutex
	// known is whether a complete answer has ever arrived; hold is that
	// answer, nil while the company is not held.
	known bool
	hold  *coord.OperatorHold
	// lifted is closed when the hold is lifted, nil while none is set, and
	// liftedAt when this node last saw it lifted.
	lifted   chan struct{}
	liftedAt time.Time

	// parks is every seat inbox this client holds under the hold, by the
	// seat's id; no alarm ends one, the lift does.
	parks seatParks[struct{}]

	cancel context.CancelFunc
	done   chan struct{}
}

// companyHeld reads this node's copy: the hold, nil where the company is not
// held, and whether the copy has ever been complete.
func (e *Engine) companyHeld() (*coord.OperatorHold, bool) {
	e.hold.mu.Lock()
	defer e.hold.mu.Unlock()
	return e.hold.hold, e.hold.known
}

// scheduleHeld is the scheduler's question ([schedule.Options.Held]): a held
// company's fire is recorded skipped_held. An error is a node that has not
// read the hold yet.
func (e *Engine) scheduleHeld() (bool, error) {
	hold, known := e.companyHeld()
	if !known {
		return false, errHoldUnread
	}
	return hold != nil, nil
}

// liftedAlready is the answer [Engine.holdLifted] gives a company not held.
var liftedAlready = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

// holdLifted is closed once the company is not held: at once where it is not
// held now, or this node has not read the hold.
func (e *Engine) holdLifted() <-chan struct{} {
	e.hold.mu.Lock()
	defer e.hold.mu.Unlock()
	if e.hold.lifted == nil {
		return liftedAlready
	}
	return e.hold.lifted
}

// holdLiftedAt is when this node last saw the hold lifted, zero for never.
func (e *Engine) holdLiftedAt() time.Time {
	e.hold.mu.Lock()
	defer e.hold.mu.Unlock()
	return e.hold.liftedAt
}

// holdReason is what a refusal on the hold says.
func holdReason(h *coord.OperatorHold) string {
	return fmt.Sprintf("the company is on hold (%s) since %s: whatever runs it stopped new work, "+
		"and running work finishes", h.Reason, rfc3339(h.Since))
}

// holdSeatForCompany holds one seat's inbox under the company's hold, for the
// attachment this node holds it under, and lifts it again where the hold was
// lifted meanwhile: the hold is recorded first and the copy read after, so
// either the lift sees the record or this read sees the lift.
func (e *Engine) holdSeatForCompany(ctx context.Context, seat uuid.UUID, handle string) error {
	if err := e.hold.parks.take(ctx, e, companyHoldSpec, seat, handle, struct{}{}, fleettime.Deadline{},
		""); err != nil {
		return err
	}
	if hold, _ := e.companyHeld(); hold == nil {
		e.hold.parks.release(ctx, e, companyHoldSpec, seat, "the company's hold was lifted while it was taken")
	}
	return nil
}

// holdCompanyInbox is the dispatcher's pause-and-park for a held company's
// seat: it takes the hold a delivery raced.
func (e *Engine) holdCompanyInbox(ctx context.Context, handle string) error {
	seat, err := e.seatID(handle)
	if err != nil {
		return err
	}
	return e.holdSeatForCompany(ctx, seat, handle)
}

// acquireCompanyHold holds a seat's inbox as it is taken where the company is
// held, so a held company's seat is attached already held. After its
// attachment is recorded ([Engine.acquireInbox]): a hold folded after that
// record holds it, and one folded before is seen here.
func (e *Engine) acquireCompanyHold(ctx context.Context, seat uuid.UUID) error {
	if hold, _ := e.companyHeld(); hold == nil {
		return nil
	}
	if err := e.holdSeatForCompany(ctx, seat, e.seatLabel(seat)); err != nil {
		return fmt.Errorf("hold the inbox of a seat of a company on hold before it is attached: %w", err)
	}
	return nil
}

// forgetCompanyHold drops a released seat's record of the hold, whose hold the
// detach dropped ([seatParks.forget]).
func (e *Engine) forgetCompanyHold(seat uuid.UUID) { e.hold.parks.forget(seat) }

// adoptCompanyHold folds the record's hold into this node's copy: a hold set
// holds every inbox this node attaches, a hold lifted releases each and
// readmits every resume waiting on it.
func (e *Engine) adoptCompanyHold(ctx context.Context, hold *coord.OperatorHold) {
	e.hold.mu.Lock()
	was, first := e.hold.hold, !e.hold.known
	e.hold.hold, e.hold.known = hold, true
	switch {
	case hold != nil && e.hold.lifted == nil:
		e.hold.lifted = make(chan struct{})
	case hold == nil && e.hold.lifted != nil:
		close(e.hold.lifted)
		e.hold.lifted, e.hold.liftedAt = nil, e.now()
	}
	e.hold.mu.Unlock()
	e.kickEmail()
	if first {
		// The resumes an unread copy refused wait on the pauses' wait.
		e.readmitResumes(waitPause)
	}
	if hold == nil {
		e.nudgeRouters() // the held mail about a running run's work ([Engine.mailHeld])
	}
	if hold == nil {
		if was != nil {
			log.InfoContext(ctx, "company_hold_lifted", "reason", string(was.Reason),
				"detail", "whatever runs this company lifted its hold; new work starts again")
		}
		for _, seat := range sortedSeats(maps.Keys(e.companyHoldParks())) {
			e.hold.parks.release(ctx, e, companyHoldSpec, seat, "the company's hold was lifted")
		}
		e.readmitResumes(waitHold)
		return
	}
	if was == nil || *was != *hold {
		log.WarnContext(ctx, "company_held", "reason", string(hold.Reason), "since", rfc3339(hold.Since),
			"detail", "whatever runs this company holds it: no new turn starts on this node, "+
				"running turns finish, and each seat's mail waits on its inbox")
	}
	e.inboxes.mu.Lock()
	attached := maps.Clone(e.inboxes.seats)
	e.inboxes.mu.Unlock()
	for _, seat := range sortedSeats(maps.Keys(attached)) {
		if attached[seat] == 0 {
			continue
		}
		err := e.holdSeatForCompany(ctx, seat, e.seatLabel(seat))
		if err != nil && !errors.Is(err, queue.ErrAttachmentGone) {
			// The screening is the backstop: it reads the same copy and
			// holds whatever reaches it.
			log.WarnContext(ctx, "seat_hold_not_taken", "seat", e.seatLabel(seat), "error", err)
		}
	}
}

// companyHoldParks is a snapshot of the seats this node holds under the hold.
func (e *Engine) companyHoldParks() map[uuid.UUID]struct{} {
	e.hold.parks.mu.Lock()
	defer e.hold.parks.mu.Unlock()
	out := make(map[uuid.UUID]struct{}, len(e.hold.parks.seats))
	for seat := range e.hold.parks.seats {
		out[seat] = struct{}{}
	}
	return out
}

// startCompanyHold opens the watch of the limits record in the background,
// detached from the caller's context as the pause watch is, and returns what
// closes once its first complete answer is in ([Engine.awaitCompanyHold]).
func (e *Engine) startCompanyHold(ctx context.Context) <-chan struct{} {
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	primed := make(chan struct{})
	e.hold.cancel = cancel
	e.hold.done = make(chan struct{})
	go func() {
		defer close(e.hold.done)
		var once sync.Once
		for attempt := 0; ; attempt++ {
			if e.watchHoldOnce(loopCtx, func() { once.Do(func() { close(primed) }) }) {
				attempt = 0
			}
			select {
			case <-loopCtx.Done():
				return
			case <-time.After(backoff.Doubling(attempt, seatPauseRewatchBase, seatPauseRewatchCeiling)):
			}
		}
	}()
	return primed
}

// awaitCompanyHold waits, until budget closes ([primeBudget]), for the hold's
// first complete answer: past it the watch keeps trying and the screening
// defers.
func (e *Engine) awaitCompanyHold(ctx context.Context, primed, budget <-chan struct{}) {
	select {
	case <-primed:
	case <-budget:
		log.WarnContext(ctx, "company_hold_unread", "budget_seconds", seatPausePrimeBudget.Seconds(),
			"detail", "whether the company is on hold could not be read in time; this node's "+
				"deliveries are deferred until it can, and the watch keeps trying")
	case <-ctx.Done():
	}
}

// stopCompanyHold ends the watch and waits for it, and disarms the parks.
func (e *Engine) stopCompanyHold() {
	e.hold.parks.stop()
	if e.hold.cancel == nil {
		return
	}
	e.hold.cancel()
	<-e.hold.done
}

// watchHoldOnce runs one watch to its end, reporting whether it delivered a
// complete answer. Ended, the copy keeps what it last read: a held company
// stays held until this node hears otherwise.
func (e *Engine) watchHoldOnce(ctx context.Context, primed func()) bool {
	updates, err := e.backends.Fleet.WatchOperatorLimits(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.WarnContext(ctx, "company_hold_watch_failed", "error", err,
				"detail", "this node keeps the hold it last read and watches again")
		}
		return false
	}
	current := false
	var held *coord.OperatorHold
	var withheld coord.Withholding
	for u := range updates {
		switch {
		case u.Current:
			current = true
		case u.Limits != nil:
			held, withheld = u.Limits.Hold, u.Limits.Withholding()
		case current:
			// THE RECORD REMOVED after the marker holds nothing, as a
			// re-watch that finds no record reads it.
			held, withheld = nil, coord.Withholding{}
		}
		if current {
			// The features first, so a node primed by this answer never
			// admits a use the record withholds (withheld.go).
			e.adoptWithholding(ctx, withheld)
			e.adoptCompanyHold(ctx, held)
			primed()
		}
	}
	if ctx.Err() == nil {
		log.WarnContext(ctx, "company_hold_watch_ended",
			"detail", "the watch stopped hearing the store; this node keeps the hold it last read")
	}
	return current
}
