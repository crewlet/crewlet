package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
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
// the run hands back, detail its turn. The mark is a create, so one another run
// made stands: the delivery runs its own turn once whichever run it names. The
// first the ledger does not take is the error.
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
	return nil
}

// anotherRuns refuses ([sandbox.HandBackAnotherRuns]) each of wakes another run
// of the seat has a delivery of, read before anything is written: one its live
// record shows read and not handed back, or one it claimed first, by the join
// mark's turn ([joinedKey], which names only the first claimer), where no run
// handed it back. That run may have let the seat's inbox go, which drops the
// delivery, so a mark could start nothing. ONE HANDED BACK ALREADY IS TAKEN:
// its delivery runs its own turn, unless a run that read it answers it first
// ([runSteers.takenOver]). A store or ledger unread refuses nothing.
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
			claimer := by[joinedKey(t)]
			if reading[t] || (!handed && claimer != "" && claimer != ident.turn.TurnID) {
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
	ident := identityOfRun(run)
	var triggers, keys []string
	for _, n := range run.Steer.Notes {
		if n.WakeEnd() != types.JoinDelivered {
			continue
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			if w.HandedBack || !answeredBy(end, w) {
				continue
			}
			for _, t := range w.Triggers {
				triggers, keys = append(triggers, t), append(keys, handedBackKey(t))
			}
		}
	}
	if len(keys) == 0 {
		return
	}
	handed := s.completions.Worked(ctx, ident.turn.AgentHandle, keys)
	at := s.now().UTC()
	for i, t := range triggers {
		if !handed[keys[i]] {
			continue
		}
		if err := s.completions.Record(ctx, ident.turn.AgentHandle, handedBackWorkedKey(t),
			ident.turn.TurnID, at); err != nil {
			log.WarnContext(ctx, "steer_wake_takeover_unrecorded", "turn_id", ident.turn.TurnID, "trigger", t,
				"error", err.Error(), "detail", "the run answered a message another run handed back, and the "+
					"ledger did not record it: it also runs as its writer's own turn")
		}
	}
}

// answeredBy reports whether a turn that ended as end answered w: every answer
// it owed was delivered, w's among them ([runSteers.turnReply]), or, for a wake
// that owes none, the turn completed with it read.
func answeredBy(end executorkeep.Ending, w steer.Wake) bool {
	if turn.ParseReply(w.Owes).Awaited() {
		return end.Delivered
	}
	return end.Outcome == executorkeep.OutcomeCompleted
}
