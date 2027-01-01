package engine

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// openHeard opens the message that carried turnID's run on out of a meet
// (asked.Meet), sealed to the job that waited, into told, the runner's account
// of it ([runner.MeetHeard]): left unopened where this node cannot open it,
// which [runSteers.openWake] says, so the run is told a message came that it
// must read in the meet, never told nothing.
func (s *runSteers) openHeard(turnID string, asked *sandbox.AskedRun, told *runner.Asked) {
	if s == nil || asked == nil || asked.Meet == nil || asked.Meet.Heard == nil || told == nil ||
		told.Meet == nil {
		return
	}
	w, ok := s.openWake(turnID, asked.Meet.Job, *asked.Meet.Heard)
	if !ok {
		return
	}
	told.Meet.Heard, told.Meet.Unopened = &w, false
}

// hearInMeet carries run, parked in a meet or on a person's question with a meet to go
// on in, on with h: what carries it on written on its record
// ([sandbox.PendingStore.HearInMeet]), then its seat's watch woken ([Engine.watchWaits]),
// which delivers the carry-on and delivers it again at each backstop until the holder
// claims it ([Engine.answerWaits]). So once the write lands the message is the run's,
// whatever the delivery does next, and the run's wait comes off the meet's record.
// HeardBefore wakes the watch too: the delivery may be the step that was lost.
func (e *Engine) hearInMeet(ctx context.Context, handle string, run sandbox.PendingRun,
	h sandbox.Hearing) (sandbox.HeardOutcome, error) {

	outcome, err := e.runSteers.store.HearInMeet(ctx, run.TurnID, h)
	if err == nil && outcome != sandbox.HeardNotParked {
		e.watchWaits(ctx, handle)
		if e.meets != nil {
			// CARRIED ON, the run waits in the meet no longer: its place on
			// the record would otherwise count it waiting for good.
			e.unwaitRunInMeet(ctx, h.Meet, run, h.Launch)
		}
	}
	return outcome, err
}

// goOnUnread carries run, just parked on a person's question, on in the meets a message
// of which its job ended without reading: the brief of its next job tells those
// ([sandbox.PendingRun.BriefWakes]), and only the person's answer would open that job, days
// away perhaps, while the meets wait. One that may not go on now leaves them, and why
// ([Engine.meetMayCarryOn]).
func (e *Engine) goOnUnread(ctx context.Context, run sandbox.PendingRun) {
	unread := e.runSteers.unreadMeets(run)
	if len(unread) == 0 || !run.HearsBesideQuestion() {
		return
	}
	if why := e.meetMayCarryOn(ctx, run); why != "" {
		for _, id := range unread {
			e.leaveMeetAs(ctx, run, id, why)
			e.meetOverFor(ctx, run, id)
		}
		return
	}
	outcome, err := e.hearInMeet(ctx, run.AgentHandle, run, sandbox.Hearing{Launch: run.LaunchID, Meet: unread[0]})
	if err != nil {
		log.WarnContext(ctx, "meet_unread_not_gone_on_with", "seat", run.AgentHandle, "turn_id", run.TurnID,
			"meet", unread[0].String(), "outcome", string(outcome), "error", err.Error(),
			"detail", "the run waits for its person with a meet's message unread, until the meet's next message "+
				"or the answer")
	}
}

// unreadMeets is each meet run is in whose member's message its record holds that no step
// read, oldest first.
func (s *runSteers) unreadMeets(run sandbox.PendingRun) []uuid.UUID {
	var in []uuid.UUID
	for _, n := range run.Steer.Notes {
		if !n.Waiting() {
			continue
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			id, err := uuid.Parse(w.Meet)
			if err == nil && w.Relation != steer.RelationEngine && slices.Contains(run.Meets, id) &&
				!slices.Contains(in, id) {
				in = append(in, id)
			}
		}
	}
	return in
}

// mailCarriesOn carries every run of listed that waits in a meet, parked or its job
// ended and being collected to park, on with the mail evs, where it is not carried on yet
// (never one whose job still works, which reads its mail itself): each run whose
// conversation evs are of, or which one of evs relates to ([Engine.relatedRuns], over
// work, what each of listed worked on). Other mail ends a wait in a meet, held or
// parked; the mail itself waits aside for the job that carries the run on, whose
// router files it as a note. NEVER FOR MAIL THE RUN IS NOT HANDED, which it may not
// share ([Engine.mayJoin]) or which says nothing of what happened, as an email does
// ([routeOf]): the run would be started again for nothing, its answer in the meet
// unheard. It answers the parked run that the mail waits behind, if there is one: one
// carried on already too, by a node that had the seat, or the mail would start a turn beside it.
func (e *Engine) mailCarriesOn(ctx context.Context, handle string, listed []sandbox.PendingRun,
	conversation string, evs []*events.Event, work map[string]runWork) (sandbox.PendingRun, bool) {

	parked := slices.DeleteFunc(slices.Clone(listed), func(run sandbox.PendingRun) bool {
		return run.MeetWait == nil || !run.EndedToWait()
	})
	if len(parked) == 0 {
		return sandbox.PendingRun{}, false
	}
	handed := func(run sandbox.PendingRun, ev *events.Event) bool {
		at, given := takerOf(listed, ev, work)
		return e.mayJoin(handle, run, ev) && (tells(ev) || given && at.run.TurnID == run.TurnID)
	}
	var carried []sandbox.PendingRun
	for _, run := range parked {
		if conversation != "" && run.ConversationKey == conversation && (len(evs) == 0 ||
			slices.ContainsFunc(evs, func(ev *events.Event) bool { return handed(run, ev) })) {
			carried = append(carried, run)
		}
	}
	is := func(turn string) func(sandbox.PendingRun) bool {
		return func(run sandbox.PendingRun) bool { return run.TurnID == turn }
	}
	for _, ev := range evs {
		// OVER THE WHOLE LISTING, so mail about another run's work is not
		// read as a lead's word to the one parked here.
		for _, at := range e.relatedRuns(ctx, handle, listed, ev, work) {
			if slices.ContainsFunc(parked, is(at.run.TurnID)) && !slices.ContainsFunc(carried, is(at.run.TurnID)) &&
				handed(at.run, ev) {
				carried = append(carried, at.run)
			}
		}
	}
	var behind sandbox.PendingRun
	for _, run := range carried {
		if run.MeetWait.Over() {
			// ITS JOB IS ON ITS WAY, whoever carried it on: the mail waits for that one, and the
			// seat's watch is asked for it, which a mark whose answer was lost started none of.
			e.watchWaits(ctx, handle)
			if behind.TurnID == "" {
				behind = run
			}
			continue
		}
		outcome, err := e.hearInMeet(ctx, handle, run,
			sandbox.Hearing{Launch: run.LaunchID, Meet: run.MeetWait.Meet})
		if err != nil {
			// UNDECIDED: the mail waits aside behind the parked run all the
			// same, and the next delivery to it tries again.
			log.WarnContext(ctx, "seat_meet_mail_unheard", "seat", handle, "turn_id", run.TurnID,
				"meet_id", run.MeetWait.Meet.String(), "error", err.Error(),
				"detail", "the run parked in a meet was not carried on by the mail that came for it")
		}
		if outcome != sandbox.HeardNotParked && behind.TurnID == "" {
			behind = run
		}
	}
	return behind, behind.TurnID != ""
}
