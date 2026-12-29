package engine

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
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
// starts each find emails that nobody could have taken for days. That is remembered for as long as
// it is this server's to say ([emailBacklog]), over each stop of the loop.
//
// WHAT FAILED HERE WAITS UNTIL IT GOES WELL. The claim of a step puts the next one off, so an
// email whose every step fails would never be late. "Later" from the other side is no failure.

// emailCounted is how many waiting emails are counted in a lane at most. Each is a row that is
// read once a minute, and past so many the number tells nobody more.
const emailCounted = 1000

// emailBacklog is what waits for this server, whether its loop runs or not. A lane that isn't this node's to say
// is not in it: none is without email, or on a server that works on none beside one that does, and what is to be
// sent can be another one's ([Engine.emailToSay]).
//
// ONE MEMORY FOR THE LOOP AND THE IDLE WORKER, whichever of them is at work: a test that says no for a while
// ends no waiting, and an email that was handled in between begins anew when it waits again.
type emailBacklog struct {
	mu sync.Mutex
	// lanes is what waited as it was measured last.
	lanes []emailWaits
	// waiting is each email that waits, by the lane that is to take it. An entry is replaced and never changed.
	waiting map[string]map[uuid.UUID]*emailWait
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

// emailWait is an email that waits: since when, whether the last step on it here came to nothing, and what
// failed in one, nil where each that did was only told to end.
type emailWait struct {
	since  time.Time
	undone bool
	failed error
}

// waiting has do read or change what waits in l, under the lock.
func (l *emailLaneAtWork) waiting(do func(all map[uuid.UUID]*emailWait)) {
	b := &l.engine.email.backlog
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.waiting == nil {
		b.waiting = map[string]map[uuid.UUID]*emailWait{}
	}
	if b.waiting[l.name] == nil {
		b.waiting[l.name] = map[uuid.UUID]*emailWait{}
	}
	do(b.waiting[l.name])
}

// measure is what waits in l, and what fails in it: what keeps it from looking, or how the last
// step on the email ended that waits longest of those that failed.
func (l *emailLaneAtWork) measure(ctx context.Context) (w emailWaits, failed error) {
	l.mu.Lock()
	blind := l.blind
	l.mu.Unlock()
	var waiting map[uuid.UUID]*emailWait
	l.waiting(func(all map[uuid.UUID]*emailWait) { waiting = maps.Clone(all) })
	inHand, _ := l.atWork()
	r, shut := l.ripeNow(ctx, inHand)
	// What waits only for one of the places for domains that never took an email waits for this
	// server too, and [emailLane.knows] would leave it out.
	r.States, r.Most, r.Known = l.states, emailCounted, false
	now := l.engine.now()
	// WHERE THE ROWS CAN'T BE READ WHAT WAITED STILL DOES, and the lane itself says what fails.
	if due, err := l.book.Due(ctx, r); err == nil {
		does := make(map[uuid.UUID]bool, len(due))
		for _, m := range due {
			does[m.ID] = true
		}
		for id, was := range waiting {
			does[id] = does[id] || was.undone && l.stillWaits(ctx, id, inHand, now)
		}
		l.waiting(func(all map[uuid.UUID]*emailWait) {
			for id, still := range does {
				switch was := all[id]; {
				case still && was == nil:
					all[id] = &emailWait{since: now}
				case !still && was == waiting[id]: // Another one is newer than the rows: a step came to nothing.
					delete(all, id)
				}
			}
			waiting = maps.Clone(all)
		})
	}

	w = emailWaits{lane: l.name, count: min(len(waiting), emailCounted)}
	var first emailWait
	for _, wait := range waiting {
		w.late = max(w.late, now.Sub(wait.since))
		if wait.failed != nil && (first.failed == nil || wait.since.Before(first.since)) {
			first = *wait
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

// stillWaits is whether an email that isn't due, and whose last step here came to nothing, still waits for this
// lane at now, inHand being under way: that step, or a claim, has put the next one off. WHERE ANOTHER SERVER HAS
// TAKEN ONE SINCE it waits for nothing here ([emailLane.rests]). One whose step was due by then is left out for
// another reason, as where its agent was paused, and waits for something else than this server.
func (l *emailLaneAtWork) stillWaits(ctx context.Context, id uuid.UUID, inHand []emailBegun, now time.Time) bool {
	if slices.ContainsFunc(inHand, func(b emailBegun) bool { return b.ID == id }) {
		return true
	}
	if l.rests == nil {
		return false
	}
	found, _, err := l.book.List(ctx, email.Filter{ID: id, States: l.states})
	return err != nil || len(found) > 0 && found[0].Due.After(now) && l.rests(found[0])
}

// noteEmailWaits keeps lanes as what waits now. ANY OTHER LANE IS NOT THIS SERVER'S TO SAY, so since when each
// email has waited in it is forgotten.
func (e *Engine) noteEmailWaits(lanes []emailWaits) {
	b := &e.email.backlog
	b.mu.Lock()
	defer b.mu.Unlock()
	maps.DeleteFunc(b.waiting, func(lane string, _ map[uuid.UUID]*emailWait) bool {
		return !slices.ContainsFunc(lanes, func(is emailWaits) bool { return is.lane == lane })
	})
	for _, was := range b.lanes {
		e.metrics.Unset(metrics.EmailWaiting, metrics.Attrs{"step": was.lane})
	}
	b.lanes = lanes
	for _, is := range lanes {
		e.metrics.Set(metrics.EmailWaiting, float64(is.count), metrics.Attrs{"step": is.lane})
	}
}

// emailToSay is those of waits, as this server's loop has found them, that are its own to say. WHERE THE MAIL
// SERVER'S NAME LEADS TO ANOTHER ONE THAT WORKS ON EMAILS that one is to send them all, and knows which only wait
// behind another one or for a slow receiver. Where it works on none, or hears itself that the name leads elsewhere,
// nobody else says that they wait, so this one does, and where to look.
func (e *Engine) emailToSay(ctx context.Context, waits []emailWaits) []emailWaits {
	toSend := slices.IndexFunc(waits, func(w emailWaits) bool { return w.lane == emailDeliveries })
	if toSend < 0 || emailAnswer(e.mailTested().Tests, emailAddressTest).Answer != coord.MailNo {
		return waits
	}
	switch _, others := e.emailNotTaken(ctx); {
	case others.split:
		waits[toSend].why = others.hearOtherwise()
	case others.meantWorks:
		return slices.Delete(waits, toSend, toSend+1)
	case len(others.meant) > 0:
		waits[toSend].why = "The mail server's name leads to " + words.And(others.meant) + ", and not here, so what holds them up is there."
	}
	return waits
}

// emailIdleWorker is the worker that says which emails wait WHILE NO SERVER'S LOOP RUNS, by the lanes that
// would take them, and what keeps the loop from running. Nobody would hear of it otherwise: a door that is
// shut is about new emails, and these came before. It begins no step.
func (e *Engine) emailIdleWorker(lanes func(book allEmails) []emailLane) emailWorker {
	return emailWorker{name: "idle", need: emailNeedsOn,
		run:  func(ctx, _ context.Context) error { return e.emailIdles(ctx, lanes) },
		stop: func(context.Context) { e.noteEmailWaits(nil) }}
}

// emailIdles measures what waits, unless that is said by a loop, this server's or another's, or not for this
// node to say.
func (e *Engine) emailIdles(ctx context.Context, lanes func(book allEmails) []emailLane) error {
	if !e.mailServer() || e.emailWorks() {
		return nil
	}
	own := e.mailStatus()
	others, err := e.mailPeers(ctx)
	switch {
	case err != nil: // Nothing is known that wasn't, so what was said stands.
		return fmt.Errorf("whether another server works on the company's emails can't be read: %w", err)
	case others.work, others.sayFor(own) && !others.split: // Of two that hear different things each would leave it to the other.
		e.noteEmailWaits(nil)
		return nil
	}
	book, err := e.allEmails()
	if err != nil {
		return err
	}
	why, waits := emailShutWhy(e.emailIdledBy(own)), []emailWaits{}
	if others.sayFor(own) {
		why = others.hearOtherwise()
	}
	for _, lane := range lanes(book) {
		l := &emailLaneAtWork{emailLane: lane, engine: e, book: book}
		is, _ := l.measure(ctx) // What failed before the loop stopped is no longer what they wait for.
		is.why = why
		waits = append(waits, is)
	}
	e.noteEmailWaits(waits)
	return nil
}

// emailReading fills an alarm reading with what keeps the emails that this mail server is to work on.
func (e *Engine) emailReading(ctx context.Context, out *statelog.Reading) {
	if e.emailWorks() { // Any other node may not even know its company yet.
		out.EmailHeldBack = e.emailHeldBack(ctx)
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

// emailHeldBack is why nothing that agents write leaves this server while it works, as an operator is to hear it at
// once, "" for silence.
//
// WHERE THE NAME LEADS TO ANOTHER LIVE SERVER THIS ONE HOLDS NOTHING UP: that one is to send them all, and says
// itself what keeps it from it. Where none is seen that it leads to, or nobody can tell whether it leads here, this
// one says it no sooner than that nobody takes email: one that starts anew is soon back, and so is a DNS server
// that lost a question.
func (e *Engine) emailHeldBack(ctx context.Context) string {
	held, own := e.emailSendingHeld(), e.mailTested()
	switch {
	case held == nil, held.Answer != coord.MailNo:
		// ONLY A NO IS TOLD AT ONCE. A test that can't tell yet is how each start begins, and
		// where it lasts the emails that wait for it say so.
		return ""
	case TakesEmail(own), emailAnswer(own.Tests, emailAddressTest).Answer == coord.MailYes:
		return held.Said
	}
	if since, others := e.emailNotTaken(ctx); len(others.meant) > 0 || since <= statelog.EmailNotTakenAlarm {
		return ""
	}
	return held.Said
}
