package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/keyring"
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
// THE COPIES' PART DECIDES WHICH OF THE TWO RUNS. The drop keeps its copy, then
// marks ([Dispatcher.dropJoined]); the ending marks, then takes the copies in one
// write that closes the part, whatever the marks answered. A copy taken is what
// runs, and its delivery is dropped; one the drop took back first is not, and the
// delivery runs. A mark alone would lose the message whose drop's mark expired
// ([coord.LedgerRetention]) while the run was parked.

// droppedCopies keeps the copies a dispatch leaves beside a run's record.
type droppedCopies interface {
	// keepCopy keeps ev, about to be dropped as joined to turnID's run. Nil
	// where that run has no record left or its ending took the copies already:
	// everything it gives back is marked by then, which the drop's own mark
	// meets.
	keepCopy(ctx context.Context, turnID string, ev *events.Event) error

	// forgetCopy removes the copy of trigger, not dropped after all, and reports
	// whether the run's ending took it first, and so publishes it or gives it up,
	// which the ledger says ([handedBackWorkedKey]). False where the store does not
	// answer: the message runs twice at worst.
	forgetCopy(ctx context.Context, turnID, trigger string) (taken bool)

	// keepTaken keeps a copy of ev, which a run of handle's seat gave back, beside
	// the run that read it since and waits for a person ([leftToPerson]), and reports
	// whether there is one: that run answers ev, or its ending gives the copy back.
	keepTaken(ctx context.Context, handle string, ev *events.Event) (bool, error)
}

var _ droppedCopies = (*runSteers)(nil)

// givenBackNamespace derives the id a dropped delivery's copy is published
// under, from the turn and the wake, so an ending retried publishes one message.
var givenBackNamespace = uuid.MustParse("5b0e7c14-93d2-5f68-a1c7-4d8e2f6b9a03")

// givenBackID is the id of the copy of wake turnID's ending publishes.
func givenBackID(turnID, wake string) uuid.UUID {
	return uuid.NewSHA1(givenBackNamespace, []byte(turnID+"/"+wake))
}

// givenBackKey is the completion-ledger key whose detail says which runs read
// trigger's delivery and gave it back ([earlierRunsIn]), by the run after, the
// last to give it back before, "" for none: the ledger is create-only, so each
// run's fact has a key of its own, which the one before leads to.
func givenBackKey(trigger, after string) string {
	parts := []string{"wake-given-back", trigger}
	if after != "" {
		parts = append(parts, after)
	}
	return workkey.Derive(parts)
}

// earlierRunsIn is the runs detail, a [givenBackKey] mark's, names; nil for none.
func earlierRunsIn(detail string) []steer.EarlierRun {
	var runs []steer.EarlierRun
	if detail == "" || json.Unmarshal([]byte(detail), &runs) != nil ||
		slices.ContainsFunc(runs, func(r steer.EarlierRun) bool { return r.Turn == "" }) {
		return nil
	}
	return runs
}

// withEarlierRun is known, what a message's reader was told of the runs before it,
// followed by run, which gives it back: THE FIRST AND THE LAST, the two that say
// when the work may have started and what was done to it since.
func withEarlierRun(known []steer.EarlierRun, run steer.EarlierRun) []steer.EarlierRun {
	if len(known) == 0 {
		return []steer.EarlierRun{run}
	}
	return []steer.EarlierRun{known[0], run}
}

// lastTurn is the last of runs' turn, "" for none.
func lastTurn(runs []steer.EarlierRun) string {
	if len(runs) == 0 {
		return ""
	}
	return runs[len(runs)-1].Turn
}

// givenBackBy is the runs that read trigger, a message on handle's inbox, and gave
// it back, from first, the first one's mark, on to the last. With an error, those
// read before it.
func givenBackBy(ctx context.Context, completions ledgerstore.Completions, handle, trigger,
	first string) ([]steer.EarlierRun, error) {

	runs := earlierRunsIn(first)
	for len(runs) > 0 {
		key := givenBackKey(trigger, lastTurn(runs))
		by, err := completions.WorkedBy(ctx, handle, []string{key})
		if err != nil {
			return runs, fmt.Errorf("engine: reading which runs gave message %s back: %w", trigger, err)
		}
		next := earlierRunsIn(by[key])
		if len(next) == 0 || lastTurn(next) == lastTurn(runs) {
			break
		}
		runs = next
	}
	return runs, nil
}

