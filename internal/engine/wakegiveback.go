package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/workkey"
)

// A run that ends without answering a message a step of it read gives the
// message back, to run once as its writer's own turn ([runSteers.giveBack]): on
// the key a hand-back uses ([handedBackKey]) where the delivery is still on the
// seat's inbox, and from a copy kept beside the record ([sandbox.DroppedCopy])
// where the inbox dropped it meanwhile.
//
// THE ORDER IS WHAT LOSES NOTHING. The drop keeps its copy, then marks
// ([Dispatcher.dropJoined]). The ending marks, then lists the copies, whatever
// the marks answered. The drop's mark first: its copy is there to be listed.
// The ending's first: the drop reads it and keeps the delivery. Neither standing
// because the drop's mark expired ([coord.LedgerRetention]) while the run was
// parked: the copy, which lasts as long as the run, is listed all the same.

// droppedCopies keeps the copies a dispatch leaves beside a run's record.
type droppedCopies interface {
	// keepCopy keeps ev, about to be dropped as joined to turnID's run. Nil
	// where that run has no record left: its ending already marked what it
	// gave back, which the drop's own mark then meets.
	keepCopy(ctx context.Context, turnID string, ev *events.Event) error

	// forgetCopy removes the copy of trigger, not dropped after all. Best
	// effort: a copy left behind runs the message twice at worst.
	forgetCopy(ctx context.Context, turnID, trigger string)
}

var _ droppedCopies = (*runSteers)(nil)

// givenBackNamespace derives the id a dropped delivery's copy is published
// under, from the turn and the wake, so an ending retried publishes one message.
var givenBackNamespace = uuid.MustParse("5b0e7c14-93d2-5f68-a1c7-4d8e2f6b9a03")

// givenBackID is the id of the copy of wake turnID's ending publishes.
func givenBackID(turnID, wake string) uuid.UUID {
	return uuid.NewSHA1(givenBackNamespace, []byte(turnID+"/"+wake))
}

// givenBackKey is the completion-ledger key whose detail says what became of
// the run that read trigger's delivery and gave it back ([steer.EarlierRun]).
func givenBackKey(trigger string) string {
	return workkey.Derive([]string{"wake-given-back", trigger})
}

// earlierRunOf is the run detail, a [givenBackKey] mark's, names; false for none.
func earlierRunOf(detail string) (steer.EarlierRun, bool) {
	var run steer.EarlierRun
	if detail == "" || json.Unmarshal([]byte(detail), &run) != nil || run.Turn == "" {
		return steer.EarlierRun{}, false
	}
	return run, true
}

// earlierRun is the run that read wake, a message on handle's inbox, before and
// gave it back; the zero value for none. AN ERROR LEAVES THE WAKE QUEUED: filed
// without the fact, the run that reads it could do the work twice.
func (s *runSteers) earlierRun(ctx context.Context, handle, wake string) (steer.EarlierRun, error) {
	if s.completions == nil {
		return steer.EarlierRun{}, nil
	}
	key := givenBackKey(wake)
	by, err := s.completions.WorkedBy(ctx, handle, []string{key})
	if err != nil {
		return steer.EarlierRun{}, fmt.Errorf("engine: reading whether a run gave message %s back: %w", wake, err)
	}
	run, _ := earlierRunOf(by[key])
	return run, nil
}

// answeredWakes is which wakes run's steps read had their answer delivered, by
// id, for the turn's end to mark on the record ([sandbox.EndFacts.Answered]):
// each whose answer a round delivered ([turn.Result.Answered]) no earlier than
// the round that read it, or, for one the round's review read, after that. ONE
// ANSWER COUNTS FOR EVERYBODY WAITING ON ITS SURFACE, as the turn is held to
// one there. A wake left out is given back: it runs again at worst.
func (s *runSteers) answeredWakes(run sandbox.PendingRun, answered []turn.RoundAnswers) []string {
	var out []string
	for _, n := range run.Steer.Notes {
		if !n.IsWake() || n.WakeEnd() != types.JoinDelivered || n.Read == nil || n.Read.Iteration <= 0 {
			continue
		}
		from := n.Read.Iteration
		if n.Read.Phase != string(types.PhaseExecute) {
			from++
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			if !w.HandedBack && slices.ContainsFunc(answered, func(r turn.RoundAnswers) bool {
				return r.Round >= from && slices.ContainsFunc(r.Answers, turn.ParseReply(w.Owes).Equal)
			}) {
				out = append(out, w.ID)
			}
		}
	}
	return out
}

