package engine

import (
	"cmp"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT WAITS FOR A MAIL SERVER'S LOOP, for the alarm `email_not_sent` and the gauge
// `crewlet.email.waiting`: each minute every lane says which emails it could take now and has
// not, and which ones it failed with. In a fleet that goes well there are none, or a few for a
// moment.
//
// HOW LONG ONE HAS WAITED IS COUNTED FROM WHEN IT WAS FIRST SEEN SO, and not from when it was
// due: an agent that goes on after a pause, a switch that is turned on again and a server that
// starts each find emails that nobody could have taken for days.
//
// WHAT FAILED HERE WAITS UNTIL IT GOES WELL. The claim of a step puts the next one off, so an
// email whose every step fails would never be late. "Later" from the other side is no failure.

// emailCounted is how many waiting emails are counted in a lane at most. Each is a row that is
// read once a minute, and past so many the number tells nobody more.
const emailCounted = 1000

// emailBacklog is what waits as it was measured last, by the lanes of this node's loop or for want
// of any. Empty where neither is this node's to say.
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

// emailWait is an email that waits: since when, and why the last step on it here came to nothing,
// nil where none did.
type emailWait struct {
	since  time.Time
	failed error
}

// emailEnded is a step that is over: on which email, since when, and what failed in it.
type emailEnded struct {
	id     uuid.UUID
	since  time.Time
	failed error
}

// measure is what waits in l, and what fails in it: what keeps it from looking, or how the last
// step on the email ended that waits longest of those that failed.
func (l *emailLaneAtWork) measure(ctx context.Context) (w emailWaits, failed error) {
	l.mu.Lock()
	ended, blind := l.ended, l.blind
	l.ended = nil
	l.mu.Unlock()
	if l.waits == nil {
		l.waits = map[uuid.UUID]emailWait{}
	}
	for _, s := range ended {
		was, waited := l.waits[s.id]
		switch {
		case s.failed == nil:
			delete(l.waits, s.id)
			continue
		case !waited:
			was.since = s.since
		}
		was.failed = s.failed
		l.waits[s.id] = was
	}

	inHand, _ := l.atWork()
	r, shut := l.ripeNow(ctx, inHand)
	// What waits only for one of the places for domains that never took an email waits for this
	// server too, and [emailLane.knows] would leave it out.
	r.States, r.Most, r.Known = l.states, emailCounted, false
	now := l.engine.now()
	// WHERE THE ROWS CAN'T BE READ WHAT WAITED STILL DOES, and the lane itself says what fails.
	if due, err := l.book.Due(ctx, r); err == nil {
		waits := make(map[uuid.UUID]emailWait, len(due))
		for _, m := range due {
			was, waited := l.waits[m.ID]
			if !waited {
				was.since = now
			}
			waits[m.ID] = was
		}
		for id, was := range l.waits {
			if _, isDue := waits[id]; !isDue && was.failed != nil && l.rests(ctx, id, now) {
				waits[id] = was
			}
		}
		l.waits = waits
	}

	w = emailWaits{lane: l.name, count: min(len(l.waits), emailCounted)}
	var first emailWait
	for _, wait := range l.waits {
		w.late = max(w.late, now.Sub(wait.since))
		if wait.failed != nil && (first.failed == nil || wait.since.Before(first.since)) {
			first = wait
		}
	}
	failed = cmp.Or(blind, first.failed)
	switch {
	case shut != nil:
		w.why = shut.Error()
	case failed != nil:
		w.why = "The last one that failed here ended so: " + failed.Error() + "."
	}
	return w, failed
}

// rests is whether an email that isn't due is still for this lane and has its next step ahead of
// it at now. One whose step was due by then is left out for another reason, as where its agent was
// paused, and waits for something else than this server.
func (l *emailLaneAtWork) rests(ctx context.Context, id uuid.UUID, now time.Time) bool {
	found, _, err := l.book.List(ctx, email.Filter{ID: id, States: l.states})
	return err != nil || len(found) > 0 && found[0].Due.After(now)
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

// emailIdleWorker is the worker that says which emails wait WHILE NO SERVER'S LOOP RUNS, by the lanes that
// would take them, and what keeps the loop from running. Nobody would hear of it otherwise: a door that is
// shut is about new emails, and these came before. It begins no step.
func (e *Engine) emailIdleWorker(lanes func(book allEmails) []emailLane) emailWorker {
	w := &emailIdle{engine: e, lanes: lanes}
	return emailWorker{name: "idle", need: emailNeedsOn, run: w.run, stop: func(context.Context) { w.hush() }}
}

// emailIdle is what waits for a loop that doesn't run. Its lanes stand for as long as that is this
// server's to say, since each keeps since when an email waits.
type emailIdle struct {
	engine *Engine
	lanes  func(book allEmails) []emailLane
	idle   []*emailLaneAtWork
}

// run measures what waits, unless that is said by a loop, this server's or another's, or not for this node
// to say.
func (w *emailIdle) run(ctx, _ context.Context) error {
	e := w.engine
	if !e.mailServer() || e.emailWorks() {
		return nil
	}
	own := e.mailStatus()
	others, err := e.mailPeers(ctx)
	switch {
	case err != nil: // Nothing is known that wasn't, so what was said stands.
		return fmt.Errorf("whether another server works on the company's emails can't be read: %w", err)
	case others.work, len(others.sayFor(own)) > 0:
		w.hush()
		return nil
	}
	if w.idle == nil {
		book, err := e.allEmails()
		if err != nil {
			return err
		}
		for _, lane := range w.lanes(book) {
			w.idle = append(w.idle, &emailLaneAtWork{emailLane: lane, engine: e, book: book})
		}
	}
	why := emailShutWhy(e.emailIdledBy(own))
	waits := make([]emailWaits, 0, len(w.idle))
	for _, l := range w.idle {
		is, _ := l.measure(ctx) // No step runs here, so none has failed.
		is.why = why
		waits = append(waits, is)
	}
	e.noteEmailWaits(waits)
	return nil
}

// hush takes back what this server said.
func (w *emailIdle) hush() {
	if w.idle != nil {
		w.idle = nil
		w.engine.noteEmailWaits(nil)
	}
}

// emailReading fills an alarm reading with what keeps the emails that this mail server is to work on.
func (e *Engine) emailReading(ctx context.Context, out *statelog.Reading) {
	var theirs []string
	if e.emailWorks() { // Any other node may not even know its company yet.
		out.EmailHeldBack, theirs = e.emailHeldBack(ctx)
	}
	b := &e.email.backlog
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, w := range b.lanes {
		if w.count > 0 && w.late >= out.EmailLateFor {
			out.EmailLateStep, out.EmailLateCount, out.EmailLateFor, out.EmailLateWhy = w.lane, w.count, w.late, w.why
		}
	}
	if len(theirs) > 0 && out.EmailLateStep == emailDeliveries {
		out.EmailLateWhy = "The mail server's name leads to " + words.And(theirs) + ", and not here, so what holds them up is there."
	}
}

// emailHeldBack is why nothing that agents write leaves this server while it works, as an operator is to hear it at
// once, "" for silence, and which other ones the mail server's name leads to instead.
//
// WHERE THE NAME LEADS TO ANOTHER LIVE SERVER THIS ONE HOLDS NOTHING UP: that one is to send them all, and says
// itself what keeps it from it. Where none is seen that it leads to, this one says it no sooner than that nobody
// takes email: each hears in its own minute that the name has moved, and one that starts anew is soon back.
func (e *Engine) emailHeldBack(ctx context.Context) (said string, theirs []string) {
	held, own := e.emailSendingHeld(), e.mailTested()
	switch {
	case held == nil, held.Answer != coord.MailNo:
		// ONLY A NO IS TOLD AT ONCE. A test that can't tell yet is how each start begins, and
		// where it lasts the emails that wait for it say so.
		return "", nil
	case emailAnswer(own.Tests, emailAddressTest).Answer != coord.MailNo:
		return held.Said, nil
	}
	since, theirs := e.emailNotTaken(ctx, own)
	if len(theirs) > 0 || since <= statelog.EmailNotTakenAlarm {
		return "", theirs
	}
	return held.Said, nil
}
