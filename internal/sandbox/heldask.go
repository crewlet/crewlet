package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A PERSON'S QUESTION ASKED WHILE THE RUN IS HELD is put at once, its answer
// the running job's next turn (ADR-0213). PUT ONCE, ACROSS ENGINES: a claim
// ([PendingStore.ClaimPut]), a publish keyed by the job, a mark
// ([PendingStore.MarkPut]); one engine stopping between them leaves the claim
// to whichever hears the box next, whose publish the key makes the same one.
// ANSWERED IN ONE WRITE ([PendingStore.RecordAnswer]), whose status decides
// between the held job and the parked run, so no answer is both; its words
// are sealed in [PendingRun.Answer] alone. The hold says it ([WhyAnswered]);
// a run that ends before its agent was given it is resumed on it
// ([PendingRun.HeldAnswerUntaken]), and one whose agent was is not
// ([PendingStore.TakeHeldAnswer]).

// HeldPut is what a claim found of a held job's question.
type HeldPut string

// What [PendingStore.ClaimPut] found.
const (
	// HeldPutClaimed: the question is this caller's to put, or was claimed
	// and never put, which any engine finishes.
	HeldPutClaimed HeldPut = "claimed"
	// HeldPutDone: it was put already.
	HeldPutDone HeldPut = "put"
	// HeldPutNone: the row holds no such job running with a person's question
	// unanswered, so there is nothing to put.
	HeldPutNone HeldPut = "none"
)

// heldAskOpen reports whether run's job launch is running with a person's
// question unanswered, its hold not ended: what a put needs.
func heldAskOpen(run *PendingRun, launch string) bool {
	return heldAskStands(run, launch) && run.JobHold().Ended == ""
}

// heldAskStands is [heldAskOpen] or a hold the question itself ended
// ([WhyAsked]): until the job's collection parks the run, a reply is still the
// question's answer, which that collection resumes it on (ADR-0213).
func heldAskStands(run *PendingRun, launch string) bool {
	h := run.JobHold()
	return launch != "" && run.LaunchID == launch &&
		(run.Status == StatusLaunching || run.Status == StatusRunning) &&
		h.personAsked() && (h.Ended == "" || h.Ended == WhyAsked) && run.Answer == nil
}

// ClaimPut claims putting job launch's question to its audience while the run
// is held. See the contract on [PendingStore].
func (s *CoordStore) ClaimPut(ctx context.Context, turnID, launch string) (HeldPut, error) {
	now, err := s.RunsNow(ctx)
	if err != nil {
		return "", fmt.Errorf("sandbox: reading the clock run %s's question is put by: %w", turnID, err)
	}
	found := HeldPutNone
	_, _, err = s.mutateLive(ctx, turnID, func(run *PendingRun) bool {
		found = HeldPutNone
		if !heldAskOpen(run, launch) {
			return false
		}
		hold := run.JobHold()
		if hold.Put {
			found = HeldPutDone
			return false
		}
		found = HeldPutClaimed
		if !hold.PutAt.IsZero() {
			return false
		}
		hold.PutAt = coord.StoredOn[coord.InRuns](now.Shown())
		run.Hold = &hold
		return true
	})
	if errors.Is(err, ErrRunEnding) {
		return HeldPutNone, nil
	}
	return found, err
}

// MarkPut records job launch's question as put, to answerers, asked at
// askedAt. See the contract on [PendingStore].
func (s *CoordStore) MarkPut(ctx context.Context, turnID, launch string, answerers Audience, askedAt time.Time,
) (bool, error) {
	if askedAt.IsZero() {
		return false, fmt.Errorf("sandbox: putting run %s's question with no instant it was asked at", turnID)
	}
	_, won, err := s.mutateLive(ctx, turnID, func(run *PendingRun) bool {
		hold := run.JobHold()
		if !heldAskOpen(run, launch) || hold.Put || hold.PutAt.IsZero() {
			return false
		}
		// THE AUDIENCE A PARK WRITES, bounded as it bounds it ([CoordStore.MarkAwaiting]).
		run.AudienceHandles = slices.Clone(answerers.Handles[:min(len(answerers.Handles), MaxAudienceHandles)])
		run.AudienceFallback = answerers.Fallback
		run.AskedAt = askedAt
		hold.Put = true
		run.Hold = &hold
		return true
	})
	if errors.Is(err, ErrRunEnding) {
		return false, nil
	}
	return won, err
}

