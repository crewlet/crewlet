package engine

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/meet"
)

// A HOLD ON A SEAT'S INBOX TAKES THE SEAT OUT OF ITS OPEN MEETS. A meet's
// message reaches a seat on its inbox, and a held inbox decides nothing until
// the hold lifts, days later for a pause: a message sent in the race with the
// hold would then run as though the meet had waited. So each hold that keeps
// the seat from working marks it left in every meet it is joined in, with the
// hold's reason, and a wake that slipped in is stale at the lift. The cap's
// hold is not one: the router decides a held seat's meet wakes (meetroute.go).

// meetHoldReasons is each kind of inbox hold as the reason its seat leaves its
// meets, "" for the cap's, which leaves none. A kind not here leaves none
// either, and TestEveryInboxHoldNamesWhatItDoesToTheSeatsMeets refuses one.
var meetHoldReasons = map[string]meet.Reason{
	seatPauseHold:             meet.ReasonPaused,
	string(inbox.HoldCompany): meet.ReasonCompanyHeld,
	pauseReasonNoTurnEngine:   meet.ReasonNoTurnEngine,
	pauseReasonBudget:         meet.ReasonOutOfBudget,
	pauseReasonProvider:       meet.ReasonModelsAtLimit,
	string(inbox.HoldSandbox): "",
}

// meetHoldRetry is how soon a seat whose meets could not be read is tried
// again: the router's re-read while a run is in a meet, the bound a wake in
// the race already waits.
const meetHoldRetry = 10 * time.Second

// meetHolds hands a hold taken on a seat to the worker that leaves its meets.
// Holds are taken under locks every seat shares (the pauses' fold, a park's
// record), which no read of the meet store may be made under, so the take
// only notes the seat here.
type meetHolds struct {
	mu      sync.Mutex
	pending map[uuid.UUID]meet.Reason
	wake    chan struct{}
	stop    context.CancelFunc
	done    chan struct{}
}

// meetHoldLanded notes that hold now holds seat's inbox, for the worker.
func (e *Engine) meetHoldLanded(seat uuid.UUID, hold string) {
	why := meetHoldReasons[hold]
	if why == "" || e.meetHolds == nil {
		return
	}
	h := e.meetHolds
	h.mu.Lock()
	h.pending[seat] = why
	h.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// startMeetHolds starts the worker, which runs until [Engine.stopMeetHolds].
func (e *Engine) startMeetHolds(ctx context.Context) {
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	h := &meetHolds{pending: map[uuid.UUID]meet.Reason{}, wake: make(chan struct{}, 1), stop: stop,
		done: make(chan struct{})}
	e.meetHolds = h
	go func() {
		defer close(h.done)
		retry := time.NewTimer(meetHoldRetry)
		defer retry.Stop()
		for {
			select {
			case <-life.Done():
				return
			case <-h.wake:
			case <-retry.C:
			}
			if e.leaveHeldMeets(life) {
				retry.Reset(meetHoldRetry)
			}
		}
	}()
}

// stopMeetHolds ends the worker and waits for it.
func (e *Engine) stopMeetHolds() {
	if e.meetHolds == nil {
		return
	}
	e.meetHolds.stop()
	<-e.meetHolds.done
}

// leaveHeldMeets takes every seat noted and marks each of its participants,
// its own and its runs', left in each meet it is joined in, reporting whether
// one is noted again for a read that failed.
func (e *Engine) leaveHeldMeets(ctx context.Context) bool {
	h := e.meetHolds
	h.mu.Lock()
	pending := h.pending
	h.pending = map[uuid.UUID]meet.Reason{}
	h.mu.Unlock()
	again := false
	for seat, why := range pending {
		handle, ok := e.seatHandle(seat.String())
		if !ok {
			continue
		}
		meets, err := e.meets.OpenFor(ctx, handle)
		if err != nil {
			log.WarnContext(ctx, "meet_hold_unread", "seat", handle, "reason", string(why), "error", err.Error(),
				"detail", "the seat's open meets could not be read; read again shortly")
			h.mu.Lock()
			if _, noted := h.pending[seat]; !noted {
				h.pending[seat] = why
			}
			h.mu.Unlock()
			again = true
			continue
		}
		for _, m := range meets {
			for _, p := range m.Participants {
				if p.Seat == handle && p.State == meet.StateJoined {
					e.leaveMeet(ctx, m.ID, p.Key(), why)
				}
			}
		}
	}
	return again
}
