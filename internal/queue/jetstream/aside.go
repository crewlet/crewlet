package jetstream

import (
	"cmp"
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/queue"
)

// An aside delivery ([queue.OutcomeAside]) is the message itself, kept by the
// attachment that fetched it: unacknowledged, its ack window restarted by an
// in-progress acknowledgement every third of it ([attachment.keepHeld]), its
// delivery count untouched. Readmit moves it to the attachment's readmitted
// list, which the next drain takes first. Nothing is copied or republished, so
// the broker's own state is the record: a node that dies holding it leaves it
// to the ack window, and a release or a stop hands it back at one delivery as
// fetched-and-undispatched mail is ([attachment.handBackAside]). Should a window
// lapse, the broker delivers the message again: to this attachment, where the
// newer delivery takes the older's place ([attachment.supersede],
// [attachment.newest]), or to a peer, which may then handle it beside this one.
// One still on its way as the message is acknowledged reaches a handler too.

// asideDelivery is one delivery an attachment holds aside, under the key a
// Readmit names it by.
type asideDelivery struct {
	delivery
	key string
}

// beginDispatch marks the start of one handler call: a Readmit from here on
// readmits what the call sets aside ([attachment.setAside]). An attachment
// dispatches one call at a time, so the keys readmitted before decide nothing.
func (a *attachment) beginDispatch() {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	a.readmits = nil
}

// asideRoom is how many more deliveries a holds aside before it takes no new mail
// ([queue.AsideRoom]).
func (a *attachment) asideRoom() int {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	return queue.MaxAside - len(a.aside)
}

// asideFull reports whether a holds more aside than it takes new mail beside
// ([queue.MaxAside]), what it keeps for a next drain counted too, and inHand, as many
// as a drain under way holds of that.
func (a *attachment) asideFull(inHand int) bool {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	return len(a.aside)+len(a.readmitted)+inHand > queue.MaxAside
}

// stopsFull is full, [attachment.asideFull] as a's loop is about to read, said on the log
// as it changes. A loop it stops settles what reading would have: it sends the returns it
// owes, and keeps what a late answer brought for its next drain, in hand as the list
// filled, which would else lie here until its ack window lapsed.
func (a *attachment) stopsFull(full bool) bool {
	a.asideMu.Lock()
	changed := a.saidFull != full
	a.saidFull = full
	keys := make([]string, len(a.aside))
	for i, d := range a.aside {
		keys[i] = d.key
	}
	a.asideMu.Unlock()
	switch {
	case !changed:
	case full:
		queue.LogAsideFull(a.log, a.key.topic, a.key.group, keys)
	default:
		queue.LogAsideRoom(a.log, a.key.topic, a.key.group, len(keys))
	}
	if full {
		a.sendSpaced()
		if late := a.lateMail(); len(late) > 0 {
			a.keepForNextDrain(late)
			a.opened.raise()
		}
	}
	return full
}

// keptOf is how many of items their attachment had kept for the drain that holds them.
func keptOf(items []delivery) int {
	n := 0
	for _, d := range items {
		if d.readmitted {
			n++
		}
	}
	return n
}

// asideNoKey is why an aside is handed back rather than kept, as its line says should
// the hand-back spend the delivery's budget.
const asideNoKey = "set aside under no key"

// supersede forgets the delivery a holds, aside, readmitted or behind a deferral,
// or owes a spaced return of, of the message d delivers again: its ack window
// lapsed, on a node that stalled or lost its broker for as long. THE NEWER ONE
// STANDS FOR THE MESSAGE: it carries the count the broker has spent, and what
// answers it settles the message, by its sequence. Kept beside it, the older
// would take a second of [queue.MaxAside]'s places and reach a handler too, and
// its return would reschedule the newer under its handler. LOCKED IN THIS ORDER,
// aside, then what is owed, then a mailbox, wherever two are held.
//
// It answers the wait this attachment had handed the message back on, zero for none.
func (a *attachment) supersede(d delivery) (wait sharedWait) {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	a.aside = slices.DeleteFunc(a.aside, func(held asideDelivery) bool { return d.sameMessage(held.delivery) })
	a.readmitted = slices.DeleteFunc(a.readmitted, d.sameMessage)
	a.behind = slices.DeleteFunc(a.behind, d.sameMessage)
	a.spacedMu.Lock()
	defer a.spacedMu.Unlock()
	a.spaced = slices.DeleteFunc(a.spaced, func(r spacedReturn) bool { return d.sameMessage(delivery{seq: r.seq}) })
	a.returned = slices.DeleteFunc(a.returned, func(r returnedMail) bool {
		again := d.sameMessage(delivery{seq: r.seq})
		if again {
			wait = r.wait
			r.msg.CameAgain()
			a.cameLate(r, d.msg)
		}
		return again
	})
	return wait
}

