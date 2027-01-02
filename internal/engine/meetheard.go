package engine

import (
	"context"
	"errors"
	"fmt"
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
// HeardBefore wakes the watch too: the delivery may be the step that was lost. So does a
// write with no answer: it may have landed, and the watch goes by the record.
func (e *Engine) hearInMeet(ctx context.Context, handle string, run sandbox.PendingRun,
	h sandbox.Hearing) (sandbox.HeardOutcome, error) {

	outcome, err := e.runSteers.store.HearInMeet(ctx, run.TurnID, h)
	if err != nil {
		e.watchWaits(ctx, handle)
		return outcome, err
	}
	if outcome != sandbox.HeardNotParked {
		e.watchWaits(ctx, handle)
		if e.meets != nil {
			// CARRIED ON, the run waits in the meet no longer: its place on
			// the record would otherwise count it waiting for good.
			e.unwaitRunInMeet(ctx, h.Meet, run, h.Launch)
		}
	}
	return outcome, nil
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

// mailCarriesOn carries every run of listed that waits in a meet, parked or its job ended
// and being collected to park, and is not yet carried on, on with the mail evs: each run
// whose conversation evs are of, or which one of evs relates to ([Engine.relatedRuns], over
// work, what each of listed worked on). The mail waits aside for the job that opens, whose
// router files it as a note. NEVER FOR MAIL THE RUN IS NOT HANDED, which it may not share
// ([Engine.mayJoin]) or which says nothing of what happened, as an email does ([routeOf]):
// the run would start again for nothing, its answer in the meet unheard; nor twice for mail
// no job of it takes ([carriedMail]). It answers the parked run that the mail waits behind,
// if there is one: one carried on already too, by the router or a node that had the seat,
// or the mail would start a turn beside it. An error is a run's record that did not answer
// ([uncarriedError]): the mail is undecided, and is to be read again, since nobody reads what
// waits aside. ONE READER OF A SEAT AT A TIME, under its [seatRoute]'s lock.
func (e *Engine) mailCarriesOn(ctx context.Context, handle string, listed []sandbox.PendingRun,
	conversation string, evs []*events.Event, work map[string]runWork) (sandbox.PendingRun, bool, error) {

	e.carriedMail.prune(handle, listed)
	if !slices.ContainsFunc(listed, e.keepsMeetMail) {
		return sandbox.PendingRun{}, false, nil
	}
	// OVER THE WHOLE LISTING, so mail about another run's work is not read as a lead's
	// word to the one parked here.
	about := make([][]routed, len(evs))
	for i, ev := range evs {
		about[i] = e.relatedRuns(ctx, handle, listed, ev, work)
	}
	type carry struct {
		run sandbox.PendingRun
		ids []string
	}
	var carried []carry
	var behind sandbox.PendingRun
	var unread error
	// behindOne has the mail wait behind run where the record says that it went on since it was listed.
	behindOne := func(run sandbox.PendingRun) {
		if behind.TurnID != "" {
			return
		}
		went, err := e.wentOn(ctx, run)
		if err != nil {
			unread = errors.Join(unread, &uncarriedError{meet: run.MeetWait.Meet, err: err})
		}
		if went {
			behind = run
		}
	}
	for _, run := range listed {
		if !e.keepsMeetMail(run) {
			continue
		}
		mine := conversation != "" && run.ConversationKey == conversation
		var ids []string
		for i, ev := range evs {
			if !mine && !slices.ContainsFunc(about[i], func(at routed) bool { return at.run.TurnID == run.TurnID }) {
				continue
			}
			at, given := takerOf(listed, ev, work)
			id := ev.ID.String()
			if run.HoldsWake(id) && !run.KeepsWake(id) {
				continue // It handed the message back, and is given it no more.
			}
			if e.mayJoin(handle, run, ev) && (tells(ev) || given && at.run.TurnID == run.TurnID) {
				ids = append(ids, id)
			}
		}
		// REMEMBERED OF ONE CARRIED ON ALREADY TOO: its next job is offered this mail as well.
		carries, before := e.carriedMail.carries(run, ids)
		switch {
		case run.MeetWait.Over():
			// ITS JOB IS ON ITS WAY, whoever carried it on: the mail waits for that one, and the
			// seat's watch is asked for it, which a mark whose answer was lost started none of.
			if len(ids) > 0 {
				e.watchWaits(ctx, handle)
				if behind.TurnID == "" {
					behind = run
				}
			}
		case carries || mine && len(evs) == 0:
			carried = append(carried, carry{run, ids})
		case before:
			behindOne(run)
		}
	}
	for _, on := range carried {
		run := on.run
		outcome, err := e.hearInMeet(ctx, handle, run,
			sandbox.Hearing{Launch: run.LaunchID, Meet: run.MeetWait.Meet})
		if err != nil {
			unread = errors.Join(unread, &uncarriedError{meet: run.MeetWait.Meet, err: err})
			log.WarnContext(ctx, "seat_meet_mail_unheard", "seat", handle, "turn_id", run.TurnID,
				"meet_id", run.MeetWait.Meet.String(), "error", err.Error(),
				"detail", "the run parked in a meet was not carried on by the mail that came for it")
		}
		if err != nil || outcome == sandbox.HeardNotParked {
			e.carriedMail.forget(run, on.ids) // It carried nothing on.
		}
		switch {
		case err != nil:
		case outcome == sandbox.HeardNotParked:
			behindOne(run)
		case behind.TurnID == "":
			behind = run
		}
	}
	return behind, behind.TurnID != "", unread
}

// uncarriedError is mail left undecided by the record of the run it is for, parked in meet, which
// did not answer. THAT RUN'S ALONE: the seat's runs were read, so its other mail is none of theirs.
type uncarriedError struct {
	meet uuid.UUID
	err  error
}

func (u *uncarriedError) Error() string { return u.err.Error() }

func (u *uncarriedError) Unwrap() error { return u.err }

// wentOn reports whether run, listed as it waited in a meet, has gone on since, as its record
// says now: carried on, its next job open, or parked again after that one. What mail it is for
// waits for it then as for any run, and is handed back as its job opens or ends.
func (e *Engine) wentOn(ctx context.Context, run sandbox.PendingRun) (bool, error) {
	now, found, err := e.runSteers.store.Get(ctx, run.TurnID)
	if err != nil {
		return false, fmt.Errorf("engine: reading whether run %s went on: %w", run.TurnID, err)
	}
	return found && (slices.Contains(sandbox.Holding, now.Status) ||
		e.keepsMeetMail(now) && (now.MeetWait.Over() || now.LaunchID != run.LaunchID)), nil
}

// waitsInMeet reports whether run waits in a meet, parked there or its job ended and being
// collected to park, carried on already or not. One whose end is decided waits for nothing there.
func waitsInMeet(run sandbox.PendingRun) bool {
	return run.MeetWait != nil && run.Ending == nil && run.EndedToWait()
}

// keepsMeetMail reports whether mail for run waits for it as it waits in a meet: until the end of
// one carried on already waits for nothing but its session ([sandbox.Coordinator.OnlySaves]), too,
// though it reads nothing more. What waits for it is handed back then, or as the run leaves, and
// mail that came after would go first.
func (e *Engine) keepsMeetMail(run sandbox.PendingRun) bool {
	if run.Ending == nil || !run.MeetWait.Over() || !run.EndedToWait() {
		return waitsInMeet(run)
	}
	rt := e.sandbox.Load()
	return rt == nil || !rt.coordinator.OnlySaves(run.TurnID)
}