// AwaitsHeldAnswer reports whether job launch is held with its question put
// and open, so an answer is the job's ([PendingStore.RecordAnswer]).
func (r PendingRun) AwaitsHeldAnswer(launch string) bool {
	return heldAskStands(&r, launch) && r.JobHold().Put && r.Ending == nil
}

// AnswerHeldReply is [Coordinator.TryResumeFromAnswer] for a delivery the
// seat's held inbox holds while a run holds the seat: offered to a run held
// with its question put alone, never to a parked one, which takes its answers
// once the seat is free, as it always has.
func (c *Coordinator) AnswerHeldReply(ctx context.Context, handle string, reply Reply) (AnswerDisposition, error) {
	reply.heldOnly = true
	return c.TryResumeFromAnswer(ctx, handle, reply)
}

// takeHeldAnswer closes the question of a run whose box took the answer it was
// given while held ([RunHold.AnswerTaken]): the answer is spent at at, so no
// ending hands the person's words back to the seat, and the run parks on
// nothing.
func (r *PendingRun) takeHeldAnswer(at time.Time) {
	if !r.JobHold().AnswerTaken || r.Answer == nil || r.Answer.Taken() {
		return
	}
	answer := *r.Answer
	answer.TakenAt = at
	r.Answer = &answer
	r.Question, r.QuestionContext, r.Decision, r.Audience, r.HarnessPrompt = "", "", nil, "", nil
	r.Questions, r.WaitsFor, r.MeetWait, r.AudienceHandles, r.AudienceFallback = nil, nil, nil, nil, false
	r.MeetBeside = nil
}

// TakeHeldAnswer records that the agent of the job a claim collects was given
// the answer recorded while its run was held. See the contract on [PendingStore].
func (s *CoordStore) TakeHeldAnswer(ctx context.Context, turnID, launch string, fence Fence) (bool, error) {
	_, won, err := s.mutate(ctx, turnID, func(run *PendingRun) bool {
		if run.Status != StatusResumed || run.LaunchID != launch || superseded(*run, fence) ||
			!run.heldAnswerSaid() {
			return false
		}
		run.takeGivenAnswer(s.clock())
		return true
	})
	return won, err
}

// WithdrawQuestion clears what job launch asked that its ending withdrew. See
// the contract on [PendingStore].
func (s *CoordStore) WithdrawQuestion(ctx context.Context, turnID, launch string, fence Fence,
	atDeadline bool,
) (bool, error) {
	_, won, err := s.mutate(ctx, turnID, func(run *PendingRun) bool {
		if run.Status != StatusResumed || run.LaunchID != launch || superseded(*run, fence) ||
			!run.asksAnything() {
			return false
		}
		run.withdrawQuestion(atDeadline)
		return true
	})
	return won, err
}

// asksAnything reports whether the run holds anything a park would wait on.
func (r PendingRun) asksAnything() bool {
	return r.asked() || r.HeldCall != nil || r.WaitsFor != nil || r.MeetWait != nil || len(r.ParkedCalls) > 0
}

// withdrawQuestion clears what the run asks ([withoutQuestion]), marking its
// question withdrawn ([RunHold.Withdrawn]) and, atDeadline, its job ended at its
// turn's deadline.
func (r *PendingRun) withdrawQuestion(atDeadline bool) {
	if r.Question != "" {
		h := r.JobHold()
		h.Launch, h.Withdrawn = r.LaunchID, r.Question
		r.Hold = &h
	}
	*r = withoutQuestion(*r)
	r.Launch.EndedAtDeadline = r.Launch.EndedAtDeadline || atDeadline
}

