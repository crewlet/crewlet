package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/workkey"
)

// settledWakes is the messages this node marked worked once their turn's late park had
// landed, by seat. THE NODE KNOWS, and asks nobody: a completion ledger silent as one comes
// back from aside reads as "not worked", and the message would be worked a second time
// beside its own turn's run. Kept until it was acknowledged and [settledKept] is over, or
// this node lets the seat go. It swallows nothing a run gives back: that is a copy, under an
// id of its own ([givenBackID]).
type settledWakes struct {
	mu sync.Mutex
	// by is when each was acknowledged, zero while it is on its way back.
	by map[string]map[uuid.UUID]time.Time
}

// settledKept is how long one is remembered once acknowledged: twice the half hour after
// which the broker delivers again a message whose acknowledgement it never got
// (internal/queue/jetstream's DefaultAckWait). Later than that none can come back.
const settledKept = time.Hour

// add remembers evs as settled for handle, and forgets what no copy can come back of at now.
func (s *settledWakes) add(handle string, evs []*events.Event, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.by == nil {
		s.by = map[string]map[uuid.UUID]time.Time{}
	}
	if s.by[handle] == nil {
		s.by[handle] = map[uuid.UUID]time.Time{}
	}
	maps.DeleteFunc(s.by[handle], func(_ uuid.UUID, acked time.Time) bool {
		return !acked.IsZero() && now.Sub(acked) > settledKept
	})
	for _, ev := range evs {
		if ev != nil {
			s.by[handle][ev.ID] = time.Time{}
		}
	}
}

// forgetSeat drops what was settled for handle: its next holder finds the marks.
func (s *settledWakes) forgetSeat(handle string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.by, handle)
}

// without is evs but for those settled, which their dispatch acknowledges at now.
func (s *settledWakes) without(handle string, evs []*events.Event, now time.Time) []*events.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	settled := s.by[handle]
	if len(settled) == 0 {
		return evs
	}
	return slices.DeleteFunc(slices.Clone(evs), func(ev *events.Event) bool {
		if ev == nil {
			return false
		}
		_, is := settled[ev.ID]
		if is {
			settled[ev.ID] = now
		}
		return is
	})
}

// startedRun is the run of runs whose turn ev started: ev is that run's already, so none is
// handed it nor takes it as its answer. IT SAYS NOT THAT EV WAS WORKED, which is so only once
// the turn's park is on the record: ev waits while the run is at work, on a held inbox as it
// lies and below the seat's cap aside ([Engine.beside]), and its mark decides then, at once
// where the run waits for a person. Not of a run whose ending is decided, which may give ev
// back for a turn of its own.
func startedRun(runs []sandbox.PendingRun, ev *events.Event) (sandbox.PendingRun, bool) {
	id := ev.ID.String()
	i := slices.IndexFunc(runs, func(run sandbox.PendingRun) bool {
		return run.Ending == nil && slices.Contains(run.WakeIDs, id)
	})
	if i < 0 {
		return sandbox.PendingRun{}, false
	}
	return runs[i], true
}

// startedOne is [startedRun] where only whether there is one is asked.
func startedOne(runs []sandbox.PendingRun, ev *events.Event) bool {
	_, started := startedRun(runs, ev)
	return started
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
// ([Dispatcher.waitForPark]), its messages settled: a dispatch acknowledges those this node
// marked worked ([settledWakes]). OFF ITS CALLER'S GOROUTINE, since the in-memory queue runs
// what is handed back at once.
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