// earlierRuns is [givenBackBy] of wake, a message on handle's inbox. AN ERROR
// LEAVES THE WAKE QUEUED: filed without the facts, the run that reads it could do
// the work twice.
func (s *runSteers) earlierRuns(ctx context.Context, handle, wake string) ([]steer.EarlierRun, error) {
	if s.completions == nil {
		return nil, nil
	}
	key := givenBackKey(wake, "")
	by, err := s.completions.WorkedBy(ctx, handle, []string{key})
	if err != nil {
		return nil, fmt.Errorf("engine: reading whether a run gave message %s back: %w", wake, err)
	}
	return givenBackBy(ctx, s.completions, handle, wake, by[key])
}

// answeredWakes is which wakes run's steps read had their answer delivered, by
// id, for the turn's end to mark on the record ([sandbox.EndFacts.Answered]):
// each whose answer a round delivered ([turn.Result.Answered]) after a step read
// it ([answeredSince]). ONE ANSWER COUNTS FOR EVERYBODY WAITING ON ITS SURFACE,
// as the turn is held to one there. A wake left out is given back: it runs again
// at worst.
func (s *runSteers) answeredWakes(run sandbox.PendingRun, answered []turn.RoundAnswers) []string {
	var out []string
	for _, n := range run.Steer.Notes {
		if !n.IsWake() || n.WakeEnd() != types.JoinDelivered || n.Read == nil || n.Read.Iteration <= 0 {
			continue
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			if !w.HandedBack && answeredSince(answered, turn.ParseReply(w.Owes), *n.Read) {
				out = append(out, w.ID)
			}
		}
	}
	return out
}

// answeredSince reports whether answered holds owes delivered after read: by a call
// a later round than read's made itself ([turn.GivenAnswer.Own]), or by a call of
// READ'S OWN ROUND, or one that may be, that the model wrote with the message in
// front of it: after the request that first carried it went out
// ([sandbox.NoteRead.Seen]), as the job's session tells, never the serve or its
// confirmation, which a call of the step in flight may follow or the answer precede.
// Where either time is not known ([ledger.Call.Written]), or TWO PROCESSES' CLOCKS
// DATED THEM, as where the seat moved in between, it counts for nothing: twice at
// worst, never lost. A round is a whole job, so what it posted first answers nothing
// it read later. A message the round's review read is answered by a later round
// alone, the review posting nothing.
func answeredSince(answered []turn.RoundAnswers, owes turn.Reply, read sandbox.NoteRead) bool {
	return slices.ContainsFunc(answered, func(r turn.RoundAnswers) bool {
		if r.Round < read.Iteration || r.Round == read.Iteration && read.Phase != string(types.PhaseExecute) {
			return false
		}
		return slices.ContainsFunc(r.Answers, func(a turn.GivenAnswer) bool {
			return a.Reply.Equal(owes) &&
				(r.Round > read.Iteration && a.Own || slices.ContainsFunc(a.Written, func(at incarnation.Instant) bool {
					return at.After(read.SeenAt())
				}))
		})
	})
}