// withdrawAsked records, under run's collecting claim, that the engine's ending
// (end) withdrew what its job asked ([keepsQuestion]), on the row and on run.
// DECIDED FIRST, then announced: a question put to a person while held and
// never answered is announced withdrawn ([types.AnswerWithdrawn]) by every
// collection that finds it marked, under one identity ([withdrawnRecord]), so a
// collection retried after a publish that failed says it once, and none says it
// of a question a write never withdrew. A claim that no longer stands, and a
// publish that failed ([errAnnounceUnsent]), are the error: the completion is
// retried. At no end (a job that finished itself) only a mark is announced.
func (c *Coordinator) withdrawAsked(ctx context.Context, run PendingRun, end engineEnd) (PendingRun, error) {
	if run.asksAnything() && end != endNone {
		atDeadline := end == endDeadline
		won, err := c.pending.WithdrawQuestion(ctx, run.TurnID, run.LaunchID, fenceOf(run), atDeadline)
		switch {
		case err != nil:
			return run, fmt.Errorf("sandbox: withdrawing what run %s asked as it ended: %w", run.TurnID,
				storeSilent(ctx, err))
		case !won:
			return run, fmt.Errorf("sandbox: withdrawing what run %s asked as it ended: the claim collecting "+
				"it no longer holds the run", run.TurnID)
		}
		run.withdrawQuestion(atDeadline)
	}
	return run, c.announceWithdrawn(ctx, run)
}

// announceWithdrawn tells the person a question run's collection withdrew
// ([RunHold.Withdrawn]) is withdrawn, under the withdrawal's one identity
// ([withdrawnRecord]): every collection that finds the mark, and the ending
// that takes the row, publishes it, and each publish is the same record. A
// publish the queue did not take is [errAnnounceUnsent].
func (c *Coordinator) announceWithdrawn(ctx context.Context, run PendingRun) error {
	h := run.JobHold()
	if h.Withdrawn == "" || !h.putClaimed() || h.Answered {
		return nil
	}
	asked := run
	asked.Question = h.Withdrawn
	if err := c.publishAnswered(ctx, asked, "", types.AnswerWithdrawn, answerer{}, withdrawnRecord(run)); err != nil {
		return fmt.Errorf("sandbox: telling the person run %s's question is withdrawn as it ended: %w: %w",
			run.TurnID, errAnnounceUnsent, err)
	}
	return nil
}

// withdrawnNamespace derives the id a put question's withdrawal is announced
// under ([withdrawnRecord]).
var withdrawnNamespace = uuid.MustParse("4f8a1c63-9e2d-5b70-8c14-d3a6e95b0f21")

// withdrawnRecord is the identity run's put question's withdrawal is published
// under: its id derived from the put's ([heldPutEventID]) and its instant the
// put's claim, both off the row, so every collection that withdraws it agrees.
func withdrawnRecord(run PendingRun) recordIdentity {
	h := run.JobHold()
	put := heldPutEventID(run.TurnID, run.QuestionJob(), h.AskedAt)
	return recordIdentity{id: uuid.NewSHA1(withdrawnNamespace, put[:]), at: h.PutAt.Shown().UTC()}
}

// takeGivenAnswer marks run's held answer taken by its agent, and closes the
// question it answered.
func (r *PendingRun) takeGivenAnswer(at time.Time) {
	hold := r.JobHold()
	hold.AnswerTaken = true
	r.Hold = &hold
	r.takeHeldAnswer(at)
}

// heldAnswerTaken is the collection's word that run's agent was given its
// answer ([Result.HoldSaid]), recorded under its claim on the row and on run, so
// the run finishes rather than resuming with it again. A claim that no longer
// stands is the error: the completion is retried, never parked on an answer
// its agent had.
//
// THE PERSON'S ANSWERED DECISION IS ANNOUNCED AGAIN first, under its record's
// identity ([heldAnswerRecord]), so it is one row with the announcement at its
// record, which a node dying after the record or a failed publish would lose.
// BEFORE THE TAKE, since a retry finds a taken answer and announces nothing: a
// publish that failed is the error ([errAnnounceUnsent]), taking nothing. By the
// person the opened seal names, else as the delivery does, as at the record.
func (c *Coordinator) heldAnswerTaken(ctx context.Context, run PendingRun, fence Fence) (PendingRun, error) {
	if run.Answer != nil {
		by := run.Answer.answerer()
		if words, err := c.answers.Open(run); err == nil {
			by = words.answerer()
		}
		if err := c.publishAnswered(ctx, run, run.Answer.Via, types.AnswerResumed, by,
			heldAnswerRecord(run)); err != nil {
			return run, fmt.Errorf("sandbox: announcing the answer run %s's agent was given: %w: %w",
				run.TurnID, errAnnounceUnsent, err)
		}
	}
	won, err := c.pending.TakeHeldAnswer(ctx, run.TurnID, run.LaunchID, fence)
	switch {
	case err != nil:
		return run, fmt.Errorf("sandbox: recording the answer run %s's agent was given: %w", run.TurnID, err)
	case !won:
		return run, fmt.Errorf("sandbox: recording the answer run %s's agent was given: the claim collecting "+
			"it no longer holds the run", run.TurnID)
	}
	run.takeGivenAnswer(c.now().UTC())
	return run, nil
}

