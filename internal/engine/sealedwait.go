package engine

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/textcut"
)

// A MESSAGE WAITS FOR ITS CONVERSATION'S SEALED BOX ([sandbox.ErrSealedWaits]): where a
// turn could not restore the box for nothing the box is at fault for, its message waits
// aside on the seat's inbox, spending no delivery, and is handed back for another try once
// the box can be reached again ([Engine.sealedAway]), asked after a wait that
// doubles. A failure's own backoff would spend its 25 deliveries within some ten
// minutes of an outage and retire it to a dead letter nobody replays. NOT A PARK, which holds
// the seat's whole inbox: its other conversations need nothing of this box. The sealed box's
// age ends the waiting, since a launch past it starts in a new box.

// sealedWaitFirst and sealedWaitMost bound the wait between two looks at one conversation's
// box, or two tries of a launch, for what only one meets.
// THIRTY SECONDS is the longest a failed message's own backoff waits, so a short outage
// costs no more than it did. FIVE MINUTES is the most a message waits once the outage is
// over; a look during one costs a read that is refused, so a longer wait spares little.
const (
	sealedWaitFirst = 30 * time.Second
	sealedWaitMost  = 5 * time.Minute

	// sealedWhyMost bounds what a try failed for as the alarm says it: an error's chain
	// names its cause within a few hundred bytes, and what a vendor answered may follow.
	sealedWhyMost = 600
)

// asideSealedLine is why such a message waits, as its writer is told it, and the way out:
// the wait may last as long as an outage, and only this conversation needs the box.
const asideSealedLine = "cannot get back to its last work here yet; this runs as soon as it can, and a new " +
	"conversation does not wait"

// sealedWaits is every conversation of this node's seats whose messages wait so.
type sealedWaits struct {
	mu      sync.Mutex
	waits   map[sealedWaitKey]*sealedWait
	stopped bool

	// after is the alarm, injectable for tests; nil is time.AfterFunc.
	after func(d time.Duration, f func()) alarm
}

type sealedWaitKey struct{ handle, conversation string }

// sealedWait is one conversation's: the box its messages wait for, as the launch that could
// not have it would ask for it, and when the turn that left it ended; since when they wait,
// and what the last try or look failed for; how long they wait now, what ends that, whether
// it has, and which messages were told that they wait.
type sealedWait struct {
	box   keptAsk
	ended time.Time
	since time.Time
	why   string
	wait  time.Duration
	alarm alarm
	over  bool
	wakes map[string]bool
}

// waitForSealed is [Dispatcher.SealedWaits]: what evs of handle's conversation, whose turn
// could not restore its box yet, wait aside under, twice as long as they did last. Empty
// where the engine is stopping: they go back as failed.
func (e *Engine) waitForSealed(handle, conversation string, evs []*events.Event, why error) besideAnswer {
	w := &e.sealedWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || e.sandbox.Load() == nil {
		return besideAnswer{}
	}
	key := sealedWaitKey{handle, conversation}
	next := &sealedWait{box: keptAsk{asker: boxAsker{handle: handle, conversation: conversation}},
		since: time.Now(), why: textcut.Within(why.Error(), sealedWhyMost),
		wait: sealedWaitFirst, wakes: map[string]bool{}}
	if box, ok := errors.AsType[*sandbox.SealedWaitError](why); ok {
		next.box.keptOn, next.box.baseTurn, next.box.asker.turn = box.KeptOn, box.Turn, box.By
		next.ended = box.Ended
	}
	if held := w.waits[key]; held != nil {
		held.alarm.Stop()
		next.since, next.wait, next.wakes = held.since, sealedWaitNext(held.wait, why), held.wakes
		next.ended = cmp.Or(next.ended, held.ended)
	}
	next.ended = cmp.Or(next.ended, next.since) // NOT KNOWN IS NOT FOR EVER
	e.armSealedLocked(key, next)
	return next.behind(conversation, evs)
}

// sealedWaitNext is the wait after one of last that ended in why: twice as long, and no longer
// than until a silent node that keeps the box is given up.
func sealedWaitNext(last time.Duration, why error) time.Duration {
	next := min(2*last, sealedWaitMost)
	if keeper, silent := errors.AsType[*keeperAwaited](why); silent && keeper.left > 0 {
		next = min(next, keeper.left)
	}
	return next
}

// behindSealed is [Dispatcher.SealedBehind]: a newer message of a conversation whose older
// ones wait for its box waits WITH them, trying nothing itself: the box is the same, and a
// turn of its own would run before them once it can be restored.
func (e *Engine) behindSealed(handle, conversation string, evs []*events.Event) besideAnswer {
	w := &e.sealedWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	held := w.waits[sealedWaitKey{handle, conversation}]
	if held == nil || held.over || w.stopped {
		return besideAnswer{}
	}
	return held.behind(conversation, evs)
}

// behind is evs of conversation waiting on w, news unless all of them did before. Caller
// holds sealedWaits.mu.
func (w *sealedWait) behind(conversation string, evs []*events.Event) besideAnswer {
	again := true
	for _, id := range wakeIDsOf(evs) {
		again = again && w.wakes[id]
		w.wakes[id] = true
	}
	return besideAnswer{Key: sandbox.SealedKey(conversation), Rule: ruleSealed, Again: again}
}

// armSealedLocked looks at the box again once next's wait is over ([Engine.sealedAgain]).
// Caller holds sealedWaits.mu.
func (e *Engine) armSealedLocked(key sealedWaitKey, next *sealedWait) {
	w := &e.sealedWaits
	after := w.after
	if after == nil {
		after = func(d time.Duration, f func()) alarm { return time.AfterFunc(d, f) }
	}
	if w.waits == nil {
		w.waits = map[sealedWaitKey]*sealedWait{}
	}
	w.waits[key], next.over = next, false
	next.alarm = after(next.wait, func() { e.sealedAgain(key, next) })
}