// earlierRunsOf is earlier as a turn on evs is told it: one a run, in evs' order,
// with how many of them it read.
func earlierRunsOf(evs []*events.Event, earlier map[uuid.UUID]steer.EarlierRun) []prompts.EarlierRun {
	var out []prompts.EarlierRun
	at := map[string]int{}
	for _, ev := range evs {
		run, ok := earlier[ev.ID]
		if !ok {
			continue
		}
		i, told := at[run.Turn]
		if !told {
			i = len(out)
			at[run.Turn] = i
			out = append(out, prompts.EarlierRun{Turn: run.Turn, Outcome: run.Outcome, StoppedBy: run.StoppedBy,
				Of: len(evs)})
		}
		out[i].Messages++
	}
	return out
}

// droppedSealBody is the body a copy's seal covers. No omitempty, as
// [wakeSealBody].
type droppedSealBody struct {
	TurnID string          `json:"turn_id"`
	Wake   string          `json:"wake"`
	Event  json.RawMessage `json:"event"`
}

// errNoDroppedSeal is a copy kept or opened by run steers built with no seal.
var errNoDroppedSeal = errors.New("engine: these run steers hold no seal for a dropped delivery")

// keepCopy is [droppedCopies.keepCopy].
func (s *runSteers) keepCopy(ctx context.Context, turnID string, ev *events.Event) error {
	if s.dropped == nil {
		return errNoDroppedSeal
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("engine: encoding dropped delivery %s: %w", ev.ID, err)
	}
	body, err := json.Marshal(droppedSealBody{TurnID: turnID, Wake: ev.ID.String(), Event: raw})
	if err != nil {
		return fmt.Errorf("engine: sealing dropped delivery %s: %w", ev.ID, err)
	}
	_, err = s.store.KeepDropped(ctx, turnID,
		sandbox.DroppedCopy{Wake: ev.ID.String(), Sealed: s.dropped.signer.Seal(body)})
	return err
}

// forgetCopy is [droppedCopies.forgetCopy].
func (s *runSteers) forgetCopy(ctx context.Context, turnID, trigger string) {
	if err := s.store.ForgetDropped(context.WithoutCancel(ctx), turnID, trigger); err != nil {
		log.WarnContext(ctx, "joined_drop_copy_left", "turn_id", turnID, "trigger", trigger, "error", err.Error(),
			"detail", "the message runs as a turn of its own, and runs again if the run ends without answering it")
	}
}

// openCopy is the event c holds, sealed as turnID's copy of c.Wake; an error for
// one that does not open as that.
func (s *runSteers) openCopy(turnID string, c sandbox.DroppedCopy) (*events.Event, error) {
	if s.dropped == nil {
		return nil, errNoDroppedSeal
	}
	raw, verdict := s.dropped.verifier.Open(c.Sealed)
	if verdict != recordseal.Verified {
		return nil, fmt.Errorf("engine: the copy of delivery %s does not verify: %v", c.Wake, verdict)
	}
	var body droppedSealBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("engine: decoding the copy of delivery %s: %w", c.Wake, err)
	}
	if body.TurnID != turnID || body.Wake != c.Wake {
		return nil, fmt.Errorf("engine: the copy of delivery %s was sealed as delivery %q of turn %q", c.Wake,
			body.Wake, body.TurnID)
	}
	var ev events.Event
	if err := json.Unmarshal(body.Event, &ev); err != nil {
		return nil, fmt.Errorf("engine: decoding dropped delivery %s: %w", c.Wake, err)
	}
	return &ev, nil
}