// AnswerSaidWhileHeld reports whether job launch was told the answer to the
// question it asked while held ([RunHold.AnswerSaid]): its agent acts on it in
// the turn that note gave it, so the job neither waits on the question nor is
// refused a submission or a new question for it. The question stays on the row
// only for a park or a decline ([RunHold.AnswerTaken]).
func (r PendingRun) AnswerSaidWhileHeld(launch string) bool {
	h := r.JobHold()
	return launch != "" && r.LaunchID == launch && h.Answered && h.AnswerSaid > 0
}

// askAgain readies the job's hold for a question or call parked in the turn
// its held answer gave it ([PendingRun.AnswerSaidWhileHeld]): that answer and
// its question are spent, its note never said again, and what comes next is
// put and answered as the first was (ADR-0213). The branch stays the job's.
func (r *PendingRun) askAgain() {
	h := r.JobHold()
	if !h.Answered || h.AnswerSaid == 0 {
		return
	}
	r.Question, r.QuestionContext, r.Decision, r.Audience, r.WaitsFor = "", "", nil, "", nil
	r.Questions, r.HarnessPrompt, r.MeetWait, r.MeetBeside, h.AskedIn = nil, nil, nil, nil, ""
	h.Open = h.Open && h.Why != WhyAnswered
	h.PutAt, h.Put, h.Answered, h.AnswerSaid, h.AnswerTaken = coord.Stored[coord.InRuns]{}, false, false, 0, false
	r.Hold = &h
	r.Answer, r.DeclinedAnswers, r.AnswerRefusal = nil, nil, nil
	r.AudienceHandles, r.AudienceFallback = nil, false
}

// heldAnswerSaid reports whether the run's answer, given while it was held, was
// said to its agent and no report has said it taken ([RunHold.AnswerTaken]).
func (r PendingRun) heldAnswerSaid() bool {
	h := r.JobHold()
	return h.Answered && h.AnswerSaid > 0 && !h.AnswerTaken
}

// QuestionWaits reports whether run's question waits for a person's answer
// now: parked on it ([Awaiting]), held with it put to them
// ([PendingRun.AwaitsHeldAnswer]), or between two jobs with it standing
// ([PendingRun.betweenJobs]), and not ending. What a surface offering the
// question to its answerers reads; a held run is still a running turn
// ([PendingRun.WaitsOnPerson]).
func (r PendingRun) QuestionWaits() bool {
	return r.Ending == nil &&
		(slices.Contains(Awaiting, r.Status) || r.AwaitsHeldAnswer(r.LaunchID) || r.betweenJobs())
}

// betweenJobs reports whether run is between two jobs, the person it asked still
// having its question: its job over and being collected to park on it, or claimed to
// go on in a meet beside it (meetbeside.go). THE ROW TAKES NO ANSWER MEANWHILE, since
// a claim holds it, so one given then is kept and offered again: minutes at most.
func (r PendingRun) betweenJobs() bool {
	return r.Status == StatusResumed && r.AsksInWords() && r.Answer == nil && r.Ending == nil &&
		(r.JobHold().Put || claimedWaitOver(r))
}

