package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A run can end by giving what it was asked to another run of its seat
// (`submit_work` with handed_over, [turn.OutcomeHandedOver]). Its ending gives back
// what started it and what it read and did not answer, as any ending gives back what
// it leaves unanswered (wakegiveback.go), and names the run that takes them
// ([steer.EarlierRun.GaveTo]).
//
// THAT NAME, ON THE COMPLETION LEDGER, IS THE WHOLE TIE: the router and the
// dispatcher read it on whichever node holds the seat ([Engine.addHandedOver]) and
// hand each message to the run named, whatever it is about. Where that run is gone,
// or handed it back, or ended without answering, the message runs as a turn of its
// own, so nothing is owed by nobody.

// maxStartBytes is how much of a run's copies what started it may take, sealed and
// as JSON: A QUARTER, since a message the run read of which no copy can be kept runs
// a second time.
const maxStartBytes = sandbox.RowBytes / 4

// keepStart keeps a copy of each of evs, which started turnID's turn, beside its
// run's record as the turn parks: their deliveries are acknowledged here, and a run
// that gives its work away gives each of them whole. ALL OR NONE, and none for a turn
// started on a channel answered there alone ([ownChannel]), or by more than
// [maxStartBytes]: such a run keeps its work ([Engine.takeOverCheck]).
func (s *runSteers) keepStart(ctx context.Context, turnID string, evs []*events.Event) error {
	if s == nil || len(evs) == 0 || slices.ContainsFunc(evs, func(ev *events.Event) bool {
		return !inbox.Ledgered(ev.Type) || slices.Contains(ownChannel, ev.Type)
	}) {
		return nil
	}
	copies, size := make([]sandbox.DroppedCopy, 0, len(evs)), 0
	for _, ev := range evs {
		c, err := s.sealedCopy(turnID, ev)
		if err != nil {
			return err
		}
		copies, size = append(copies, c), size+len(c.Sealed)*4/3
	}
	if size > maxStartBytes {
		log.InfoContext(ctx, "run_start_not_kept", "turn_id", turnID, "events", len(evs), "bytes", size,
			"most", maxStartBytes, "detail", "the run can give its work to no other run of its seat")
		return nil
	}
	_, err := s.store.KeepDropped(ctx, turnID, copies...)
	return err
}

// keepRunStart is [runSteers.keepStart] of req's turn, which goes on without the copies.
func (e *Engine) keepRunStart(ctx context.Context, req Request) {
	if err := e.runSteers.keepStart(ctx, req.RunID, req.Events); err != nil {
		log.WarnContext(ctx, "run_start_not_kept", "turn_id", req.RunID, "seat", req.Handle,
			"error", err.Error(), "detail", "the run can give its work to no other run of its seat")
	}
}

// errStartNotKept is a run whose start is kept whole nowhere ([runSteers.keepStart]),
// and errStartStays what a run is told of a start that goes to no other run, whatever
// keeps it.
var (
	errStartNotKept = errors.New("engine: no copy of what started the run is kept beside its record")
	errStartStays   = errors.New("what started this run cannot be passed to another run, so it stays with this one")
)

