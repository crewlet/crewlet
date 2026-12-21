package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A run hands a wake it was served back to its writer (`hand_back_message`): its
// delivery runs as a turn of its own, the writer's, and the run owes it
// nothing. The record marks the wake ([sandbox.SealedWake.HandedBack]); the
// completion ledger gains [handedBackKey], create-only as the claim's keys
// are, which dispatch reads before them ([Dispatcher.dropWorked]); the
// message's receipt says it waits for its own turn; agent_turn_joined records
// it handed_back. Only a wake of the job now running: a park lets the seat's
// inbox go, and dispatch drops the delivery a read claimed. Never one another
// run of the seat has taken ([runSteers.anotherRuns]), nor a meet's
// message, whose delivery its meet settled as the run took it, so no turn of
// its own would run it ([sandbox.HandBackInAMeet]). The ledger is written
// before the record ([runSteers.handBack]).

// runHandBacks is where `hand_back_message` records a run's hand-back: the engine's
// run steers, read per call as [runAsks] reads its store.
type runHandBacks struct{ engine *Engine }

var _ builtin.HandBackDesk = runHandBacks{}

// errNoRunSteers is why a hand-back cannot be recorded on an engine assembled
// without run steers: there is no wake to hand back.
var errNoRunSteers = errors.New("engine: this engine files no wake, so a run has none to hand back")

// HandBack hands back the wakes ids of turnID's job launch; see
// [runSteers.handBack].
func (d runHandBacks) HandBack(ctx context.Context, turnID, launch string, ids []string) error {
	if d.engine.runSteers == nil {
		return errNoRunSteers
	}
	return d.engine.runSteers.handBack(ctx, turnID, launch, ids)
}

// handBack hands back the wakes ids of turnID's job launch: THE LEDGER FIRST,
// then the record. It refuses as the record's write would
// ([sandbox.PendingRun.HandBackRefused]), refuses a meet's message and another
// run's ([runSteers.anotherRuns]), and fails on a wake this node cannot open.
// Then it records [handedBackKey] by each delivery
// ([runSteers.markHandedBack]), marks the wakes on the record
// ([sandbox.PendingStore.HandBackWakes]), marks their messages' receipts and
// publishes them handed_back. In that order a write lost between the two runs a
// message twice at worst, never drops it: dispatch keeps a delivery the ledger
// says was handed back, and a record marked with no ledger mark would let the
// inbox drop it as joined. A refusal comes back as it is; a mark the ledger did
// not take is an error, for the call to be made again.
func (s *runSteers) handBack(ctx context.Context, turnID, launch string, ids []string) error {
	run, found, err := s.store.Get(ctx, turnID)
	switch {
	case err != nil:
		return fmt.Errorf("engine: reading run %s for its hand-back: %w", turnID, err)
	case !found:
		return fmt.Errorf("engine: a hand-back on run %s: %w", turnID, sandbox.ErrWakeClosed)
	}
	if err := run.HandBackRefused(launch, ids); err != nil {
		return err
	}
	ident := identityOfRun(run)
	var (
		handed []steer.Wake
		inMeet = map[string]sandbox.HandBackWhy{}
	)
	for _, n := range run.Steer.Notes {
		for _, w := range s.openWakes(turnID, n) {
			switch {
			case !slices.Contains(ids, w.ID):
			case w.InAMeet():
				inMeet[w.ID] = sandbox.HandBackInAMeet
			default:
				handed = append(handed, w)
			}
		}
	}
	if len(inMeet) > 0 {
		return &sandbox.WakeRefused{Wakes: inMeet}
	}
	if len(handed) < len(ids) {
		return fmt.Errorf("engine: a hand-back on run %s names %d wakes and this node opens %d of them, so "+
			"it records none: a node holding their key can", turnID, len(ids), len(handed))
	}
	if err := s.anotherRuns(ctx, ident, handed); err != nil {
		return err
	}
	if err := s.markHandedBack(ctx, ident, handed); err != nil {
		return err
	}
	if _, err := s.store.HandBackWakes(ctx, turnID, launch, ids); err != nil {
		return err
	}
	if s.handedOver != nil && len(handed) > 0 {
		s.handedOver(context.WithoutCancel(ctx), ident.turn.AgentHandle,
			tookWakes{turn: turnID, as: chatlet.TakenHandedBack, wakes: handed})
	}
	at := s.now().UTC()
	for _, w := range handed {
		if err := s.publishJoined(ctx, ident, w, launch, types.JoinHandedBack, nil, at); err != nil {
			log.WarnContext(ctx, "steer_wake_end_unrecorded", "turn_id", turnID, "wake_id", w.ID,
				"outcome", string(types.JoinHandedBack), "error", err.Error(),
				"detail", "the run handed the wake back, and no record says so; its delivery runs as a "+
					"turn of its own all the same")
		}
	}
	return nil
}

