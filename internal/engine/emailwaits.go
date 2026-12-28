package engine

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// WHAT WAITS FOR A MAIL SERVER'S LOOP, for the alarm `email_not_sent` and the gauge
// `crewlet.email.waiting`: each minute every lane says which emails it could take now and has
// not. In a fleet that goes well there are none, or a few for a moment.
//
// HOW LONG ONE HAS WAITED IS COUNTED FROM WHEN IT WAS FIRST SEEN SO, and not from when it was
// due. An agent that goes on after a pause, a switch that is turned on again and a server that
// starts each find emails that have been due for days, and nobody could have taken them.

// emailCounted is how many waiting emails are counted in a lane at most. Each is a row that is
// read once a minute, and past so many the number tells nobody more.
const emailCounted = 1000

// emailBacklog is what the lanes of this node's loop said last. Empty while it has none at work.
type emailBacklog struct {
	mu    sync.Mutex
	lanes []emailWaits
}

// emailWaits is what waits in one lane.
type emailWaits struct {
	lane  string
	count int // of emails, [emailCounted] at most
	// late is for how long the first of them has, and why what keeps this server from it, in
	// words for people, "" where it knows nothing.
	late time.Duration
	why  string
}

// measure is what waits in l. failed is what went wrong in it within the last minute, nil for
// nothing.
func (l *emailLaneAtWork) measure(ctx context.Context, failed error) emailWaits {
	w, now := emailWaits{lane: l.name}, l.engine.now()
	inHand, _ := l.atWork()
	r, shut := l.ripeNow(ctx, inHand)
	switch {
	case shut != nil:
		w.why = shut.Error()
	case failed != nil:
		w.why = "The last one that failed here ended so: " + failed.Error() + "."
	}
	r.States, r.Most = l.states, emailCounted
	// WHERE THE ROWS CAN'T BE READ WHAT WAITED STILL DOES, and the lane itself says what fails.
	if due, err := l.book.Due(ctx, r); err == nil {
		waits := make(map[uuid.UUID]time.Time, len(due))
		for _, m := range due {
			if waits[m.ID] = now; !l.waits[m.ID].IsZero() {
				waits[m.ID] = l.waits[m.ID]
			}
		}
		l.waits = waits
	}
	w.count = len(l.waits)
	for _, since := range l.waits {
		w.late = max(w.late, now.Sub(since))
	}
	return w
}

// noteEmailWaits keeps lanes as what waits now, nothing for a loop that stopped.
func (e *Engine) noteEmailWaits(lanes []emailWaits) {
	b := &e.email.backlog
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, was := range b.lanes {
		e.metrics.Unset(metrics.EmailWaiting, metrics.Attrs{"step": was.lane})
	}
	b.lanes = lanes
	for _, is := range lanes {
		e.metrics.Set(metrics.EmailWaiting, float64(is.count), metrics.Attrs{"step": is.lane})
	}
}

// emailReading fills an alarm reading with what keeps this mail server's emails.
func (e *Engine) emailReading(out *statelog.Reading) {
	if e.emailDoorOpen() {
		// ONLY A NO IS TOLD AT ONCE. A test that can't tell yet is how each start begins, and
		// where it lasts the emails that wait for it say so.
		if held := e.emailSendingHeld(); held != nil && held.Answer == coord.MailNo {
			out.EmailHeldBack = held.Said
		}
	}
	b := &e.email.backlog
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, w := range b.lanes {
		if w.count > 0 && w.late >= out.EmailLateFor {
			out.EmailLateStep, out.EmailLateCount, out.EmailLateFor, out.EmailLateWhy = w.lane, w.count, w.late, w.why
		}
	}
}
