package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/workkey"
)

// A run hands a wake it was served back to its writer (`hand_back_message`): its
// delivery runs as a turn of its own, the writer's, and the run owes it
// nothing. The record marks the wake ([sandbox.SealedWake.HandedBack]); the
// completion ledger gains [handedBackKey], create-only as the claim's keys
// are, which dispatch reads before them ([Dispatcher.dropWorked]); the
// message's receipt says it waits for its own turn; agent_turn_joined records
// it handed_back. Only a wake of the job now running: a park lets the seat's
// inbox go, and dispatch drops the delivery a read claimed. Never one whose
// delivery is gone already ([runSteers.deliveryGone]), nor a meet's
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
// ([sandbox.PendingRun.HandBackRefused]), refuses a meet's message and one
// whose delivery is gone ([runSteers.deliveryGone]), and fails on a wake this
// node cannot open. Then it records [handedBackKey] by each delivery, marks the
// wakes on the record ([sandbox.PendingStore.HandBackWakes]) and receipts, and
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
	// BEFORE ANY MARK, so a refusal of one wake leaves none of the others marked.
	if _, err := s.deliveryGone(ctx, ident, handed); err != nil {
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

// markHandedBack records [handedBackKey] by every delivery of each of wakes,
// which the run hands back, detail its turn, and refuses those the marks, read
// back, show gone ([runSteers.deliveryGone]). A mark another run's hand-back
// made stands, and starts the same one turn. A mark the ledger did not take, or
// does not show, is an error.
func (s *runSteers) markHandedBack(ctx context.Context, ident runIdentity, wakes []steer.Wake) error {
	if s.completions == nil {
		return nil
	}
	at := s.now().UTC()
	for _, w := range wakes {
		for _, trigger := range w.Triggers {
			if err := s.completions.Record(ctx, ident.turn.AgentHandle, handedBackKey(trigger),
				ident.turn.TurnID, at); err != nil {
				return fmt.Errorf("engine: recording wake %s of turn %s handed back: %w", w.ID,
					ident.turn.TurnID, err)
			}
		}
	}
	by, err := s.deliveryGone(ctx, ident, wakes)
	if err != nil {
		return err
	}
	for _, w := range wakes {
		for _, trigger := range w.Triggers {
			if !wasHandedBack(by, trigger) {
				return fmt.Errorf("engine: the ledger does not show wake %s of turn %s handed back", w.ID,
					ident.turn.TurnID)
			}
		}
	}
	return nil
}

// deliveryGone refuses ([sandbox.HandBackDeliveryGone]) each of wakes no turn of
// its own is left to run for ([runSteers.dropped]), and answers the marks it
// read. A wake this run's record shows handed back already is let go, and so is
// one a run that took it over answered: its writer has the answer. ASKED AGAIN
// ONCE THE HAND-BACK IS MARKED ([runSteers.markHandedBack]): dispatch reads that
// mark before it drops anything, so a drop that missed it was caused by a key
// this second read sees, and no drop needs a record of its own.
func (s *runSteers) deliveryGone(ctx context.Context, ident runIdentity,
	wakes []steer.Wake) (map[string]string, error) {
	if s.completions == nil {
		return nil, nil
	}
	handle := ident.turn.AgentHandle
	// THE CONVERSATIONS' MARKS BEFORE THE LEDGER: a claim moves its own after
	// it records the wake joined, so a mark a wake's own claim moved is never
	// read without that join.
	past := map[string]bool{}
	keys := []string{}
	for _, w := range wakes {
		seen, err := s.seenPast(ctx, handle, w)
		if err != nil {
			return nil, fmt.Errorf("engine: reading how far the conversation of wake %s of turn %s was read: %w",
				w.ID, ident.turn.TurnID, err)
		}
		past[w.ID] = seen
		keys = append(keys, w.Keys...)
		for _, t := range w.Triggers {
			keys = append(keys, workkey.Derive([]string{t}), joinedKey(t), steeredKey(t), absorbedKey(t),
				handedBackKey(t), handedBackWorkedKey(t))
		}
	}
	by, err := s.completions.WorkedBy(ctx, handle, keys)
	if err != nil {
		return nil, fmt.Errorf("engine: reading the completion ledger for a hand-back of turn %s: %w",
			ident.turn.TurnID, err)
	}
	refused := map[string]sandbox.HandBackWhy{}
	for _, w := range wakes {
		if !w.HandedBack && dropped(by, past[w.ID], w) {
			refused[w.ID] = sandbox.HandBackDeliveryGone
		}
	}
	if len(refused) > 0 {
		return by, &sandbox.WakeRefused{Wakes: refused}
	}
	return by, nil
}

// dropped reports whether a delivery of w has left the seat's inbox, or will
// with no turn, as the marks by and its conversation read past it say. One a
// run joined is dropped where dispatch recorded so ([Dispatcher.dropJoined]);
// one any other turn's key names is dropped by that key ([Dispatcher.dropWorked]),
// joined or not: a claim writes its join and its keys with one turn id, so a key
// with another was there before it, and its drop left no record. The
// conversation's mark drops only an unjoined one: a claim moves that mark itself.
func dropped(by map[string]string, past bool, w steer.Wake) bool {
	for _, t := range w.Triggers {
		joinedBy, joined := by[joinedKey(t)]
		another := func(key string) bool { turn, ok := by[key]; return ok && (!joined || turn != joinedBy) }
		worked, ranOwn := by[handedBackWorkedKey(t)]
		switch {
		case by[handedBackKey(t)] == droppedAsJoined, ranOwn && worked == "", past && !joined,
			another(workkey.Derive([]string{t})), another(steeredKey(t)), another(absorbedKey(t)),
			slices.ContainsFunc(w.Keys, another):
			return true
		}
	}
	return false
}

// seenPast reports whether dispatch would absorb w's delivery
// ([Dispatcher.absorbed]): it asks nothing, and its conversation was read to or
// past it.
func (s *runSteers) seenPast(ctx context.Context, handle string, w steer.Wake) (bool, error) {
	if s.seen == nil || w.OwesAnswer || w.Seen == "" || w.Partition == "" {
		return false, nil
	}
	at, err := statelog.ParsePosition(w.Seen)
	if err != nil {
		//nolint:nilerr // A position nothing reads absorbs nothing, as dispatch reads it.
		return false, nil
	}
	mark, err := s.seen.Mark(ctx, handle, w.Partition, at.Stream)
	return err == nil && !mark.IsZero() && !ledgerstore.Past(at, mark), err
}

// takenOver records [handedBackWorkedKey] by each delivery that another run
// handed back and run's turn, which read it, ANSWERED, as the turn's end owed on
// the row says ([answeredBy]): its writer's own turn then runs nothing. AT THE
// TURN'S END, never at the read: a run lost, stopped or abandoned after reading
// it answers nobody, and the delivery must still run. A mark not made, or made
// after the inbox was let go, has the message answered twice, never not at all.
func (s *runSteers) takenOver(ctx context.Context, run sandbox.PendingRun) {
	var end executorkeep.Ending
	if s.completions == nil || json.Unmarshal(run.OwedEnd, &end) != nil {
		return
	}
	var triggers []string
	for _, n := range run.Steer.Notes {
		if n.WakeEnd() != types.JoinDelivered {
			continue
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			if w.HandedBack || !answeredBy(end, w) {
				continue
			}
			triggers = append(triggers, w.Triggers...)
		}
	}
	if err := s.settleHandedBack(ctx, identityOfRun(run), triggers); err != nil {
		log.WarnContext(ctx, "steer_wake_takeover_unrecorded", "turn_id", run.TurnID, "error", err.Error(),
			"detail", "the run answered messages another run may have handed back, and the ledger did not record "+
				"them so: each that was also runs as its writer's own turn")
	}
}

// settleHandedBack records [handedBackWorkedKey] by each of triggers a run handed
// back, detail ident's turn, which settled it: no turn of its own runs it.
func (s *runSteers) settleHandedBack(ctx context.Context, ident runIdentity, triggers []string) error {
	if len(triggers) == 0 {
		return nil
	}
	keys := make([]string, 0, len(triggers))
	for _, t := range triggers {
		keys = append(keys, handedBackKey(t))
	}
	by, err := s.completions.WorkedBy(ctx, ident.turn.AgentHandle, keys)
	if err != nil {
		return fmt.Errorf("engine: reading which messages of turn %s a run handed back: %w", ident.turn.TurnID, err)
	}
	var failed error
	at := s.now().UTC()
	for _, t := range triggers {
		if !wasHandedBack(by, t) {
			continue
		}
		if err := s.completions.Record(ctx, ident.turn.AgentHandle, handedBackWorkedKey(t),
			ident.turn.TurnID, at); err != nil {
			failed = errors.Join(failed, fmt.Errorf("engine: recording handed-back message %s settled by turn %s: %w",
				t, ident.turn.TurnID, err))
		}
	}
	return failed
}

// answeredBy reports whether a turn that ended as end answered w: IT COMPLETED,
// and delivered the answer w is owed, where it is owed one, as its end marked it
// ([steer.Wake.Answered]). NEVER BY THE ENDING'S Delivered, which says the turn's
// surface was answered and not whether before w was read or after. Nor a turn
// that ended any other way, whatever it had answered.
func answeredBy(end executorkeep.Ending, w steer.Wake) bool {
	return end.Outcome == executorkeep.OutcomeCompleted &&
		(w.Answered || !turn.ParseReply(w.Owes).Awaited())
}