// AnsweredHeld reports whether the run's answer was given while it was held
// and the run goes on: the hold hands it to the agent, and no resume takes it
// unless the run parks on it ([PendingRun.HeldAnswerUntaken]).
func (r PendingRun) AnsweredHeld() bool {
	return r.Answer != nil && r.JobHold().Answered && r.Status != StatusAnswered && r.Status != StatusResumed
}

// HeldAnswerUntaken reports whether the job was answered while held and its
// box never took the say that hands the answer over ([RunHold.AnswerTaken]):
// a run that ended so is resumed on its answer, as a parked one is.
func (r PendingRun) HeldAnswerUntaken() bool {
	h := r.JobHold()
	return h.Answered && !h.AnswerTaken && r.Answer != nil
}

// heldPutNamespace derives the ids a held run's question is announced under.
var heldPutNamespace = uuid.MustParse("8b2d6f1e-4c7a-5e93-9a1d-6f0c3b8e2d57")

// heldPutEventID is the id the question job launch asked at asked is
// announced under while its run is held: one per question, so every engine
// that finishes the put publishes the same event, which the broker collapses
// ([queue.EventRepeatWindow]), and a later question of the same job is its own.
func heldPutEventID(turnID, launch string, asked coord.Stored[coord.InRuns]) uuid.UUID {
	return uuid.NewSHA1(heldPutNamespace, []byte(turnID+"/"+launch+"/"+asked.Shown().UTC().Format(time.RFC3339Nano)))
}

// PutHeld puts the question job launch of run turnID asked a person to its
// audience while the run is held ([RunHold.ToPut]): claimed, announced under
// the question's own event id ([heldPutEventID]), and marked put with whom it
// is put to. Nothing to put is no error; a failure leaves the claim for the
// next report to finish.
func (c *Coordinator) PutHeld(ctx context.Context, turnID, launch string) error {
	found, err := c.pending.ClaimPut(ctx, turnID, launch)
	if err != nil || found != HeldPutClaimed {
		return err
	}
	run, ok, err := c.pending.Get(ctx, turnID)
	if err != nil || !ok {
		return err
	}
	// THE ANCHOR is the claim's instant, before any announcement and stamped
	// once, so an engine finishing another's put never moves it past the first
	// publish: nobody can answer before it ([PendingRun.AskedAt]).
	asked := run.JobHold().PutAt.Shown()
	announcement, ev := heldPutEvent(run)
	if err := c.queue.Publish(ctx, topics.Event(announcement.EventType()), ev); err != nil {
		return fmt.Errorf("sandbox: announcing the question held run %s asked: %w", turnID, err)
	}
	if _, err := c.pending.MarkPut(ctx, turnID, launch, c.audience.ResolveAudience(run, run.Audience), asked); err != nil {
		return fmt.Errorf("sandbox: recording the question held run %s asked as put: %w", turnID, err)
	}
	return nil
}

// heldPutEvent is the announcement of the question run's job puts while held,
// under the question's own id ([heldPutEventID]): every engine that publishes
// it, a put finished or a park after a claim, publishes the same event.
func heldPutEvent(run PendingRun) (types.ExecutorAsked, *events.Event) {
	announcement := askedAnnouncement(run)
	announcement.Held = true
	ev := events.New(announcement, events.TraceContext{TraceID: run.TraceID, ParentSpanID: run.SpanID})
	ev.Source, ev.ID = run.Role, heldPutEventID(run.TurnID, run.LaunchID, run.JobHold().AskedAt)
	return announcement, ev
}

// HeldAnswer is the answer given to run while it was held, opened from its
// seal as a resume opens one ([AnswerSeal.Open]), for the hold to say to its
// agent: a refusal in its place as a resume tells it (ADR-0114). An answer
// this node cannot open is the error, and the box's next report says it again
// ([RunHold.Next]), where a node holding the key may open it.
func (c *Coordinator) HeldAnswer(run PendingRun) (*AskedRun, error) {
	if !run.JobHold().Answered || run.Answer == nil {
		return nil, fmt.Errorf("sandbox: run %s holds no answer given while held", run.TurnID)
	}
	words, err := c.answers.Open(run)
	if err != nil {
		return nil, fmt.Errorf("sandbox: opening the answer run %s was given while held: %w", run.TurnID, err)
	}
	return askedRun(run, words), nil
}
