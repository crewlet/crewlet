package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/workkey"
)

// A MESSAGE HANDED OVER BEFORE WAITS FOR THE COMPLETION LEDGER: where the store does not
// say whether a turn worked it, one may have, whose acknowledgement was lost with its node,
// and it would be worked a second time beside that turn's own run. So it waits aside on the
// seat's inbox, spending no delivery, and is handed back for another look. A NEW MESSAGE
// WAITS FOR NOTHING: no turn can have worked it. ON ITS LAST DELIVERY, or where nothing
// would hand it back, it runs, perhaps twice: a message is never given up over a mark.

// ledgerKey is the key such messages wait aside under.
const ledgerKey = "ledger"

// ledgerWaitFirst and ledgerWaitMost bound the wait between two looks: an owed park's own
// spacing (internal/sandbox's answerRetryDelay), since the same store is silent.
const (
	ledgerWaitFirst = time.Second
	ledgerWaitMost  = 30 * time.Second
)

// errLedgerUnread is why a message handed over before is not decided yet.
var errLedgerUnread = errors.New("whether a turn worked it already could not be read")

// ledgerWaits is every seat of this node with messages waiting so, by handle.
type ledgerWaits struct {
	mu      sync.Mutex
	waits   map[string]*ledgerWait
	stopped bool

	// after is the alarm, injectable for tests; nil is time.AfterFunc.
	after func(d time.Duration, f func()) alarm
}

// ledgerWait is one seat's: how long it waits now, and the alarm that ends that, nil once
// it rang.
type ledgerWait struct {
	wait  time.Duration
	alarm alarm
}

// waitForLedger is [Dispatcher.LedgerWaits]: what handle's messages wait aside under, twice
// as long as they did last. Empty where nothing would hand them back.
func (e *Engine) waitForLedger(handle string) besideAnswer {
	w := &e.ledgerWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || e.sandbox.Load() == nil {
		return besideAnswer{}
	}
	held := w.waits[handle]
	switch {
	case held == nil:
		held = &ledgerWait{wait: ledgerWaitFirst}
		if w.waits == nil {
			w.waits = map[string]*ledgerWait{}
		}
		w.waits[handle] = held
		e.armLedgerLocked(handle, held)
	case held.alarm == nil:
		held.wait = min(2*held.wait, ledgerWaitMost)
		e.armLedgerLocked(handle, held)
	}
	return besideAnswer{Key: ledgerKey, Again: true}
}

// armLedgerLocked hands back what waits once held's wait is over. Caller holds
// ledgerWaits.mu.
func (e *Engine) armLedgerLocked(handle string, held *ledgerWait) {
	after := e.ledgerWaits.after
	if after == nil {
		after = func(d time.Duration, f func()) alarm { return time.AfterFunc(d, f) }
	}
	held.alarm = after(held.wait, func() { e.ledgerAgain(handle, held) })
}

// ledgerAgain hands back what waits for the ledger on handle's inbox: its dispatch is the
// next look. Nothing waiting, its seat has moved and the messages with it, and held is
// forgotten.
func (e *Engine) ledgerAgain(handle string, held *ledgerWait) {
	w := &e.ledgerWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || w.waits[handle] != held {
		return
	}
	held.alarm = nil
	e.handBackLedger(handle, func(n int) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if n == 0 && w.waits[handle] == held && held.alarm == nil {
			delete(w.waits, handle)
		}
	})
}

// ledgerAnswers is [Dispatcher.LedgerAnswers]: the ledger was read for handle, so what
// still waits for it is looked at now, and a later wait begins anew.
func (e *Engine) ledgerAnswers(handle string) {
	w := &e.ledgerWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	held := w.waits[handle]
	if held == nil {
		return
	}
	delete(w.waits, handle)
	if held.alarm != nil {
		held.alarm.Stop()
		e.handBackLedger(handle, func(int) {})
	}
}

// handBackLedger hands back what waits for the ledger on handle's inbox and tells then how
// many that was. OFF ITS CALLER'S GOROUTINE, since the in-memory queue runs what is handed
// back at once.
func (e *Engine) handBackLedger(handle string, then func(n int)) {
	rt := e.sandbox.Load()
	if rt == nil {
		return
	}
	rt.coordinator.Detach(func(ctx context.Context) {
		n, err := rt.coordinator.HandBack(ctx, handle, ledgerKey)
		if err != nil {
			// A QUEUE THAT IS CLOSED OR NOT STARTED hands its aside mail back itself.
			log.WarnContext(ctx, "seat_ledger_wait_not_handed_back", "seat", handle, "error", err.Error())
		}
		then(n)
	})
}

