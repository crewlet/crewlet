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
// inbox go, and dispatch drops the delivery a read claimed.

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

// handBack marks the wakes ids handed back by turnID's job launch on its record
// ([sandbox.PendingStore.HandBackWakes]), then for each one that opens records
// [handedBackKey] by each of its deliveries ([runSteers.markHandedBack]),
// marks its message's receipt and publishes it handed_back. A refusal of the
// record's ([*sandbox.WakeRefused], [sandbox.ErrWakeClosed]) comes back as it
// is; a mark the ledger did not take is an error, for the call to be made
// again, and the run's ending marks it too ([runSteers.endWakes]).
func (s *runSteers) handBack(ctx context.Context, turnID, launch string, ids []string) error {
	items, err := s.store.HandBackWakes(ctx, turnID, launch, ids)
	if err != nil {
		return err
	}
	run, found, err := s.store.Get(ctx, turnID)
	switch {
	case err != nil:
		return fmt.Errorf("engine: reading run %s after its hand-back: %w", turnID, err)
	case !found:
		return fmt.Errorf("engine: a hand-back on run %s: %w", turnID, sandbox.ErrWakeClosed)
	}
	ident := identityOfRun(run)
	var handed []steer.Wake
	for _, n := range items {
		for _, w := range s.openWakes(turnID, n) {
			if slices.Contains(ids, w.ID) {
				handed = append(handed, w)
			}
		}
	}
	if err := s.markHandedBack(ctx, ident, handed); err != nil {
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

// markHandedBack records [handedBackKey] by every delivery of each of wakes the
// run handed back, detail its turn: a create, so a mark made again changes
// nothing. The first the ledger does not take is the error.
func (s *runSteers) markHandedBack(ctx context.Context, ident runIdentity, wakes []steer.Wake) error {
	if s.completions == nil {
		return nil
	}
	at := s.now().UTC()
	for _, w := range wakes {
		if !w.HandedBack {
			continue
		}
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