// sealedAgain hands back what waits under key where its box can be reached again, and else
// waits on, twice as long. Until then a newer message waits as well.
func (e *Engine) sealedAgain(key sealedWaitKey, held *sealedWait) {
	rt := e.sandbox.Load()
	if rt == nil {
		return
	}
	rt.coordinator.Detach(func(ctx context.Context) {
		away := e.sealedAway(ctx, rt.coordinator, held)
		w := &e.sealedWaits
		w.mu.Lock()
		switch {
		case w.stopped || w.waits[key] != held:
			w.mu.Unlock()
			return
		case away != nil:
			held.why, held.wait = textcut.Within(away.Error(), sealedWhyMost), sealedWaitNext(held.wait, away)
			e.armSealedLocked(key, held)
			w.mu.Unlock()
			return
		}
		held.over = true
		w.mu.Unlock()
		e.handBackSealed(ctx, rt, key, held)
	})
}

// sealedAway is why the box held waits for cannot be had yet, nil once a turn is worth a try
// ([sandbox.Coordinator.SealedAway]). ONE THE LOG NAMES NOWHERE is asked for as a launch
// would ([Engine.moveKept]), since a turn that found the node keeping it still down, or
// unable to seal it, would have run for nothing: sealed for the look, it is the turn's to
// restore, and what its keeper says is wrong with it the turn hears again.
func (e *Engine) sealedAway(ctx context.Context, coordinator *sandbox.Coordinator, held *sealedWait) error {
	if e.boxPastAge(held.ended) {
		return nil
	}
	away := coordinator.SealedAway(ctx, held.box.asker.handle, held.box.baseTurn)
	if errors.Is(away, sandbox.ErrNoBoxArchive) {
		return e.moveKept(ctx, held.box).unread
	}
	return away
}

// sealedOver is [Dispatcher.SealedOver]: a turn of handle's conversation came to an end that
// was no wait for its box, so what still waits for it runs now, and a later wait begins anew.
func (e *Engine) sealedOver(handle, conversation string) {
	w := &e.sealedWaits
	key := sealedWaitKey{handle, conversation}
	w.mu.Lock()
	held := w.waits[key]
	if held != nil {
		held.alarm.Stop()
		delete(w.waits, key)
	}
	w.mu.Unlock()
	if rt := e.sandbox.Load(); held != nil && rt != nil {
		rt.coordinator.Detach(func(ctx context.Context) {
			e.handBackSealed(ctx, rt, key, &sealedWait{box: held.box, ended: held.ended,
				wait: sealedWaitFirst, wakes: map[string]bool{}})
		})
	}
}

// handBackSealed hands back what waits under key, again after held's wait where it could not
// be, unless a newer wait took its place. Where nothing waited, its seat has moved and the
// messages with it, and held is forgotten. Called OFF ITS CALLER'S GOROUTINE, since the
// in-memory queue runs what is handed back at once.
func (e *Engine) handBackSealed(ctx context.Context, rt *sandboxRuntime, key sealedWaitKey, held *sealedWait) {
	n, err := rt.coordinator.HandBack(ctx, key.handle, sandbox.SealedKey(key.conversation))
	w := &e.sealedWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.waits[key]
	switch {
	case w.stopped || now != nil && now != held:
	case err != nil:
		log.WarnContext(ctx, "seat_sealed_wait_kept", "seat", key.handle, "conversation", key.conversation,
			"error", err.Error(), "again_in", held.wait.String(), "detail", "the messages waiting for the "+
				"conversation's box stay aside until they can be handed back")
		e.armSealedLocked(key, held)
	case n == 0:
		delete(w.waits, key)
	}
}

// sealedBoxesHeld fills out with the conversations of this node's seats that wait at now for
// their box, to be had back or to be kept by its host ([sandbox.Coordinator.HostWaits]), and the
// one waiting longest, and with the kept boxes an outage keeps from being sealed (`sealed_box_waits`).
func (e *Engine) sealedBoxesHeld(now time.Time, out *statelog.Reading) {
	var hosts sandbox.HostWaits
	if rt := e.sandbox.Load(); rt != nil && rt.coordinator != nil {
		if off := rt.coordinator.SealsPutOff(); off.Boxes > 0 {
			out.SealsPutOff, out.SealsPutOffSeat = off.Boxes, off.Seat
			out.SealsPutOffFor = max(now.Sub(off.Since), 0)
			out.SealsPutOffWhy = textcut.Within(off.Why, sealedWhyMost)
		}
		hosts = rt.coordinator.HostWaits()
	}
	e.sealedWaits.reading(hosts, now, out)
}

// reading is the waits of both kinds as one: the longest names its seat and its cause.
func (w *sealedWaits) reading(hosts sandbox.HostWaits, now time.Time, out *statelog.Reading) {
	w.mu.Lock()
	defer w.mu.Unlock()
	out.SealedBoxWaits = hosts.Boxes + len(w.waits)
	if out.SealedBoxWaits == 0 {
		return
	}
	since := hosts.Since
	out.SealedBoxSeat, out.SealedBoxWhy = hosts.Seat, textcut.Within(hosts.Why, sealedWhyMost)
	for key, held := range w.waits {
		if since.IsZero() || held.since.Before(since) {
			since, out.SealedBoxSeat, out.SealedBoxWhy = held.since, key.handle, held.why
		}
	}
	out.SealedBoxFor = max(now.Sub(since), 0)
}

// stopSealedWaits disarms every alarm: what waits is handed back by the inbox's own stop.
func (e *Engine) stopSealedWaits() {
	w := &e.sealedWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	for _, held := range w.waits {
		held.alarm.Stop()
	}
}