// earlierRunsOf is earlier as a turn on evs is told it: one a run, in evs' order,
// with how many of them it read.
func earlierRunsOf(evs []*events.Event, earlier map[uuid.UUID][]steer.EarlierRun) []prompts.EarlierRun {
	var out []prompts.EarlierRun
	at := map[string]int{}
	for _, ev := range evs {
		for _, run := range earlier[ev.ID] {
			i, told := at[run.Turn]
			if !told {
				i = len(out)
				at[run.Turn] = i
				out = append(out, prompts.EarlierRun{Turn: run.Turn, Outcome: run.Outcome, StoppedBy: run.StoppedBy,
					GaveTo: run.GaveTo, Of: len(evs)})
			}
			out[i].Messages++
		}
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

// errWakeKeyUnknown is a message, or its copy, sealed under a key this node does
// not hold: nothing says it was forged.
var errWakeKeyUnknown = errors.New("sealed under a key this node does not hold; " + keyring.Shut)

// lostKeyWait is how long a run's ending waits for a key this node does not hold
// before it ends without the messages sealed under it, each marked given back unread:
// its delivery runs where the inbox still holds it, and one dropped is lost, said at
// ERROR. Nothing else ends its retries, and THE SEAT'S WHOLE INBOX WAITS behind
// an ending not made ([sandbox.Coordinator]). FIFTEEN MINUTES: what a retry can
// catch is a rolling restart or the seat's move reaching a node with the key,
// which take minutes; a key nobody configured is not worth a deaf seat.
const lostKeyWait = 15 * time.Minute

// sealedCopy is ev as a copy beside turnID's record holds it.
func (s *runSteers) sealedCopy(turnID string, ev *events.Event) (sandbox.DroppedCopy, error) {
	if s.dropped == nil {
		return sandbox.DroppedCopy{}, errNoDroppedSeal
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return sandbox.DroppedCopy{}, fmt.Errorf("engine: encoding dropped delivery %s: %w", ev.ID, err)
	}
	body, err := json.Marshal(droppedSealBody{TurnID: turnID, Wake: ev.ID.String(), Event: raw})
	if err != nil {
		return sandbox.DroppedCopy{}, fmt.Errorf("engine: sealing dropped delivery %s: %w", ev.ID, err)
	}
	return sandbox.DroppedCopy{Wake: ev.ID.String(), Sealed: s.dropped.signer.Seal(body)}, nil
}

// keepCopy is [droppedCopies.keepCopy].
func (s *runSteers) keepCopy(ctx context.Context, turnID string, ev *events.Event) error {
	c, err := s.sealedCopy(turnID, ev)
	if err == nil {
		_, err = s.store.KeepDropped(ctx, turnID, c)
	}
	return err
}

// keepTaken is [droppedCopies.keepTaken]. False where that run's ending took its
// copies already, which then gave ev back unread by anybody else.
func (s *runSteers) keepTaken(ctx context.Context, handle string, ev *events.Event) (bool, error) {
	runs, err := s.store.ListActiveForSeat(ctx, handle)
	if err != nil {
		return false, fmt.Errorf("engine: reading %s's runs: %w", handle, err)
	}
	at := slices.IndexFunc(runs, func(run sandbox.PendingRun) bool {
		return leftToPerson(run) && run.ReadWake(ev.ID.String())
	})
	if at < 0 {
		return false, nil
	}
	c, err := s.sealedCopy(runs[at].TurnID, ev)
	if err != nil {
		return false, err
	}
	return s.store.KeepDropped(ctx, runs[at].TurnID, c)
}

// forgetCopy is [droppedCopies.forgetCopy]. Whether this node can open a copy the
// ending took says nothing of the ending's node, whose keys may differ.
func (s *runSteers) forgetCopy(ctx context.Context, turnID, trigger string) bool {
	_, taken, err := s.store.ForgetDropped(context.WithoutCancel(ctx), turnID, trigger)
	if err != nil {
		log.WarnContext(ctx, "joined_drop_copy_left", "turn_id", turnID, "trigger", trigger, "error", err.Error(),
			"detail", "the message runs as a turn of its own, and runs again if the run ends without answering it")
		return false
	}
	return taken
}

// openCopy is the event c holds, sealed as turnID's copy of c.Wake; an error for
// one that does not open as that.
func (s *runSteers) openCopy(turnID string, c sandbox.DroppedCopy) (*events.Event, error) {
	if s.dropped == nil {
		return nil, errNoDroppedSeal
	}
	raw, verdict := s.dropped.verifier.Open(c.Sealed)
	switch verdict {
	case recordseal.Verified:
	case recordseal.KeyUnknown:
		return nil, fmt.Errorf("engine: the copy of delivery %s is %w", c.Wake, errWakeKeyUnknown)
	default:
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

// owedEnding is the end run's row owes the log, zero where it owes none this
// build reads.
func owedEnding(run sandbox.PendingRun) executorkeep.Ending {
	var end executorkeep.Ending
	if len(run.OwedEnd) == 0 || json.Unmarshal(run.OwedEnd, &end) != nil {
		return executorkeep.Ending{}
	}
	return end
}

// unanswered is every wake a step of run read and its turn, ended as end, did not
// answer ([answeredBy]): the ones its ending gives back, and the stopper's own,
// which end with it ([runSteers.giveBack]).
func (s *runSteers) unanswered(run sandbox.PendingRun, end executorkeep.Ending) (back, ended []sandboxWake) {
	for _, n := range run.Steer.Notes {
		if n.WakeEnd() != types.JoinDelivered {
			continue
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			switch {
			case w.HandedBack || w.InAMeet() || answeredBy(end, w):
			case stoppedByWriter(run, w):
				ended = append(ended, sandboxWake{wake: w, job: n.For})
			default:
				back = append(back, sandboxWake{wake: w, job: n.For})
			}
		}
	}
	return back, ended
}

// givesBack reports whether a message waits on run's ending
// ([sandbox.CoordinatorOptions.GivesBack]), as [runSteers.giveBack] will judge:
// one it gives back, what started it where it gives its work away, or one it waits to
// open. False on an engine that hands its runs nothing.
func (s *runSteers) givesBack(run sandbox.PendingRun) bool {
	if s == nil || s.gaveBack(run) {
		return false
	}
	end := owedEnding(run)
	back, _ := s.unanswered(run, end)
	return len(back) > 0 || end.HandedTo != "" || len(s.lockedWakes(run)) > 0
}

// gaveBack reports whether run's ending has no message to give back: nothing
// here records one, or the log has the turn's end, recorded by the attempt that
// gave them.
func (s *runSteers) gaveBack(run sandbox.PendingRun) bool {
	return s.completions == nil || len(run.OwedEnd) == 0 && run.EndRecorded
}

// lockedWakes is every wake a step of run read, not marked answered or handed
// back, that is sealed under a key this node does not hold.
func (s *runSteers) lockedWakes(run sandbox.PendingRun) []sandbox.SealedWake {
	if s.wake == nil {
		return nil
	}
	var out []sandbox.SealedWake
	for _, n := range run.Steer.Notes {
		if !n.IsWake() || n.WakeEnd() != types.JoinDelivered {
			continue
		}
		for _, w := range n.Wake.Wakes {
			if w.HandedBack != nil || w.Answered {
				continue
			}
			if _, verdict := s.wake.verifier.Open(w.Sealed); verdict == recordseal.KeyUnknown {
				out = append(out, w)
			}
		}
	}
	return out
}

// giveBack gives back every wake a step of run read and its turn did not answer
// ([answeredBy]), in the order this file opens with; but one the run handed back
// already, a meet's message, which its meet settled, and the stopper's own where
// a stop ended the run ([stoppedByWriter]), which ends with it, and with every
// turn an earlier run's hand-back left it ([runSteers.settleHandedBack]). A turn that
// gave its work to another run gives back what started it too, and each names that
// run (workhandover.go).
//
// AN ERROR FAILS THE ENDING, which is retried: past it the record is deleted and
// nothing else says the message went unanswered. Every step repeated is
// harmless.
func (s *runSteers) giveBack(ctx context.Context, run sandbox.PendingRun) error {
	if s.gaveBack(run) {
		return nil
	}
	end := owedEnding(run)
	this := steer.EarlierRun{Turn: run.TurnID, Outcome: end.Outcome, StoppedBy: end.StoppedBy,
		GaveTo: end.HandedTo}
	if err := s.awaitWakeKeys(ctx, run, this); err != nil {
		return err
	}
	back, ended := s.unanswered(run, end)
	start, err := s.startGiven(ctx, run, end)
	if err != nil {
		return fmt.Errorf("engine: ending turn %s, which gave its work to %s: %w", run.TurnID, end.HandedTo, err)
	}
	// WHAT STARTED IT FIRST, as it came: the rest is about that.
	back = append(start, back...)
	ident := identityOfRun(run)
	if err = s.settleHandedBack(ctx, ident, triggersOf(ended)); err != nil {
		return fmt.Errorf("engine: ending turn %s, whose stop ends its writer's own messages: %w", run.TurnID, err)
	}
	s.reportGivenBack(ctx, run, ident, ended, chatlet.TakenStopped, types.JoinStopped)
	if len(back) == 0 {
		return nil
	}
	var marks []givenBackMark
	ids := make([]string, 0, len(back))
	for _, b := range back {
		ids = append(ids, b.wake.ID)
		for _, t := range b.wake.Triggers {
			marks = append(marks, givenBackMark{trigger: t, after: lastTurn(b.wake.Earlier),
				runs: withEarlierRun(b.wake.Earlier, this)})
		}
	}
	by, err := s.markGivenBack(ctx, ident, marks)
	if err != nil {
		return err
	}
	// THE COPIES AFTER THE MARKS, ALWAYS: taken before, one kept in between
	// would go with the record.
	copies, err := s.store.TakeDropped(ctx, run.TurnID, ids)
	if err != nil {
		return fmt.Errorf("engine: ending turn %s waits to take the deliveries dropped while it ran: %w",
			run.TurnID, err)
	}
	kept := map[string]sandbox.DroppedCopy{}
	for _, c := range copies {
		kept[c.Wake] = c
	}
	// BEFORE A COPY IS PUBLISHED, which has the seat's inbox read again.
	if end.HandedTo != "" && s.gaveOver != nil {
		s.gaveOver(run.AgentHandle, end.HandedTo, conversationsOf(back))
	}
	var given []sandboxWake
	for _, b := range back {
		runs, err := s.publishKept(ctx, run, ident, this, b, kept, by)
		if err != nil {
			return err
		}
		if runs {
			given = append(given, b)
		}
	}
	// WHAT STARTED IT NEVER JOINED IT, so no record of a join says how it ended.
	given = slices.DeleteFunc(given, func(b sandboxWake) bool { return b.start })
	s.reportGivenBack(ctx, run, ident, given, chatlet.TakenHandedBack, types.JoinHandedBack)
	return nil
}

// conversationsOf is each conversation wakes were written in, once.
func conversationsOf(wakes []sandboxWake) []string {
	var out []string
	for _, w := range wakes {
		if c := w.wake.Conversation; c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// awaitWakeKeys fails run's ending while a message a step of it read is sealed
// under a key this node does not hold, since whether it was answered, and whose it
// is, cannot be read; and once [lostKeyWait] is past gives each up. ITS ID IS IN THE
// CLEAR, so each given up is marked handed back, by this run's words: a delivery of
// it still on the inbox runs, answered or its stopper's own though it may be, and
// one the inbox dropped is lost.
func (s *runSteers) awaitWakeKeys(ctx context.Context, run sandbox.PendingRun, this steer.EarlierRun) error {
	var waits []string
	var lost []givenBackMark
	for _, w := range s.lockedWakes(run) {
		if s.awaitsKey(ctx, run, w.ID, w.Sealed, s.wake.verifier.KeyIDs()) {
			waits = append(waits, w.ID)
			continue
		}
		lost = append(lost, givenBackMark{trigger: w.ID, runs: []steer.EarlierRun{this}})
	}
	// AFTER ALL OF THEM, so each names the key it waits for.
	if len(waits) > 0 {
		return fmt.Errorf("engine: ending turn %s waits to read messages %s, %w", run.TurnID,
			strings.Join(waits, ", "), errWakeKeyUnknown)
	}
	if len(lost) == 0 {
		return nil
	}
	by, err := s.markGivenBack(ctx, identityOfRun(run), lost)
	if err != nil {
		return err
	}
	for _, m := range lost {
		if !wasHandedBack(by, m.trigger) {
			s.notGivenBack(ctx, run, m.trigger, errWakeKeyUnknown.Error())
			continue
		}
		s.warnOnce(run.TurnID, "ended:"+m.trigger, func() {
			log.WarnContext(ctx, "steer_wake_given_back_unread", "turn_id", run.TurnID, "wake_id", m.trigger,
				"detail", "the run ended and a message it read is "+errWakeKeyUnknown.Error()+"; its delivery, "+
					"still on the inbox, runs as a turn of its own whether or not the run answered it")
		})
	}
	return nil
}

// awaitsKey reports whether run's ending still waits for the key sealed, message
// wake or its copy, names, which is none of held, and says once that it does:
// [lostKeyWait] from when the ending was decided, or from the end of the harness's
// passes it waited for, before which it asked for no key.
func (s *runSteers) awaitsKey(ctx context.Context, run sandbox.PendingRun, wake string, sealed []byte,
	held []string) bool {

	from := run.Ending.At
	if p := run.JobPasses(); p != nil && p.CollectedAt.After(from) {
		from = p.CollectedAt
	}
	until := from.Add(lostKeyWait)
	if !s.now().Before(until) {
		return false
	}
	s.warnOnce(run.TurnID, "ending:"+wake, func() {
		log.WarnContext(ctx, "run_ending_key_unknown", "turn_id", run.TurnID, "agent", run.AgentHandle,
			"wake_id", wake, "key", recordseal.ClaimedKeyID(sealed), "held_keys", held,
			"until", until.UTC().Format(time.RFC3339),
			"detail", "the run ended and a message it read is sealed under a key this node does not hold, so "+
				"the ending waits and the seat's other messages wait behind it, until the message is given up; "+
				keyring.Shut)
	})
	return true
}

// notGivenBack says, once however often the ending is retried, that run ended
// without answering wake and that nothing runs it.
func (s *runSteers) notGivenBack(ctx context.Context, run sandbox.PendingRun, wake, why string) {
	s.warnOnce(run.TurnID, "ended:"+wake, func() {
		log.ErrorContext(ctx, "steer_wake_not_given_back", "turn_id", run.TurnID, "wake_id", wake, "why", why,
			"detail", "the run ended without answering a message whose delivery the inbox may have dropped, and "+
				"no turn of its own is started from the copy")
	})
}

// sandboxWake is a wake and the job it was filed for; start is one that started the
// run instead, its delivery acknowledged as the turn parked.
type sandboxWake struct {
	wake  steer.Wake
	job   string
	start bool
}

// triggersOf is every delivery wakes stand for.
func triggersOf(wakes []sandboxWake) []string {
	var out []string
	for _, w := range wakes {
		out = append(out, w.wake.Triggers...)
	}
	return out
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

// givenBackMark is what an ending records of one delivery it gives back: runs, by
// the key after leads to ([givenBackKey]).
type givenBackMark struct {
	trigger, after string
	runs           []steer.EarlierRun
}

// markGivenBack records each of marks and that its delivery is handed back, and
// answers the hand-back marks as they stand.
func (s *runSteers) markGivenBack(ctx context.Context, ident runIdentity,
	marks []givenBackMark) (map[string]string, error) {

	handle, turnID, at := ident.turn.AgentHandle, ident.turn.TurnID, s.now().UTC()
	keys := make([]string, 0, len(marks))
	for _, m := range marks {
		// THE FACTS FIRST: the mark is what lets the message's own turn run.
		if err := s.recordGivenBack(ctx, handle, turnID, m, at); err != nil {
			return nil, fmt.Errorf("engine: ending turn %s waits to record how it ended for unanswered "+
				"message %s: %w", turnID, m.trigger, err)
		}
		if err := s.completions.Record(ctx, handle, handedBackKey(m.trigger), turnID, at); err != nil {
			return nil, fmt.Errorf("engine: ending turn %s waits to record unanswered message %s given back: %w",
				turnID, m.trigger, err)
		}
		keys = append(keys, handedBackKey(m.trigger))
	}
	by, err := s.completions.WorkedBy(ctx, handle, keys)
	if err != nil {
		return nil, fmt.Errorf("engine: ending turn %s waits to read which unanswered messages were given back: %w",
			turnID, err)
	}
	for i, m := range marks {
		if _, ok := by[keys[i]]; !ok {
			return nil, fmt.Errorf("engine: ending turn %s waits for the ledger to show unanswered message %s "+
				"given back", turnID, m.trigger)
		}
	}
	return by, nil
}

// recordGivenBack records m's runs, turnID's the last of them, under the key they
// lead to, or past what another run that read the message recorded there first: the
// ledger keeps the first write of a key, and this run is told of all the same.
func (s *runSteers) recordGivenBack(ctx context.Context, handle, turnID string, m givenBackMark,
	at time.Time) error {

	for {
		detail, err := json.Marshal(m.runs)
		if err != nil {
			return err
		}
		key := givenBackKey(m.trigger, m.after)
		if err = s.completions.Record(ctx, handle, key, string(detail), at); err != nil {
			return err
		}
		by, err := s.completions.WorkedBy(ctx, handle, []string{key})
		if err != nil {
			return err
		}
		stands := earlierRunsIn(by[key])
		if last := lastTurn(stands); last == "" || last == turnID || last == m.after {
			return nil
		}
		m.after, m.runs = lastTurn(stands), withEarlierRun(stands, m.runs[len(m.runs)-1])
	}
}

// publishKept publishes the copy the ending took of b's delivery, where there is
// one, under an id of its own ([givenBackID]), and reports whether a turn is left
// to run it: from that copy, or from the delivery still on the inbox where there is
// none and by does not say it was dropped, as none is of what started the run. What is
// left with neither is said, never reported given back: a copy that does not open is
// never published.
//
// BEFORE THE COPY GOES IT IS MARKED given back, since the message's chat key,
// which the run's read recorded, would drop it; and the delivery it stands for is
// marked worked ([handedBackWorkedKey]), so one redelivered runs nothing beside it.
func (s *runSteers) publishKept(ctx context.Context, run sandbox.PendingRun, ident runIdentity,
	this steer.EarlierRun, b sandboxWake, kept map[string]sandbox.DroppedCopy, by map[string]string) (bool, error) {

	w := b.wake
	c, copied := kept[w.ID]
	if !copied {
		if !b.start && !slices.ContainsFunc(w.Triggers, func(t string) bool { return !wasHandedBack(by, t) }) {
			return true, nil
		}
		s.notGivenBack(ctx, run, w.ID, "no copy of it is beside the run's record")
		return false, nil
	}
	ev, err := s.openCopy(run.TurnID, c)
	switch {
	case errors.Is(err, errWakeKeyUnknown) && s.awaitsKey(ctx, run, w.ID, c.Sealed, s.dropped.verifier.KeyIDs()):
		return false, fmt.Errorf("engine: ending turn %s waits to publish unanswered message %s again: %w",
			run.TurnID, w.ID, err)
	case err != nil:
		s.notGivenBack(ctx, run, w.ID, err.Error())
		return false, nil
	}
	seat, err := uuid.Parse(run.AgentID)
	if err != nil {
		s.notGivenBack(ctx, run, w.ID, fmt.Sprintf("the run's record names %q for its seat, which is none to "+
			"give it back to: %v", run.AgentID, err))
		return false, nil
	}
	ev.ID = givenBackID(run.TurnID, w.ID)
	if _, err := s.markGivenBack(ctx, ident, []givenBackMark{{trigger: ev.ID.String(),
		runs: withEarlierRun(w.Earlier, this)}}); err != nil {
		return false, err
	}
	for _, t := range w.Triggers {
		if err := s.completions.Record(ctx, ident.turn.AgentHandle, handedBackWorkedKey(t), run.TurnID,
			s.now().UTC()); err != nil {
			return false, fmt.Errorf("engine: ending turn %s waits to record that its copy of message %s runs in "+
				"its delivery's place: %w", run.TurnID, w.ID, err)
		}
	}
	if s.intakes != nil {
		s.intakes.copied(ident.turn.AgentHandle, w.ID, ev.ID.String())
	}
	if err := s.pub.Publish(ctx, topics.AgentInbox(seat), ev); err != nil {
		return false, fmt.Errorf("engine: ending turn %s waits to publish unanswered message %s again: %w",
			run.TurnID, w.ID, err)
	}
	return true, nil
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