// giveBack gives back every wake a step of run read and its turn did not answer
// ([answeredBy]), in the order this file opens with; but one the run handed back
// already, a meet's message, which its meet settled, and the stopper's own where
// a stop ended the run ([stoppedByWriter]), which ends with it.
//
// AN ERROR FAILS THE ENDING, which is retried: past it the record is deleted and
// nothing else says the message went unanswered. Every step repeated is
// harmless. A row whose end the log already has was given back by the attempt
// that recorded it.
func (s *runSteers) giveBack(ctx context.Context, run sandbox.PendingRun) error {
	if s.completions == nil || len(run.OwedEnd) == 0 && run.EndRecorded {
		return nil
	}
	var end executorkeep.Ending
	if len(run.OwedEnd) > 0 && json.Unmarshal(run.OwedEnd, &end) != nil {
		end = executorkeep.Ending{}
	}
	var back, ended []sandboxWake
	for _, n := range run.Steer.Notes {
		if n.WakeEnd() != types.JoinDelivered {
			continue
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			switch {
			case w.HandedBack || w.InAMeet() || answeredBy(end, w):
			case stoppedByWriter(run, w):
				ended = append(ended, sandboxWake{w, n.For})
			default:
				back = append(back, sandboxWake{w, n.For})
			}
		}
	}
	ident := identityOfRun(run)
	s.reportGivenBack(ctx, run, ident, ended, chatlet.TakenStopped, types.JoinStopped)
	if len(back) == 0 {
		return nil
	}
	detail, err := json.Marshal(steer.EarlierRun{Turn: run.TurnID, Outcome: end.Outcome, StoppedBy: end.StoppedBy})
	if err != nil {
		return fmt.Errorf("engine: encoding how turn %s ended: %w", run.TurnID, err)
	}
	var triggers []string
	for _, b := range back {
		triggers = append(triggers, b.wake.Triggers...)
	}
	by, err := s.markGivenBack(ctx, ident, string(detail), triggers)
	if err != nil {
		return err
	}
	// THE COPIES AFTER THE MARKS, ALWAYS: listed before, one kept in between
	// would go with the record.
	copies, err := s.store.Dropped(ctx, run.TurnID)
	if err != nil {
		return fmt.Errorf("engine: ending turn %s waits to read the deliveries dropped while it ran: %w",
			run.TurnID, err)
	}
	kept := map[string]sandbox.DroppedCopy{}
	for _, c := range copies {
		kept[c.Wake] = c
	}
	for _, b := range back {
		if err := s.publishKept(ctx, run, ident, string(detail), b.wake, kept, by); err != nil {
			return err
		}
	}
	s.reportGivenBack(ctx, run, ident, back, chatlet.TakenHandedBack, types.JoinHandedBack)
	return nil
}

// sandboxWake is a wake and the job it was filed for.
type sandboxWake struct {
	wake steer.Wake
	job  string
}

// stoppedByWriter reports whether w's writer is who stopped run, on the run
// ([sandbox.PendingRun.Stop]) or under its turn's own frame
// ([sandbox.PendingRun.FrameStop]): the same name of the same kind, as both were
// recorded. A stopper that cannot be matched counts as somebody else, whose stop
// ends nobody's message.
func stoppedByWriter(run sandbox.PendingRun, w steer.Wake) bool {
	by, kind := "", ""
	switch {
	case run.Stop != nil:
		by, kind = run.Stop.By, run.Stop.ByKind
	case run.FrameStop != nil:
		by, kind = run.FrameStop.By, run.FrameStop.ByKind
	}
	return w.By != "" && w.By == by && string(w.ByKind) == kind
}

