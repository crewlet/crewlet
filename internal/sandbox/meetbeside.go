package sandbox

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
)

// A RUN WAITING FOR A PERSON GOES ON IN A MEET, ITS QUESTION STANDING. What comes
// for it in a meet it is in carries it on ([PendingRun.MeetBeside]) as it carries on
// one that waits in the meet (meetwait.go): in its own session, holding a slot. Its
// question is neither answered nor asked again. The job opened for the meet holds it
// as a job that asked while held does (ADR-0213): put already, so an answer given
// meanwhile is said to its agent, and its end parks the run on the question with
// nothing announced. SO THE JOB ENDS IN THE WAIT IT CAME FROM, failed or lost
// included: what the person was asked is no meet's to lose. Only a person's stop, the
// turn's cap or deadline, and an agent that withdraws it end the question.

// AsksInWords reports whether run asked a person something they answer in words. Not
// one that asks to let something go on ([PendingRun.AsksApproval]): its next job could
// do only what waits for the yes.
func (r PendingRun) AsksInWords() bool {
	return r.asked() && !r.EngineAnswers() && !r.AsksApproval()
}

// HearsBesideQuestion reports whether what comes for run in a meet can carry it on
// beside its question ([PendingRun.MeetBeside]): parked on one a person answers in
// words, unanswered, or ENDED AND BEING COLLECTED to park, which lasts minutes. One
// whose job still works takes the message as a note.
func (r PendingRun) HearsBesideQuestion() bool {
	return r.AsksInWords() && r.Answer == nil && r.Ending == nil &&
		(slices.Contains(Awaiting, r.Status) || r.Status == StatusResumed)
}

// hearsBeside is [PendingRun.HearsBesideQuestion] in meet id, which run is in.
func (r PendingRun) hearsBeside(id uuid.UUID) bool {
	return r.HearsBesideQuestion() && slices.Contains(r.Meets, id)
}

// EngineCarriesOn reports whether the engine carries run on from its wait itself: one
// put to nobody ([PendingRun.EngineAnswers]), or a person's question beside which
// something came for it in a meet.
func (r PendingRun) EngineCarriesOn() bool { return r.EngineAnswers() || r.MeetBeside.Over() }

// heardInMeet is what came for run in the meet it waits in, or in one it is in beside its
// question, as its resume is told it: nil where nothing did.
func heardInMeet(run PendingRun) *MeetHeard {
	if b := run.MeetBeside; b.Over() {
		return &MeetHeard{Meet: b.Meet, Job: b.Job, Heard: b.Heard, Unread: b.Mail}
	}
	if w := run.MeetWait; w.Over() {
		return &MeetHeard{Meet: w.Meet, Job: w.Job, Heard: w.Heard, Mail: w.Mail}
	}
	return nil
}

// QuestionJob is the job that asked the question run holds: the run's own, or the one it
// was carried on from with the question standing ([RunHold.AskedIn]). ONE NAME FOR AS
// LONG AS THE QUESTION WAITS, which its announcements and every surface key it by, so a
// person's half-written answer is still to the same question.
func (r PendingRun) QuestionJob() string { return cmp.Or(r.JobHold().AskedIn, r.LaunchID) }

// NamesQuestion reports whether launch names the question run holds: the job that asked
// it, or the one the run holds now, each of which a reader of the run is shown.
func (r PendingRun) NamesQuestion(launch string) bool {
	return launch != "" && (launch == r.LaunchID || launch == r.QuestionJob())
}

// askedItself reports whether the job run holds asked its question, rather than being
// carried on beside it: what the job's own record says of why it stopped.
func (r PendingRun) askedItself() bool { return r.asked() && r.JobHold().AskedIn == "" }

// holdBeside is the hold next's job opens with where it carries run on beside its
// question, nil where the question is answered or none stands: put, since the person
// has it, under the name and instants it was put by. A SECOND OPENING OF THE SAME
// RESUME, its first job never started, finds the message gone and the hold its first
// left.
func (r PendingRun) holdBeside(next PendingRun) *RunHold {
	h := r.JobHold()
	if !next.Continues || !r.AsksInWords() || r.Answer != nil || !r.MeetBeside.Over() && h.AskedIn == "" {
		return nil
	}
	put := h.PutAt
	if put.IsZero() {
		put = h.AskedAt
	}
	return &RunHold{Launch: next.LaunchID, AskedIn: r.QuestionJob(), AskedAt: h.AskedAt, PutAt: put, Put: true}
}

// letMeetGo gives up on what came for the run in a meet: out of it, the run waits for
// its person alone again, its failures to go on with the meet counted no more.
func (r *PendingRun) letMeetGo() {
	if r.MeetBeside != nil {
		r.LeaveMeet(r.MeetBeside.Meet)
	}
	r.MeetBeside, r.WaitOver = nil, nil
	r.Launch.ResumeFailures, r.Launch.ResumeFailingSince, r.Launch.ResumeFailingOn = 0, time.Time{}, nil
}

// meetLetGo tells the rest of the meet that run could not go on with what came for it
// there, which is recorded ([PendingRun.letMeetGo]): its seat leaves, so nobody waits in
// the meet for a run that waits for its person.
func (c *Coordinator) meetLetGo(ctx context.Context, run PendingRun, why string) {
	log.ErrorContext(ctx, "sandbox_meet_let_go", "turn_id", run.TurnID, "agent", run.AgentHandle,
		"meet", run.MeetBeside.Meet.String(), "reason", why,
		"detail", "the run could not go on with what came for it in a meet, so it left the meet and waits "+
			"for the answer to its question")
	if c.meetsLeft != nil {
		run.Meets = []uuid.UUID{run.MeetBeside.Meet}
		c.meetsLeft(ctx, run)
	}
}