// markHandedBack records [handedBackKey] by every delivery of each of wakes, which
// the run hands back, detail its turn, then reads the marks back: ONE HAND-BACK
// PER DELIVERY, the run's the mark names. The mark is a create, so of two runs
// handing one delivery back at once the second is refused
// ([sandbox.HandBackAnotherRuns]) and still owes its answer. Without that, the
// second's claim could take the delivery over ([runSteers.takeHandedBack]) as
// its record let it go, and nobody would answer. A mark the ledger did not
// take, or does not show, is an error.
func (s *runSteers) markHandedBack(ctx context.Context, ident runIdentity, wakes []steer.Wake) error {
	if s.completions == nil || len(wakes) == 0 {
		return nil
	}
	at := s.now().UTC()
	keys := []string{}
	for _, w := range wakes {
		for _, trigger := range w.Triggers {
			key := handedBackKey(trigger)
			keys = append(keys, key)
			if err := s.completions.Record(ctx, ident.turn.AgentHandle, key, ident.turn.TurnID, at); err != nil {
				return fmt.Errorf("engine: recording wake %s of turn %s handed back: %w", w.ID,
					ident.turn.TurnID, err)
			}
		}
	}
	by := s.completions.WorkedBy(ctx, ident.turn.AgentHandle, keys)
	refused := map[string]sandbox.HandBackWhy{}
	for _, w := range wakes {
		for _, trigger := range w.Triggers {
			switch owner, shown := by[handedBackKey(trigger)]; {
			case !shown:
				return fmt.Errorf("engine: the ledger does not show wake %s of turn %s handed back", w.ID,
					ident.turn.TurnID)
			case owner != ident.turn.TurnID:
				refused[w.ID] = sandbox.HandBackAnotherRuns
			}
		}
	}
	if len(refused) > 0 {
		return &sandbox.WakeRefused{Wakes: refused}
	}
	return nil
}

// anotherRuns refuses ([sandbox.HandBackAnotherRuns]) each of wakes another run
// of the seat has a delivery of, read before anything is written: one it handed
// back first, one it claimed first, by the join mark's turn ([joinedKey], which
// names only the first claimer), or one its live record shows read and not
// handed back. This run's own hand-back made again is never refused. A store or
// ledger unread refuses nothing: the message then runs twice at worst, and
// [runSteers.markHandedBack] still holds one hand-back per delivery.
func (s *runSteers) anotherRuns(ctx context.Context, ident runIdentity, wakes []steer.Wake) error {
	if s.completions == nil || len(wakes) == 0 {
		return nil
	}
	keys := []string{}
	for _, w := range wakes {
		for _, t := range w.Triggers {
			keys = append(keys, handedBackKey(t), joinedKey(t))
		}
	}
	by := s.completions.WorkedBy(ctx, ident.turn.AgentHandle, keys)
	reading := s.readByOthers(ctx, ident)
	refused := map[string]sandbox.HandBackWhy{}
	for _, w := range wakes {
		for _, t := range w.Triggers {
			back, handed := by[handedBackKey(t)]
			if handed && back == ident.turn.TurnID {
				continue
			}
			if claimer := by[joinedKey(t)]; handed || reading[t] ||
				(claimer != "" && claimer != ident.turn.TurnID) {
				refused[w.ID] = sandbox.HandBackAnotherRuns
			}
		}
	}
	if len(refused) > 0 {
		return &sandbox.WakeRefused{Wakes: refused}
	}
	return nil
}

// readByOthers is each delivery that a live record of another of the seat's
// runs shows read and not handed back.
func (s *runSteers) readByOthers(ctx context.Context, ident runIdentity) map[string]bool {
	runs, err := s.store.ListActiveForSeat(ctx, ident.turn.AgentHandle)
	if err != nil {
		log.WarnContext(ctx, "steer_hand_back_runs_unread", "turn_id", ident.turn.TurnID, "error", err.Error(),
			"detail", "the seat's other runs could not be read, so a message one of them read may also run as "+
				"its writer's own turn")
		return nil
	}
	reading := map[string]bool{}
	for _, other := range runs {
		if other.TurnID == ident.turn.TurnID {
			continue
		}
		for _, n := range other.Steer.Notes {
			if n.WakeEnd() != types.JoinDelivered {
				continue
			}
			for _, w := range s.openWakes(other.TurnID, n) {
				for _, t := range w.Triggers {
					reading[t] = reading[t] || !w.HandedBack
				}
			}
		}
	}
	return reading
}

// takeHandedBack records [handedBackWorkedKey] by each delivery of wakes, which
// ident's run claimed, that another run handed back ([handedBackKey]'s turn):
// this run answers it, so its own turn runs nothing. Said where the ledger does
// not take it: the message then runs twice, never not at all.
func (s *runSteers) takeHandedBack(ctx context.Context, ident runIdentity, wakes []steer.Wake) {
	keys := []string{}
	for _, w := range wakes {
		if w.HandedBack {
			continue
		}
		for _, t := range w.Triggers {
			keys = append(keys, handedBackKey(t))
		}
	}
	if len(keys) == 0 {
		return
	}
	by := s.completions.WorkedBy(ctx, ident.turn.AgentHandle, keys)
	at := s.now().UTC()
	for _, w := range wakes {
		for _, t := range w.Triggers {
			if turn := by[handedBackKey(t)]; w.HandedBack || turn == "" || turn == ident.turn.TurnID {
				continue
			}
			if err := s.completions.Record(ctx, ident.turn.AgentHandle, handedBackWorkedKey(t),
				ident.turn.TurnID, at); err != nil {
				log.WarnContext(ctx, "steer_wake_unclaimed", "turn_id", ident.turn.TurnID, "wake_id", w.ID,
					"error", err.Error(), "detail", "the run read a message another run handed back, and the "+
						"ledger did not record it taken: it also runs as its writer's own turn")
			}
		}
	}
}