// stopLedgerWaits disarms every alarm: what waits is handed back by the inbox's own stop.
func (e *Engine) stopLedgerWaits() {
	w := &e.ledgerWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	for _, held := range w.waits {
		if held.alarm != nil {
			held.alarm.Stop()
		}
	}
}

// mayWaitForLedger reports whether the delivery in hand waits aside where the ledger does
// not answer: one of its messages was handed over before, and each has a delivery left for
// the hand-back a release of the seat costs it.
func (d *Dispatcher) mayWaitForLedger(ctx context.Context) bool {
	if d.LedgerWaits == nil || !queue.HandedOverBefore(ctx) {
		return false
	}
	left, known := queue.DeliveriesLeft(ctx)
	return known && left > 0
}

// waitForPark sets the messages of a turn whose park the store has not answered aside until
// it does ([sandbox.ParkOwed]): worked only once the turn is sure to come back.
func (d *Dispatcher) waitForPark(ctx context.Context, handle string, req Request) queue.Result {
	log.InfoContext(ctx, "turn_park_owed", "seat", handle, "run_id", req.RunID, "work_key", req.WorkKey,
		"detail", "the turn's messages wait aside until the store takes the write that parks it on its run")
	return d.waitAside(ctx, handle, req.Events, besideAnswer{Key: sandbox.ParkKey(req.RunID), Again: true},
		"the store has yet to take the write that parks its turn")
}

// handBackParked hands back what waited for the park of turn's run on handle's inbox
// ([Dispatcher.waitForPark]), its messages settled: a dispatch acknowledges those marked
// worked. OFF ITS CALLER'S GOROUTINE, as [Engine.handBackLedger] is.
func (e *Engine) handBackParked(rt *sandboxRuntime, handle, turn string) {
	rt.coordinator.Detach(func(ctx context.Context) {
		n, err := rt.coordinator.HandBack(ctx, handle, sandbox.ParkKey(turn))
		if err != nil {
			log.WarnContext(ctx, "turn_park_messages_not_handed_back", "seat", handle, "run_id", turn,
				"error", err.Error(), "detail", "they stay aside until the seat is let go, which hands them back")
			return
		}
		log.InfoContext(ctx, "turn_park_messages_settled", "seat", handle, "run_id", turn, "deliveries", n)
	})
}

// wakesWorked is [sandbox.CoordinatorOptions.WakesWorked]: the messages that started run's
// turn recorded worked, as its frame records them once it parked, where that frame did not
// get to. ONLY WHAT IS MISSING IS WRITTEN, so a seat taken over again writes nothing.
func (e *Engine) wakesWorked(ctx context.Context, run sandbox.PendingRun) error {
	if e.runSteers == nil || e.runSteers.completions == nil || len(run.WakeIDs) == 0 {
		return nil
	}
	ledger, handle := e.runSteers.completions, run.AgentHandle
	keys := make([]string, 0, 2*len(run.WakeIDs))
	for _, id := range run.WakeIDs {
		keys = append(keys, workkey.Derive([]string{id}), handedBackKey(id))
	}
	by, err := ledger.WorkedBy(ctx, handle, keys)
	if err != nil {
		return fmt.Errorf("reading which are marked: %w", err)
	}
	var missing, own []string
	for _, id := range run.WakeIDs {
		if key := workkey.Derive([]string{id}); !ledgerHas(by, key) {
			missing = append(missing, key)
		}
		if wasHandedBack(by, id) {
			own = append(own, handedBackWorkedKey(id))
		}
	}
	if len(own) > 0 {
		if by, err = ledger.WorkedBy(ctx, handle, own); err != nil {
			return fmt.Errorf("reading which handed-back ones are marked: %w", err)
		}
		missing = append(missing, slices.DeleteFunc(own, func(key string) bool { return ledgerHas(by, key) })...)
	}
	for _, key := range missing {
		if err := ledger.Record(ctx, handle, key, run.TurnID, time.Now().UTC()); err != nil {
			return fmt.Errorf("writing the mark %s: %w", key, err)
		}
	}
	if len(missing) > 0 {
		log.InfoContext(ctx, "turn_messages_marked", "seat", handle, "run_id", run.TurnID, "marks", len(missing),
			"detail", "the turn parked on its run and its last node did not record its messages as worked")
	}
	return nil
}

// ledgerHas reports whether by holds key.
func ledgerHas(by map[string]string, key string) bool {
	_, ok := by[key]
	return ok
}