// setAside keeps items aside under key ([queue.OutcomeAside]), past
// [queue.MaxAside] too, which stops what a takes new ([attachment.asideFull]). A
// Readmit of key since their handler began readmits them at once; a partition naming
// no key is handed back. Called inside the handler's in-flight span, as every outcome
// is applied.
func (a *attachment) setAside(ctx context.Context, items []delivery, key string) {
	if key == "" {
		a.nakAll(ctx, items, asideNoKey)
		return
	}
	a.asideMu.Lock()
	var back []delivery
	for _, d := range items {
		if a.readmits.Back(key, d.ev.ID) {
			back = append(back, d)
			continue
		}
		a.aside = append(a.aside, asideDelivery{delivery: d, key: key})
	}
	if len(back) > 0 {
		a.readmitted = bySeq(a.readmitted, back)
	}
	a.asideMu.Unlock()
}

// bySeq is held with more added, every one marked readmitted, in the order the
// stream holds them: the order a drain takes them in.
func bySeq(held, more []delivery) []delivery {
	out := slices.Clone(held)
	for _, d := range more {
		d.readmitted = true
		out = append(out, d)
	}
	slices.SortStableFunc(out, func(x, y delivery) int { return cmp.Compare(x.seq, y.seq) })
	return out
}

// readmit moves every delivery a holds aside under key, but except, to its
// readmitted list and remembers both for the dispatch running, answering how many
// moved.
func (a *attachment) readmit(key string, except []uuid.UUID) int {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	a.readmits = a.readmits.With(key, except)
	var back []delivery
	kept := a.aside[:0]
	for _, d := range a.aside {
		if d.key == key && !slices.Contains(except, d.ev.ID) {
			back = append(back, d.delivery)
			continue
		}
		kept = append(kept, d)
	}
	a.aside = kept
	if len(back) > 0 {
		a.readmitted = bySeq(a.readmitted, back)
		a.opened.raise() // For a loop that waits with its list full.
	}
	return len(back)
}

// Readmit hands back every delivery this client's attachments of the pair
// hold aside under key, but except, at the head of each one's next drain
// ([queue.EventQueue.Readmit]). The loop takes them at its next cycle, at most
// one poll away ([Queue.fetchWait]), as the lane's mail is, and at once where it
// waits for them alone ([attachment.asideFull]).
func (q *Queue) Readmit(_ context.Context, topic, group, key string, except ...uuid.UUID) (int, error) {
	if q.isClosed() {
		return 0, ErrClosed
	}
	n := 0
	for _, a := range q.lookup(topic, group) {
		n += a.readmit(key, except)
	}
	return n, nil
}

// TakesNew reports whether an attachment of the pair takes new mail beside what it holds
// aside ([queue.EventQueue.TakesNew]).
func (q *Queue) TakesNew(_ context.Context, topic, group string) (bool, error) {
	if q.isClosed() {
		return false, ErrClosed
	}
	attached := q.lookup(topic, group)
	if len(attached) == 0 {
		return false, queue.NotAttached(topic, group)
	}
	return slices.ContainsFunc(attached, func(a *attachment) bool { return !a.asideFull(0) }), nil
}

// keeps is every delivery a keeps for a later drain, oldest first.
func (a *attachment) keeps() []delivery {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	return slices.Clone(a.readmitted)
}

// takeReadmitted offers take the readmitted deliveries that match, nil for every one,
// oldest first, until it refuses one: that and what is behind it stay.
func (a *attachment) takeReadmitted(match, take func(delivery) bool) {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	refused := false
	a.readmitted = slices.DeleteFunc(slices.Clone(a.readmitted), func(d delivery) bool {
		if refused || match != nil && !match(d) {
			return false
		}
		refused = !take(d)
		return !refused
	})
}

// readmittedOne hands the oldest readmitted delivery's message, if any, to
// take on the calling goroutine, as a fetch hands what it takes.
func (a *attachment) readmittedOne(take func(mail)) {
	var one []delivery
	a.takeReadmitted(nil, func(d delivery) bool {
		if len(one) > 0 {
			return false
		}
		one = append(one, d)
		return true
	})
	for _, d := range one {
		take(d.msg)
	}
}