// markGivenBack records, by each of triggers, how the run that read it ended
// and that it is handed back, and answers the hand-back marks as they stand.
func (s *runSteers) markGivenBack(ctx context.Context, ident runIdentity, detail string,
	triggers []string) (map[string]string, error) {

	handle, turnID, at := ident.turn.AgentHandle, ident.turn.TurnID, s.now().UTC()
	keys := make([]string, 0, len(triggers))
	for _, t := range triggers {
		// THE FACTS FIRST: the mark is what lets the message's own turn run.
		if err := s.completions.Record(ctx, handle, givenBackKey(t), detail, at); err != nil {
			return nil, fmt.Errorf("engine: ending turn %s waits to record how it ended for unanswered "+
				"message %s: %w", turnID, t, err)
		}
		if err := s.completions.Record(ctx, handle, handedBackKey(t), turnID, at); err != nil {
			return nil, fmt.Errorf("engine: ending turn %s waits to record unanswered message %s given back: %w",
				turnID, t, err)
		}
		keys = append(keys, handedBackKey(t))
	}
	by, err := s.completions.WorkedBy(ctx, handle, keys)
	if err != nil {
		return nil, fmt.Errorf("engine: ending turn %s waits to read which unanswered messages were given back: %w",
			turnID, err)
	}
	for i, t := range triggers {
		if _, ok := by[keys[i]]; !ok {
			return nil, fmt.Errorf("engine: ending turn %s waits for the ledger to show unanswered message %s "+
				"given back", turnID, t)
		}
	}
	return by, nil
}

// publishKept publishes the copy kept of w's delivery, where there is one, under
// an id of its own ([givenBackID]) marked given back before it goes: the
// message's chat key, which the run's read recorded, would drop it otherwise. A
// copy that does not open is never published. With no copy the delivery is still
// on the inbox, unless by says it was dropped: then nothing is left to run,
// which is said.
func (s *runSteers) publishKept(ctx context.Context, run sandbox.PendingRun, ident runIdentity, detail string,
	w steer.Wake, kept map[string]sandbox.DroppedCopy, by map[string]string) error {

	var ev *events.Event
	why := "no copy of it is beside the run's record"
	if c, ok := kept[w.ID]; ok {
		opened, err := s.openCopy(run.TurnID, c)
		if err != nil {
			why = err.Error()
		}
		ev = opened
	}
	if ev == nil {
		_, copied := kept[w.ID]
		for _, t := range w.Triggers {
			if copied || !wasHandedBack(by, t) {
				log.ErrorContext(ctx, "steer_wake_not_given_back", "turn_id", run.TurnID, "wake_id", w.ID,
					"why", why, "detail", "the run ended without answering a message whose delivery the inbox "+
						"may have dropped, and no turn of its own is started from the copy")
			}
		}
		return nil
	}
	ev.ID = givenBackID(run.TurnID, w.ID)
	if _, err := s.markGivenBack(ctx, ident, detail, []string{ev.ID.String()}); err != nil {
		return err
	}
	if s.pub == nil {
		return nil
	}
	seat, err := uuid.Parse(run.AgentID)
	if err != nil {
		return fmt.Errorf("engine: ending turn %s names no seat id (%q) to give message %s back to: %w", run.TurnID,
			run.AgentID, w.ID, err)
	}
	if err := s.pub.Publish(ctx, topics.AgentInbox(seat), ev); err != nil {
		return fmt.Errorf("engine: ending turn %s waits to publish unanswered message %s again: %w", run.TurnID,
			w.ID, err)
	}
	return nil
}

// reportGivenBack says on each wake's receipt and record what became of it as
// its run ended. Best effort: what runs the message is written already.
func (s *runSteers) reportGivenBack(ctx context.Context, run sandbox.PendingRun, ident runIdentity,
	wakes []sandboxWake, as chatlet.Taken, outcome types.JoinOutcome) {

	if len(wakes) == 0 {
		return
	}
	took := tookWakes{turn: run.TurnID, as: as}
	for _, b := range wakes {
		took.wakes = append(took.wakes, b.wake)
	}
	if s.handedOver != nil {
		s.handedOver(context.WithoutCancel(ctx), ident.turn.AgentHandle, took)
	}
	for _, b := range wakes {
		if err := s.publishJoined(ctx, ident, b.wake, b.job, outcome, nil, run.Ending.At); err != nil {
			log.WarnContext(ctx, "steer_wake_end_unrecorded", "turn_id", run.TurnID, "wake_id", b.wake.ID,
				"outcome", string(outcome), "error", err.Error(),
				"detail", "the run ended without answering the message, and no record says what became of it")
		}
	}
}
