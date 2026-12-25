package engine

import (
	"context"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A MESSAGE WAITS FOR ITS CONVERSATION'S SEALED BOX ([sandbox.ErrSealedWaits]): where a
// turn could not restore the box for nothing the box is at fault for, its message waits
// aside on the seat's inbox, spending no delivery, and is handed back for another try after
// a wait that doubles. A failure's own backoff would spend its 25 deliveries within some ten
// minutes of an outage and retire it to a dead letter nobody replays. NOT A PARK, which holds
// the seat's whole inbox: its other conversations need nothing of this box. The sealed box's
// age ends the waiting, since a launch past it starts in a new box.

// sealedWaitFirst and sealedWaitMost bound the wait between two tries of one conversation.
// THIRTY SECONDS is the longest a failed message's own backoff waits, so a short outage
// costs no more than it did. FIVE MINUTES is the most a message waits once the outage is
// over; a try during one mostly costs a read that is refused, so a longer wait spares little.
const (
	sealedWaitFirst = 30 * time.Second
	sealedWaitMost  = 5 * time.Minute
)

// asideSealedLine is why such a message waits, as its writer is told it.
const asideSealedLine = "cannot get back to its last work here yet; this runs as soon as it can"

// sealedWaits is every conversation of this node's seats whose messages wait so.
type sealedWaits struct {
	mu      sync.Mutex
	waits   map[sealedWaitKey]*sealedWait
	stopped bool

	// after is the alarm, injectable for tests; nil is time.AfterFunc.
	after func(d time.Duration, f func()) alarm
}

type sealedWaitKey struct{ handle, conversation string }

// sealedWait is one conversation's: how long its messages wait now, what ends that, whether
// it has, and which messages were told that they wait.
type sealedWait struct {
	wait  time.Duration
	alarm alarm
	over  bool
	wakes map[string]bool
}

// waitForSealed is [Dispatcher.SealedWaits]: what evs of handle's conversation, whose turn
// could not restore its box yet, wait aside under, twice as long as they did last. Empty
// where the engine is stopping: they go back as failed.
func (e *Engine) waitForSealed(handle, conversation string, evs []*events.Event) besideAnswer {
	w := &e.sealedWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || e.sandbox.Load() == nil {
		return besideAnswer{}
	}
	key := sealedWaitKey{handle, conversation}
	next := &sealedWait{wait: sealedWaitFirst, wakes: map[string]bool{}}
	if held := w.waits[key]; held != nil {
		held.alarm.Stop()
		next.wait, next.wakes = min(2*held.wait, sealedWaitMost), held.wakes
	}
	e.armSealedLocked(key, next)
	return next.behind(conversation, evs)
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

// armSealedLocked hands back what waits under key once next's wait is over. Caller holds
// sealedWaits.mu.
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
	next.alarm = after(next.wait, func() {
		w.mu.Lock()
		next.over = true
		w.mu.Unlock()
		e.handBackSealed(key, next)
	})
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
	if held != nil {
		e.handBackSealed(key, &sealedWait{wait: sealedWaitFirst, wakes: map[string]bool{}})
	}
}

// handBackSealed hands back what waits under key, again after held's wait where it could not
// be, unless a newer wait took its place. Where nothing waited, its seat has moved and the
// messages with it, and held is forgotten. OFF THE CALLER, since the in-memory queue runs
// what is handed back at once.
func (e *Engine) handBackSealed(key sealedWaitKey, held *sealedWait) {
	rt := e.sandbox.Load()
	if rt == nil {
		return
	}
	rt.coordinator.Detach(func(ctx context.Context) {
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
	})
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