// heldStart is what started run, from the copies beside its record, in the order it
// was dispatched for them.
func (s *runSteers) heldStart(ctx context.Context, run sandbox.PendingRun) ([]*events.Event, error) {
	copies, err := s.store.HeldDropped(ctx, run.TurnID)
	if err != nil {
		return nil, err
	}
	if len(run.WakeIDs) == 0 {
		return nil, errStartNotKept
	}
	out := make([]*events.Event, 0, len(run.WakeIDs))
	for _, id := range run.WakeIDs {
		at := slices.IndexFunc(copies, func(c sandbox.DroppedCopy) bool { return c.Wake == id })
		if at < 0 {
			return nil, errStartNotKept
		}
		ev, err := s.openCopy(run.TurnID, copies[at])
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

// startGiven is what started run where its turn, ended as end, gave it to another
// run, each as the message that run is handed; none for any other ending, whose turn
// answered its start or failed it.
func (s *runSteers) startGiven(ctx context.Context, run sandbox.PendingRun,
	end executorkeep.Ending) ([]sandboxWake, error) {

	if end.HandedTo == "" {
		return nil, nil
	}
	out := make([]sandboxWake, 0, len(run.WakeIDs))
	for _, id := range run.WakeIDs {
		earlier, err := s.earlierRuns(ctx, run.AgentHandle, id)
		if err != nil {
			return nil, err
		}
		// AN ENDING RETRIED reads its own mark.
		earlier = slices.DeleteFunc(earlier, func(r steer.EarlierRun) bool { return r.Turn == run.TurnID })
		out = append(out, sandboxWake{start: true, wake: steer.Wake{ID: id, Triggers: []string{id},
			Conversation: run.ConversationKey, Earlier: earlier}})
	}
	return out, nil
}

// takeOverCheck is [runner.Config.HandOver] of turnID's run of handle's seat: nil where the
// run to can take over what started that run, else why not, for the run to carry on
// itself. WHAT IT WOULD BE HANDED IS COMPOSED AND SEALED HERE as the router will once
// the run that asks is gone. Nil on an engine that hands its runs nothing.
func (e *Engine) takeOverCheck(handle, turnID string) func(ctx context.Context, to string) error {
	if e.runSteers == nil {
		return nil
	}
	return func(ctx context.Context, to string) error {
		listed, err := e.runSteers.store.ListActiveForSeat(ctx, handle)
		if err != nil {
			return fmt.Errorf("the runs of your seat could not be read, so nothing is handed over: submit it "+
				"again, or finish the work in this run: %w", err)
		}
		at := slices.IndexFunc(listed, func(run sandbox.PendingRun) bool { return run.TurnID == turnID })
		if at < 0 {
			return errors.New("this run is over, so it hands nothing over")
		}
		giver := listed[at]
		takers := slices.DeleteFunc(slices.Clone(listed), func(run sandbox.PendingRun) bool {
			return run.TurnID == turnID || !takesOver(run) || !mayJoinFor(runsFor(giver), runsFor(run))
		})
		at = slices.IndexFunc(takers, func(run sandbox.PendingRun) bool { return run.TurnID == to })
		if at < 0 {
			return cannotTake(to, giver, listed, takers)
		}
		return e.startFits(ctx, giver, takers[at])
	}
}

// takesOver reports whether run can take on what another run of its seat was asked:
// its work goes on, and waits for no person, whose answer may be days away.
func takesOver(run sandbox.PendingRun) bool {
	return run.Ending == nil && inFlight(run, "") && sandbox.StageOf(run) != sandbox.StageFinishing &&
		!leftToPerson(run)
}

// cannotTake is why the run to of listed, the seat's runs, takes over nothing from
// giver, and which of them, takers, can.
func cannotTake(to string, giver sandbox.PendingRun, listed, takers []sandbox.PendingRun) error {
	why := "it is not a run of your seat at work now"
	at := slices.IndexFunc(listed, func(run sandbox.PendingRun) bool { return run.TurnID == to && run.Ending == nil })
	switch {
	case to == giver.TurnID:
		why = "it is this run"
	case at >= 0 && leftToPerson(listed[at]):
		why = "it waits for a person's answer"
	case at >= 0 && !mayJoinFor(runsFor(giver), runsFor(listed[at])):
		why = apartLine
	}
	if len(takers) == 0 {
		return fmt.Errorf("%s cannot take this work over: %s, and no other run of your seat can. It stays with "+
			"this run", to, why)
	}
	turns := make([]string, 0, len(takers))
	for _, run := range takers {
		turns = append(turns, run.TurnID)
	}
	return fmt.Errorf("%s cannot take this work over: %s. The runs of your seat that can: %s", to, why,
		strings.Join(turns, ", "))
}

// startFits is nil where all that started giver can be handed to taker, a message of
// it cut only where its source holds the rest.
func (e *Engine) startFits(ctx context.Context, giver, taker sandbox.PendingRun) error {
	evs, err := e.runSteers.heldStart(ctx, giver)
	switch {
	case errors.Is(err, errStartNotKept):
		return errStartStays
	case err != nil:
		return fmt.Errorf("what started this run could not be read, so nothing is handed over: submit it again, "+
			"or finish the work in this run: %w", err)
	}
	for _, ev := range evs {
		o := e.originOf(giver.AgentHandle, ev)
		w, ok := e.handedWake(giver.AgentHandle, ev, o)
		if !ok {
			return errStartStays
		}
		w = e.stamped(w, taker, o, func(as wakeOrigin) bool {
			return e.writesAsLead(ctx, giver.AgentHandle, taker, as)
		})
		// AS LONG AS IT CAN BE: the runs it may name are two at most ([withEarlierRun]).
		w.HandedOver, w.Earlier = true, []steer.EarlierRun{{Turn: giver.TurnID, GaveTo: taker.TurnID},
			{Turn: giver.TurnID, Outcome: executorkeep.OutcomeCompleted, GaveTo: taker.TurnID}}
		whole, cut, err := e.runSteers.fitsWake(taker, w)
		if err != nil {
			return err
		}
		if !whole || cut && ev.Type == (types.TaskAssigned{}).EventType() {
			return errors.New("what started this run is longer than a run at work can be handed, so it stays " +
				"with this run")
		}
	}
	return nil
}

// fitsWake reports whether run's record can take w, and whether only with words of it
// cut ([runSteers.sealWake]).
func (s *runSteers) fitsWake(run sandbox.PendingRun, w steer.Wake) (fits, cut bool, err error) {
	sealed, err := s.sealWake(run.TurnID, run.LaunchID, w)
	if err != nil {
		return false, false, err
	}
	held, ok := s.openWake(run.TurnID, run.LaunchID, sealed)
	if !ok {
		return false, false, fmt.Errorf("engine: wake %s of turn %s does not open as it was sealed", w.ID, run.TurnID)
	}
	return len(sealed.Sealed) <= sandbox.MaxWakeItemBytes && sealed.Units <= maxWakeItemUnits, held.Cut > w.Cut, nil
}

// addHandedOver adds to work what each of runs, of handle's seat, was given of evs,
// messages on its inbox ([runWork.handed]): the last run the ledger says gave one back
// names that run, no turn has settled it since ([handedBackWorkedKey]), and the run
// named did not hand it back itself. And which of evs a run gave back at all, handed
// back or left unanswered as it ended ([runWork.returned]). AN ERROR DECIDES NOTHING,
// for the messages to be read again: taken for ones nobody gave away, each would start
// a turn of its own beside the run it is for, or join one it is not for.
func (e *Engine) addHandedOver(ctx context.Context, handle string, runs []sandbox.PendingRun,
	evs []*events.Event, work map[string]runWork) error {

	if e.runSteers == nil || e.runSteers.completions == nil || len(runs) == 0 {
		return nil
	}
	ledger := e.runSteers.completions
	marks := make([]string, 0, 2*len(evs))
	for _, ev := range evs {
		if ev != nil && inbox.Ledgered(ev.Type) {
			marks = append(marks, givenBackKey(ev.ID.String(), ""), handedBackKey(ev.ID.String()))
		}
	}
	if len(marks) == 0 {
		return nil
	}
	by, err := ledger.WorkedBy(ctx, handle, marks)
	if err != nil {
		return fmt.Errorf("engine: reading which messages of %s a run gave back: %w", handle, err)
	}
	for _, ev := range evs {
		if ev == nil {
			continue
		}
		id := ev.ID.String()
		if by[givenBackKey(id, "")] != "" || wasHandedBack(by, id) {
			for _, run := range runs {
				on := work[run.TurnID]
				on.returned = append(on.returned, id)
				work[run.TurnID] = on
			}
		}
		if by[givenBackKey(id, "")] == "" {
			continue
		}
		earlier, err := givenBackBy(ctx, ledger, handle, id, by[givenBackKey(id, "")])
		if err != nil {
			return err
		}
		if len(earlier) == 0 || earlier[len(earlier)-1].GaveTo == "" {
			continue
		}
		at := slices.IndexFunc(runs, func(run sandbox.PendingRun) bool {
			return run.TurnID == earlier[len(earlier)-1].GaveTo && (!run.HoldsWake(id) || run.KeepsWake(id))
		})
		if at < 0 {
			continue
		}
		settled, err := ledger.WorkedBy(ctx, handle, []string{handedBackWorkedKey(id)})
		if err != nil {
			return fmt.Errorf("engine: reading whether message %s of %s is settled: %w", id, handle, err)
		}
		if _, ok := settled[handedBackWorkedKey(id)]; ok {
			continue
		}
		on := work[runs[at].TurnID]
		on.handed = append(on.handed, id)
		work[runs[at].TurnID] = on
	}
	return nil
}

// gaveOver has handle's seat hand what a run of it gave turn's run, as it ended, to
// that run: conversations as one the seat gave it ([Engine.giveTo]), for the messages
// already on its inbox, and each message the run's job had decided against, decided
// again. The messages given are tied by the ledger ([Engine.addHandedOver]).
func (e *Engine) gaveOver(handle, turn string, conversations []string) {
	e.giveTo(handle, turn, conversations)
	route := e.seatRoute(handle)
	route.mu.Lock()
	defer route.mu.Unlock()
	route.memo.again[turn] = true
}