// setBack is what a cycle took and will not dispatch, met by a hold, a pause or a
// quiesce. WHAT WAS IN HAND AS A HOLD LANDED WAITS HERE for it to lift, unspent, as
// readmitted deliveries always do: a hold is no failure of the message's to spend
// a delivery on. What came in under the hold, over a pull left open, goes back as
// the rest does, for reason ([attachment.handBackUndispatched]), since a hold gates
// this client and no peer; but not on its last delivery, where that would
// dead-letter it.
func (a *attachment) setBack(ctx context.Context, items []delivery, reason string) {
	var fetched, readmitted []delivery
	for _, d := range items {
		at := a.attemptOf(d)
		if d.readmitted || reason == blockedByHold && (!d.gateShut || at.Nth >= at.Budget) {
			readmitted = append(readmitted, d)
			continue
		}
		fetched = append(fetched, d)
	}
	a.keepForNextDrain(readmitted)
	if len(fetched) > 0 {
		a.handBackUndispatched(ctx, fetched, reason)
	}
}

// keepForNextDrain readmits items: the next drain takes them first, before it reads
// the lane or the topic, their deliveries unspent, kept in progress meanwhile
// ([attachment.keepHeld]).
func (a *attachment) keepForNextDrain(items []delivery) {
	if len(items) == 0 {
		return
	}
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	a.readmitted = bySeq(a.readmitted, items)
}

// keepPastFailedRead is what a drain a read the broker did not answer ended does
// with what it held: renewed at once, having waited out that read
// ([Queue.unansweredRead]), and kept for the next drain. Never a Nak, which
// spends a delivery of each, so a slow stretch would dead-letter healthy mail.
func (a *attachment) keepPastFailedRead(items []delivery) {
	failed := 0
	var last error
	for _, d := range items {
		if err := d.msg.InProgress(); err != nil {
			failed, last = failed+1, err
		}
	}
	if failed > 0 {
		a.log.Warn("aside_progress_failed", "deliveries", failed, "error", last.Error(),
			"detail", "a held delivery whose ack window lapses is redelivered, at one delivery")
	}
	a.keepForNextDrain(items)
}

// handBackAside hands back everything a holds aside, readmitted or behind a
// deferral (behind.go) once its
// consume loop has ended, a release or a stop: at one delivery each, as
// fetched-and-undispatched mail is, so the successor has it now rather than
// after the ack window.
func (a *attachment) handBackAside(ctx context.Context) {
	a.asideMu.Lock()
	held := a.readmitted
	for _, d := range a.aside {
		held = append(held, d.delivery)
	}
	held = append(held, a.behind...)
	a.aside, a.readmitted, a.readmits, a.behind, a.heads = nil, nil, nil, nil, nil
	a.asideMu.Unlock()
	if len(held) > 0 {
		a.handBackUndispatched(ctx, held, a.blockedBy())
	}
}

// heldMsgs is every message a holds aside, readmitted or behind a deferral,
// or that a late answer left in its mailboxes for the next cycle.
func (a *attachment) heldMsgs() []mail {
	a.asideMu.Lock()
	out := make([]mail, 0, len(a.aside)+len(a.readmitted)+len(a.behind))
	for _, d := range a.aside {
		out = append(out, d.msg)
	}
	for _, d := range a.readmitted {
		out = append(out, d.msg)
	}
	for _, d := range a.behind {
		out = append(out, d.msg)
	}
	a.asideMu.Unlock()
	for _, box := range a.mailboxes() {
		out = append(out, box.held()...)
	}
	return out
}

// asideHeld is what this client holds of a pair's mail aside, for a backlog
// read ([Queue.Backlog]): the ids, which the read never returns, and per
// mailbox how many of the consumer's unacknowledged messages they are, -1 when
// the client holds others in hand (a drain collecting, a handler running, a
// readmitted delivery, one held behind a deferral or a late answer waiting for
// one), which a read from the floor still returns: a reader settling on an
// empty mailbox waits for those.
type asideHeld struct {
	ids              map[uuid.UUID]struct{}
	lane, background int
}

// heldOf is [asideHeld] for the pair key, over this client's attachments.
func (q *Queue) heldOf(key attachKey) asideHeld {
	held := asideHeld{ids: map[uuid.UUID]struct{}{}}
	for _, a := range q.lookup(key.topic, key.group) {
		var lane, background int
		a.asideMu.Lock()
		if a.windowed.Load() > 0 || len(a.readmitted) > 0 || len(a.behind) > 0 || a.running.priority.Load() > 0 ||
			a.running.background.Load() > 0 || a.holdsLate() {
			held.lane, held.background = -1, -1
		}
		count := func(d delivery) {
			if a.lane != nil && queue.Prioritized(d.ev) {
				lane++
			} else {
				background++
			}
		}
		for _, d := range a.aside {
			held.ids[d.ev.ID] = struct{}{}
			count(d.delivery)
		}
		a.asideMu.Unlock()
		if held.lane >= 0 {
			held.lane += lane
			held.background += background
		}
	}
	return held
}
