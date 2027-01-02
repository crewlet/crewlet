package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
)

// A meet's message reaching a run: the node holding the recipient seat decides
// each meet_message wake, first match, and an answer that is a decision settles
// the delivery. A message waits, for its run's next job, only where that job
// is sure to open (another message or an answer carries the run on, or it waits
// on its own calls), or nobody can be told the run missed it
// ([meetWaits]): the engine's own, and a member's in a meet that is over.
// NOTHING ABOUT ONE MESSAGE STOPS THE SEAT'S INBOX: a deferral is for what holds
// all of the seat's mail ([meetUndecided]), and where the store did not answer the
// message waits for that alone ([Engine.awaitMeet]).
// docs/concepts/event-system.md, "A meet's message reaches a run", has the
// order and why.

// meetAct is what one decision does with a meet wake's delivery.
type meetAct int

const (
	// meetUndecided: this node may not act for the seat, or has not read whether it
	// may, which holds all of its mail; the router reads again, the dispatcher
	// defers.
	meetUndecided meetAct = iota
	// meetStale: the seat is not in the meet, or the meet closed with no run
	// of it there to tell; settled unrun, nobody told.
	meetStale
	// meetLeave: the seat cannot take it; it leaves the meet with why.
	meetLeave
	// meetNote: filed as a note into run, which is, or joins, the meet's.
	meetNote
	// meetStart: a turn of its own starts in the seat's session for the work.
	meetStart
	// meetHeardBy: a run of the seat listening in the meet heard it (rules 2
	// and 3), held or parked; its delivery is settled under that run.
	meetHeardBy
	// meetBeside: a run of the seat waiting for a person takes it beside its question
	// ([sandbox.PendingRun.HearsBesideQuestion]): a member's carries it on, in the meet or
	// joining it, and the closing word the one that posts the outcome; any other of the
	// engine's, in a meet that is over, takes the meet off it.
	meetBeside
	// meetWaits: a run in the meet cannot take it now, and waits for its next job.
	// Either that job is sure to open (its wait there heard another message, it was
	// answered, or it waits on its own calls), or nobody could be told it was missed:
	// the engine's own word has no writer, and the writer of a member's last message is
	// told nothing in a meet that is over.
	meetWaits
	// meetSilent: a write the decision needed did not land, on the meet's record or
	// the run's row: the leave, the note, what the run heard, or the word that tells
	// a writer its message found no room ([Engine.awaitMeet]).
	meetSilent
)

// meetVerdict is one decision: its act, the run it is for, which a seat that leaves
// names where that run waits for a person, whether that run joins the meet with the
// message, why the seat leaves, and the room the turn it starts was given.
type meetVerdict struct {
	act   meetAct
	run   sandbox.PendingRun
	joins bool
	why   meet.Reason
	room  *sandbox.RoomClaim
}

// meetSeat is what the node holding a seat knows of it as it decides one
// message: the participant it is for (key, the seat's own or one of its
// runs'), the work the seat is met on, as the message names it (conversation and
// item), its runs here (the whole listing), which of them reads a note now,
// its conditions as every delivery reads them, why a run of it that waits for a
// person may not go on in a meet now ([Engine.meetMayCarryOn]), and hear, rules 2
// and 3 for the message being decided ([Engine.meetHearing]; nil hears nothing).
type meetSeat struct {
	handle       string
	key          string
	conversation string
	item         *types.WorkItem
	runs         []sandbox.PendingRun
	takes        func(sandbox.PendingRun) bool
	c            inbox.Conditions
	mayCarryOn   func(sandbox.PendingRun) meet.Reason
	hear         func(meet.Meet) (meetVerdict, bool)

	// hearsOnly leaves what no run of the seat hears undecided, for the dispatcher: the
	// router's, of a seat that no run holds ([Engine.routeMeets]).
	hearsOnly bool
}

// meetStaleFor reports whether a message of m says nothing to the participant
// key names now: it is not joined. A wake goes only to the participants
// joined when it was numbered ([Engine.deliverMeet]), so one that left or
// declined since is out of it.
func meetStaleFor(m meet.Meet, key string) bool {
	p, ok := m.Participant(key)
	return !ok || p.State != meet.StateJoined
}

// meetKeyFor is the participant of handle's seat msg is for ([types.MeetMessage.For]),
// false where it names none: empty, no key, another seat's, or nobody in m.
// Such a wake is settled unrun and said: read as the seat's, it would reach
// a run the writer never addressed.
func meetKeyFor(ctx context.Context, handle string, msg *types.MeetMessage, m meet.Meet) (string, bool) {
	seat, _, err := meet.ParseKey(msg.For)
	if err == nil && seat != handle {
		err = errors.New("it names another seat's participant")
	}
	if _, in := m.Participant(msg.For); err == nil && !in {
		err = errors.New("the meet has no such participant")
	}
	if err != nil {
		log.WarnContext(ctx, "meet_wake_unaddressed", "seat", handle, "meet", msg.MeetID.String(), "seq", msg.Seq,
			"for", msg.For, "error", err.Error(), "detail", "settled unrun: it names no participant of this seat")
		return "", false
	}
	return msg.For, true
}

// meetHeld is rule 1 and the holds beside it: undecided where this node may not
// act for the seat or has not read its pause; the seat leaves where a person
// paused it, the company is held or no model can run it. ok false is none.
func meetHeld(c inbox.Conditions) (meetVerdict, bool) {
	switch {
	case !c.Owned || c.PauseUnknown:
		return meetVerdict{act: meetUndecided}, true
	case c.Paused:
		return meetVerdict{act: meetLeave, why: meet.ReasonPaused}, true
	case c.Held:
		return meetVerdict{act: meetLeave, why: meet.ReasonCompanyHeld}, true
	case !c.TurnEngineReady:
		return meetVerdict{act: meetLeave, why: meet.ReasonNoTurnEngine}, true
	}
	return meetVerdict{}, false
}

// onMeetWork reports whether run, one of s's, is on the work s is met on: in its
// conversation, or on its work item ([sameItem]).
func onMeetWork(run sandbox.PendingRun, s meetSeat) bool {
	return s.conversation != "" && run.ConversationKey == s.conversation || sameItem(run.WorkItem, s.item)
}

// runInMeet is whether run is the run in m of the participant key names: the
// one place a participant is matched to its run. A run participant's is the
// run its turn id names; the seat's own is the seat's run whose row names m,
// never one of its run participants' runs, which a seat's message never
// reaches.
func runInMeet(run sandbox.PendingRun, m meet.Meet, key string) bool {
	if _, turn, err := meet.ParseKey(key); err != nil || turn != "" {
		return err == nil && run.TurnID == turn
	}
	return slices.Contains(run.Meets, m.ID) && !meetRunIsParticipant(m, run)
}

// meetRunIsParticipant reports whether run is one of m's run participants, in
// it or not: a run the call named is only ever its own key's.
func meetRunIsParticipant(m meet.Meet, run sandbox.PendingRun) bool {
	return slices.ContainsFunc(m.Participants, func(p meet.Participant) bool {
		return p.Run != "" && p.Run == run.TurnID
	})
}

// meetRuleNote is rule 4: a note into s's run in m, or into its run on the work it is
// met on, which joins m with it (#2823: "a seat already on that work joins in
// that run") where the two may talk ([mayMeet]). A run of s in m, or else on its
// work, that works no job now takes it as it goes on ([meetSeat.goesOnWith]), one in m
// whose next job is sure to open once it has ([meetWaits]). ANY OTHER RUN of s in m or
// on its work, which reads no note now, leaves the seat busy on the work, since a turn of
// its own beside that run would duplicate it. The engine's word (from empty) leaves no
// seat: it waits for the run in m. ok false is no run of s there.
func meetRuleNote(m meet.Meet, s meetSeat, from string) (meetVerdict, bool) {
	live := slices.DeleteFunc(slices.Clone(s.runs), func(run sandbox.PendingRun) bool { return run.Ending != nil })
	if _, turn, _ := meet.ParseKey(s.key); turn != "" {
		return meetRunNote(m, s, from, live), true
	}
	live = slices.DeleteFunc(live, func(run sandbox.PendingRun) bool { return meetRunIsParticipant(m, run) })
	in := func(run sandbox.PendingRun) bool { return runInMeet(run, m, s.key) }
	joins := func(run sandbox.PendingRun) bool {
		return onMeetWork(run, s) && mayMeet(whomOf(m.WorkingFor), runsFor(run))
	}
	for _, run := range live {
		if in(run) && s.takes(run) {
			return meetVerdict{act: meetNote, run: run}, true
		}
	}
	if !m.Open() {
		return meetLastNote(m, s, from, live)
	}
	for _, run := range live {
		if joins(run) && s.takes(run) {
			return meetVerdict{act: meetNote, run: run, joins: true}, true
		}
	}
	for _, run := range live {
		if !in(run) {
			continue
		}
		if v, ok := s.goesOnWith(m, run, from); ok {
			return v, true
		}
		if (from == "" || nextJobOpens(run)) && goesOn(run) {
			return meetVerdict{act: meetWaits, run: run}, true
		}
	}
	for _, run := range live {
		if !joins(run) {
			continue
		}
		if v, ok := s.goesOnWith(m, run, from); ok {
			v.joins = true
			return v, true
		}
	}
	if from != "" && slices.ContainsFunc(live, func(run sandbox.PendingRun) bool {
		return in(run) || onMeetWork(run, s)
	}) {
		return meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}, true
	}
	return meetVerdict{}, false
}

// goesOnWith is the verdict on run, s's, that waits for a person or was just answered, for
// a word of m from from. A member's in an open m reaches it: beside its question
// ([meetBeside]), or in the job its answer opens; it leaves with why where it may not go
// on now ([Engine.meetMayCarryOn]). The engine's says nothing to it but that m is over,
// which carries on the one that posts what m came to and takes m off any other
// ([Engine.hearBeside]). ok false is any other run, or word.
func (s meetSeat) goesOnWith(m meet.Meet, run sandbox.PendingRun, from string) (meetVerdict, bool) {
	answered := run.Status == sandbox.StatusAnswered
	switch hears := run.HearsBesideQuestion() && !run.GoesOnFromWait(); {
	case !hears && !answered, m.Open() == (from == ""):
		return meetVerdict{}, false
	case from == "":
		// ONE BEING COLLECTED hears it once it has parked, for which it waits ([goesOn]).
		return meetVerdict{act: meetBeside, run: run}, !slices.Contains(sandbox.Holding, run.Status)
	}
	if why := s.mayCarryOn(run); why != "" {
		return meetVerdict{act: meetLeave, run: run, why: why}, true
	}
	if answered {
		return meetVerdict{act: meetWaits, run: run}, true
	}
	return meetVerdict{act: meetBeside, run: run}, true
}

// nextJobOpens reports whether run works no job now and opens another without its agent
// being asked anything: its own calls return, or it goes on from a wait, answered.
func nextJobOpens(run sandbox.PendingRun) bool {
	return run.Ending == nil &&
		(run.WaitsOnOwnCalls() || run.GoesOnFromWait() || run.Status == sandbox.StatusAnswered)
}

// meetLastNote is rule 4 in a meet that is over, for the seat's own place: a note
// into its run there, or waiting for that run's next job; the engine's word takes the
// meet off one that waits for a person ([meetSeat.goesOnWith]). A member's message was
// written before the close, which may have come first and taken the meet off the
// run's row, so its run is the one the meet's record names too. ok false is no run
// of s to tell.
func meetLastNote(m meet.Meet, s meetSeat, from string, live []sandbox.PendingRun) (meetVerdict, bool) {
	p, _ := m.Participant(s.key)
	for _, run := range live {
		if !runInMeet(run, m, s.key) && (from == "" || run.TurnID != p.TurnID) {
			continue
		}
		if s.takes(run) {
			return meetVerdict{act: meetNote, run: run}, true
		}
		if v, ok := s.goesOnWith(m, run, from); ok {
			return v, true
		}
		if goesOn(run) {
			return meetVerdict{act: meetWaits, run: run}, true
		}
	}
	return meetVerdict{}, false
}

// goesOn reports whether run comes to a next job, or its end, without a person:
// what waits for it waits aside under its key, which it holds meanwhile
// ([sandbox.MeetWordKey]). One left to a person holds none, for days perhaps, but for the
// moments before what came for it in a meet carries it on.
func goesOn(run sandbox.PendingRun) bool {
	return slices.Contains(sandbox.Holding, run.Status) || run.EngineCarriesOn()
}

// meetRunNote is rule 4 for a run participant, whose own run alone takes its
// messages, live among live: a note into it (joining its row to m where the
// call could not), taken as it goes on where it works no job now
// ([meetSeat.goesOnWith]) or waiting for a next one sure to open, else it leaves
// busy, or ended where its run is gone. It never reaches rule 5: a run of the caller's
// seat is never started. In a closed meet, and for the engine's word, nobody leaves: it is
// a note, waits for the run ([meetWaits]), or is nobody's; a close says nothing to a run
// that never held the meet.
func meetRunNote(m meet.Meet, s meetSeat, from string, live []sandbox.PendingRun) meetVerdict {
	i := slices.IndexFunc(live, func(run sandbox.PendingRun) bool { return runInMeet(run, m, s.key) })
	if i < 0 {
		if !m.Open() {
			return meetVerdict{act: meetStale}
		}
		return meetVerdict{act: meetLeave, why: meet.ReasonEnded}
	}
	run := live[i]
	holds := slices.Contains(run.Meets, m.ID)
	switch {
	case !m.Open() && from == "" && !holds:
		return meetVerdict{act: meetStale}
	case s.takes(run):
		return meetVerdict{act: meetNote, run: run, joins: !holds && m.Open()}
	}
	if v, ok := s.goesOnWith(m, run, from); ok {
		v.joins = !holds
		return v
	}
	switch {
	case (from == "" || !m.Open() || nextJobOpens(run)) && goesOn(run):
		return meetVerdict{act: meetWaits, run: run}
	case from == "" || !m.Open():
		return meetVerdict{act: meetStale}
	}
	return meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}
}

// decideMeet is the delivery order up to the turn of rule 5, whose place is
// the caller's: start answers it where nothing before it matched, read only
// then, since it reads the seat's room. The
// engine's own word (from empty) reaches a run already there or nobody: no
// seat starts a turn, nor leaves, to hear the engine.
func decideMeet(m meet.Meet, s meetSeat, from string, start func() meetVerdict) meetVerdict {
	if meetStaleFor(m, s.key) {
		return meetVerdict{act: meetStale}
	}
	if v, ok := meetHeld(s.c); ok && (v.act == meetUndecided || m.Open()) {
		return v
	}
	if s.hear != nil {
		if v, ok := s.hear(m); ok {
			return v
		}
	}
	if s.hearsOnly {
		return meetVerdict{act: meetUndecided}
	}
	if v, ok := meetRuleNote(m, s, from); ok {
		return v
	}
	if !m.Open() || from == "" {
		return meetVerdict{act: meetStale}
	}
	return start()
}

// meetWake is ev's meet message, or false for any other wake.
func meetWake(ev *events.Event) (*types.MeetMessage, bool) {
	if ev == nil || ev.Type != types.MeetMessageType {
		return nil, false
	}
	msg, ok := events.DataAs[*types.MeetMessage](ev)
	return msg, ok && msg != nil
}

// meetSeatOf is handle's runs here under its conditions c, for a decision of msg, for its
// participant key.
func (e *Engine) meetSeatOf(ctx context.Context, handle, key string, msg *types.MeetMessage,
	listed []sandbox.PendingRun, c inbox.Conditions) meetSeat {

	desk := &runsDesk{engine: e}
	return meetSeat{handle: handle, key: key, conversation: msg.Conversation, item: msg.WorkItem, runs: listed, c: c,
		takes:      func(run sandbox.PendingRun) bool { return run.LaunchID != "" && desk.takesMessages(run) },
		mayCarryOn: func(run sandbox.PendingRun) meet.Reason { return e.meetMayCarryOn(ctx, run) }}
}

// routeMeets decides every meet message of mail for seat handle, a run of which holds it
// ([Engine.routeSeat]), and answers the rest: no meet message is left to routing. listed is
// the seat's WHOLE listing. What no run takes leaves the meet at capacity (rule 6), unless the
// dispatcher starts a turn on it ([Engine.startsFromInbox]): then it is undecided here, as all is
// that carries on no run parked in its meet WHERE NO RUN HOLDS THE SEAT. answered is false where
// something a message is decided by did not answer: the next read decides it.
//
// NO MESSAGE IS DECIDED AHEAD OF AN OLDER ONE OF ITS MEET that is not decided yet: one that waits
// aside, which mail never holds, or one whose record was silent, here or on a page before this
// one (memo has them). NOR AHEAD OF ONE LEFT TO THE DISPATCHER, for the same participant alone:
// another's run may be parked, and nobody else reads the inbox to it.
func (e *Engine) routeMeets(ctx context.Context, handle string, listed []sandbox.PendingRun,
	mail []*events.Event, memo *routeMemo) (rest []*events.Event, answered bool) {

	rest, answered = mail[:0:0], true
	behind := append(e.waitingMeets(handle), memo.waiting...)
	holdBack := func(key string) {
		behind, memo.waiting = append(behind, key), append(memo.waiting, key)
	}
	undecided := func(msg *types.MeetMessage) {
		holdBack(sandbox.UnreadMeetKey(msg.MeetID))
		answered = false
	}
	for _, ev := range mail {
		msg, ok := meetWake(ev)
		if !ok {
			rest = append(rest, ev)
			continue
		}
		if e.meetSettled(ctx, handle, ev) {
			continue
		}
		if slices.Contains(behind, sandbox.UnreadMeetKey(msg.MeetID)) {
			answered = false
			continue
		}
		if slices.Contains(behind, meetPlaceKey(msg)) {
			continue
		}
		m, err := e.meetOf(ctx, handle, ev, msg)
		if err != nil {
			if !errors.Is(err, meet.ErrNoMeet) {
				undecided(msg)
			}
			continue
		}
		key, ok := meetKeyFor(ctx, handle, msg, m)
		if !ok {
			e.settleMeet(ctx, handle, ev, meetTurn(msg.MeetID))
			continue
		}
		s := e.meetSeatOf(ctx, handle, key, msg, listed, e.conditionsFor(nil)(handle))
		s.hear, s.hearsOnly = e.meetHearing(ctx, handle, key, ev, msg, listed), !holdsSeat(listed)
		v := decideMeet(m, s, msg.From, func() meetVerdict {
			switch starts, err := e.startsFromInbox(ctx, handle); {
			case err != nil:
				log.DebugContext(ctx, "meet_wake_room_unknown", "seat", handle, "meet", msg.MeetID.String(),
					"error", err.Error())
				return meetVerdict{act: meetSilent}
			case starts:
				return meetVerdict{act: meetUndecided}
			}
			return meetVerdict{act: meetLeave, why: meet.ReasonAtCapacity}
		})
		held, isHeld := meetHeld(s.c)
		switch act := e.actOnMeet(ctx, s, ev, msg, m, v); {
		case act == meetSilent:
			undecided(msg)
		case act == meetUndecided:
			holdBack(meetPlaceKey(msg))
			if isHeld && held.act == meetUndecided {
				// A SEAT'S PAUSE NOT READ YET did not answer either, and may before the page ends: taken for
				// one left to the dispatcher, the message would lie behind the router's place.
				answered = false
			}
		}
	}
	return rest, answered
}

// meetPlaceKey is what a message left to the dispatcher holds back: those of msg's meet for its
// participant ([Engine.routeMeets]).
func meetPlaceKey(msg *types.MeetMessage) string {
	return sandbox.UnreadMeetKey(msg.MeetID) + " " + msg.For
}

// startsFromInbox reports whether handle's dispatcher can start a turn on mail that waits on its
// inbox: with a slot free, and while the inbox takes new mail. WITH MORE ASIDE THAN IT KEEPS
// ([queue.MaxAside]) a free slot is no room: nobody reads that mail until something aside has
// gone, which may hang on a person for days. An error is a queue that could not say.
func (e *Engine) startsFromInbox(ctx context.Context, handle string) (bool, error) {
	if !e.startsBeside(handle) {
		return false, nil
	}
	subject, group, err := seatHold{engine: e}.inboxOf(handle)
	if err != nil {
		return false, err
	}
	return e.backends.Queue.TakesNew(ctx, subject, group)
}

// waitingMeets is [sandbox.Coordinator.WaitingMeets], through the coordinator current when asked.
func (e *Engine) waitingMeets(handle string) []string {
	if rt := e.sandbox.Load(); rt != nil {
		return rt.coordinator.WaitingMeets(handle)
	}
	return nil
}

// dispatchMeet decides a delivery of one meet's message on the inbox as it
// flows ([Dispatcher.Meet]), screened as screening: every rule but the turn of
// rule 5 settles it here, and decided false hands that turn to the dispatch, with the
// room its run was given. One event a delivery: each wake is a partition of its own.
func (e *Engine) dispatchMeet(ctx context.Context, handle string, evs []*events.Event, c inbox.Conditions,
	screening inbox.Screening) (*sandbox.RoomClaim, queue.Result, bool) {

	if len(evs) != 1 {
		return nil, queue.Result{}, false
	}
	ev := evs[0]
	msg, ok := meetWake(ev)
	switch {
	case !ok:
		return nil, queue.Result{}, false
	case screening.Action == inbox.ActionDrop || screening.Action == inbox.ActionDefer:
		return nil, screening.Result(), true
	}
	room, result, decided := e.decideMeetWake(ctx, handle, ev, msg, c)
	// DECIDED WHATEVER ON, unless it is offered again or waits for the store still.
	if rt := e.sandbox.Load(); rt != nil && (!decided || result.Outcome == queue.OutcomeAck ||
		result.Outcome == queue.OutcomeAside && !sandbox.IsUnreadKey(result.Key)) {
		rt.coordinator.MeetRead(ctx, handle, msg.MeetID)
	}
	return room, result, decided
}

// decideMeetWake is [Engine.dispatchMeet] past the screening, of ev, which is msg.
func (e *Engine) decideMeetWake(ctx context.Context, handle string, ev *events.Event, msg *types.MeetMessage,
	c inbox.Conditions) (*sandbox.RoomClaim, queue.Result, bool) {

	// BEHIND ONE OF ITS MEET THAT WAITS, asking nothing: decided now, where the store answers
	// again by chance, it would reach the run ahead of the older one.
	if rt := e.sandbox.Load(); rt != nil && rt.coordinator.AwaitsMeet(handle, msg.MeetID) {
		return nil, queue.Aside(sandbox.UnreadMeetKey(msg.MeetID), meetUnreadReason), true
	}
	if e.meetSettled(ctx, handle, ev) {
		return nil, queue.Ack(), true
	}
	m, err := e.meetOf(ctx, handle, ev, msg)
	switch {
	case errors.Is(err, meet.ErrNoMeet):
		return nil, queue.Ack(), true
	case err != nil:
		return nil, e.awaitMeet(ctx, handle, msg, err), true
	}
	key, ok := meetKeyFor(ctx, handle, msg, m)
	if !ok {
		e.settleMeet(ctx, handle, ev, meetTurn(msg.MeetID))
		return nil, queue.Ack(), true
	}
	listed, err := e.runSteers.store.ListActiveForSeat(ctx, handle)
	if err != nil {
		return nil, e.awaitMeet(ctx, handle, msg, err), true
	}
	s := e.meetSeatOf(ctx, handle, key, msg, listed, c)
	s.hear = e.meetHearing(ctx, handle, key, ev, msg, listed)
	v := decideMeet(m, s, msg.From, func() meetVerdict { return e.meetRoom(ctx, m, s, msg) })
	switch e.actOnMeet(ctx, s, ev, msg, m, v) {
	case meetWaits:
		return nil, e.meetWordAside(ctx, handle, v.run), true
	case meetSilent:
		return nil, e.awaitMeet(ctx, handle, msg, errors.New("the decision was not recorded, or its run moved on")), true
	case meetUndecided:
		return nil, queue.Defer(queue.DeferExecutorHolds,
			"engine: "+handle+": this node may not decide the seat's mail now"), true
	case meetStart:
		return v.room, queue.Result{}, false
	}
	return nil, queue.Ack(), true
}

// errMeetUndecided is a meet's message that what decides it left undecided ([Engine.awaitMeet]).
var errMeetUndecided = errors.New("engine: a meet's message is not decided yet")

// meetUnreadReason is why a delivery waits under [sandbox.UnreadMeetKey].
const meetUnreadReason = "what decides the meet's message cannot be read yet"

// awaitMeet is the answer to msg, which what it is decided by left undecided, why saying how: IT
// WAITS ASIDE until the meet's record and the seat's runs can be read ([Engine.meetAnswers]),
// with no bound, as none of that is the message's own fault. A writer who waits in the meet is
// told at the wait's own bound who has not answered. Never deferred: a deferral stops the
// seat's inbox for one message.
//
// A RECORD THAT CANNOT BE READ IS NO SILENCE ([coord.ErrMeetUnreadable]): waiting does not mend
// it, and nobody would ever hear of the message. It is NAKed as the node's own failure, over
// about ten minutes, then kept with the seat's unhandled deliveries, which says so
// ([queue.LogDeadLettered]); so is any where nothing would hand it back.
func (e *Engine) awaitMeet(ctx context.Context, handle string, msg *types.MeetMessage, why error) queue.Result {
	why = fmt.Errorf("%w: message %d of meet %s to %s: %w", errMeetUndecided, msg.Seq, msg.MeetID, msg.For, why)
	rt := e.sandbox.Load()
	if errors.Is(why, coord.ErrMeetUnreadable) || rt == nil || !rt.coordinator.AwaitMeet(ctx, handle, msg.MeetID,
		func(ctx context.Context) error { return e.meetAnswers(ctx, handle, msg.MeetID) }, why) {
		return queue.NakNode(why)
	}
	return queue.Aside(sandbox.UnreadMeetKey(msg.MeetID), meetUnreadReason)
}

// meetAnswers asks for what decides a message of meet id to handle, an error where the store
// said nothing. A record gone or not to be read is an answer: its messages settle on it.
func (e *Engine) meetAnswers(ctx context.Context, handle string, id uuid.UUID) error {
	if _, err := e.meets.Get(ctx, id); err != nil && !errors.Is(err, meet.ErrNoMeet) &&
		!errors.Is(err, coord.ErrMeetUnreadable) {
		return err
	}
	_, err := e.runSteers.store.ListActiveForSeat(ctx, handle)
	return err
}

// meetWordAside sets a meet's message to run aside until run's next job opens, it
// leaves the seat or it waits in a meet ([Engine.handBackWords]), under a key of
// its own ([sandbox.MeetWordKey]). One to a run that holds no key now, which left
// meanwhile, was just answered or is about to go on from its wait, is decided again,
// since nothing would readmit it.
func (e *Engine) meetWordAside(ctx context.Context, handle string, run sandbox.PendingRun) queue.Result {
	key := sandbox.MeetWordKey(run.TurnID)
	rt := e.sandbox.Load()
	if rt == nil {
		return queue.NakNode(errors.New("engine: no sandbox to wait for the run on"))
	}
	switch held, err := rt.coordinator.KeyBusy(ctx, handle, key); {
	case err != nil:
		return queue.NakNode(err)
	case !held:
		return queue.NakNode(fmt.Errorf("engine: run %s holds no key a meet's word could wait aside under", run.TurnID))
	}
	return queue.Aside(key, "the run cannot take the meet's message before its next job")
}

// handBackWords hands back the meet words set aside for turn's run as it starts to
// wait in a meet: it waits for them, and hears one with no room in its record. THE
// WORDS ALONE, never the other mail that waits on the run: what the run could not
// take would end each of its waits, one job after the other.
func (e *Engine) handBackWords(ctx context.Context, handle, turn string) {
	rt := e.sandbox.Load()
	if rt == nil {
		return
	}
	if _, err := rt.coordinator.HandBack(context.WithoutCancel(ctx), handle, sandbox.MeetWordKey(turn)); err != nil {
		log.WarnContext(ctx, "meet_words_not_handed_back", "seat", handle, "turn_id", turn, "error", err.Error(),
			"detail", "a meet's word set aside for the run waits for its next job, though it listens now")
	}
}

// meetRoom is rule 5's half of the order on the inbox as it flows: a turn of
// its own where s has room for one, else the seat leaves with why.
// The seat's cap and the turn's own checks ([Engine.meetMayStart]) are the
// ones a meet's call is decided by, and where msg is about a session of the seat's in
// another conversation than m's own, whether m's work may go on in it
// ([Engine.metWork]): its run was at work as msg was sent, and is over now. ITS RUN'S
// ROOM IS TAKEN HERE: asked for again as the turn starts it could be gone, and the
// message would stand in line in a meet that is told nothing.
func (e *Engine) meetRoom(ctx context.Context, m meet.Meet, s meetSeat, msg *types.MeetMessage) meetVerdict {
	switch {
	case s.c.SeatHeldBySandbox:
		return meetVerdict{act: meetLeave, why: meet.ReasonAtCapacity}
	case !s.c.AdmitsTriggers:
		return meetVerdict{act: meetUndecided}
	}
	if msg.Elsewhere {
		p, _ := m.Participant(s.key)
		switch _, _, err := e.metWork(ctx, m, p); {
		case errors.Is(err, errSessionApart), errors.Is(err, errNoSuchSession):
			return meetVerdict{act: meetLeave, why: meet.ReasonEnded}
		case err != nil:
			log.DebugContext(ctx, "meet_wake_undecided", "seat", s.handle, "meet", m.ID.String(), "error", err.Error())
			return meetVerdict{act: meetSilent}
		}
	}
	if why := e.meetMayStart(ctx, s.conversation, s.handle); why != "" {
		return meetVerdict{act: meetLeave, why: why}
	}
	room, err := e.meetRunRoom(ctx, s.handle, "")
	if err != nil {
		return meetVerdict{act: meetLeave, why: claimRefusal(err)}
	}
	return meetVerdict{act: meetStart, room: room}
}

// meetOf is the record of the meet msg is in, an error where it could not be
// read. A meet gone (purged) settles ev unrun, [meet.ErrNoMeet].
func (e *Engine) meetOf(ctx context.Context, handle string, ev *events.Event, msg *types.MeetMessage) (
	meet.Meet, error) {

	m, err := e.meets.Get(ctx, msg.MeetID)
	switch {
	case err == nil && msg.From != "":
		// A WORD STILL OWED IS SENT AHEAD OF A MEMBER'S MESSAGE. Not for the
		// engine's own, whose sender is most likely still at it.
		if unsent := e.sendOwed(ctx, m, wordSaid{}); unsent != nil {
			log.DebugContext(ctx, "meet_word_unsent", "meet", msg.MeetID.String(), "error", unsent.Error())
		}
	case errors.Is(err, meet.ErrNoMeet):
		e.settleMeet(ctx, handle, ev, meetTurn(msg.MeetID))
	case err != nil:
		log.DebugContext(ctx, "meet_wake_undecided", "seat", handle, "meet", msg.MeetID.String(),
			"error", err.Error())
	}
	return m, err
}

// actOnMeet carries v out for ev, message msg to s's participant, answering
// what it did: [meetSilent] where a write it needed did not land.
func (e *Engine) actOnMeet(ctx context.Context, s meetSeat, ev *events.Event, msg *types.MeetMessage,
	m meet.Meet, v meetVerdict) meetAct {

	switch v.act {
	case meetStale:
		if msg.From != "" && !m.Open() {
			log.InfoContext(ctx, "meet_message_unheard", "seat", s.handle, "meet", msg.MeetID.String(), "seq", msg.Seq,
				"for", msg.For, "detail", "the meet closed and no run of the participant is left to read its message")
		}
		e.settleMeet(ctx, s.handle, ev, meetTurn(msg.MeetID))
	case meetLeave:
		if !e.leaveMeet(ctx, msg.MeetID, s.key, v.why) {
			return meetSilent
		}
		if v.run.TurnID != "" {
			e.meetOverFor(ctx, v.run, m.ID)
		}
		e.settleMeet(ctx, s.handle, ev, meetTurn(msg.MeetID))
	case meetNote:
		return e.noteMeet(ctx, s, ev, msg, m, v)
	case meetBeside:
		return e.hearBeside(ctx, s, ev, msg, m, v)
	case meetHeardBy:
		e.settleMeet(ctx, s.handle, ev, v.run.TurnID)
	}
	return v.act
}

// meetHearing is rules 2 and 3 for ev, msg to handle's participant key, over
// the runs of listed, its whole listing, that are key's in m
// ([Engine.heardInMeet]): heard by its run listening in the meet, [meetSilent]
// where its write did not land, else no verdict, for rule 4. One for a run that
// another message carries on already WAITS FOR THE JOB IT OPENS, minutes away.
func (e *Engine) meetHearing(ctx context.Context, handle, key string, ev *events.Event, msg *types.MeetMessage,
	listed []sandbox.PendingRun) func(meet.Meet) (meetVerdict, bool) {

	return func(m meet.Meet) (meetVerdict, bool) {
		stamp, ok := e.meetStamp(ctx, handle, ev, msg, m)
		if !ok {
			return meetVerdict{}, false
		}
		mine := slices.DeleteFunc(slices.Clone(listed), func(run sandbox.PendingRun) bool {
			return !runInMeet(run, m, key)
		})
		run, heard, err := e.heardInMeet(ctx, handle, mine, *msg, stamp)
		switch {
		case errors.Is(err, sandbox.ErrHeardPending) && goesOn(run):
			return meetVerdict{act: meetWaits, run: run}, true
		case err != nil:
			log.DebugContext(ctx, "meet_wake_unheard", "seat", handle, "meet", msg.MeetID.String(),
				"error", err.Error())
			return meetVerdict{act: meetSilent}, true
		case heard:
			return meetVerdict{act: meetHeardBy, run: run}, true
		}
		return meetVerdict{}, false
	}
}

// meetStamp is ev, msg of m to seat handle, as the run it reaches reads it: its
// wake, stamped for that run, naming the meet and the message. false is a
// wake this node cannot build, which no run is handed.
func (e *Engine) meetStamp(ctx context.Context, handle string, ev *events.Event, msg *types.MeetMessage,
	m meet.Meet) (func(sandbox.PendingRun) steer.Wake, bool) {

	o := e.originOf(handle, ev)
	if msg.From != m.Caller.Seat {
		// THE MEET'S CARRIER IS THE CALLER'S: a turn the meet starts works for
		// it, yet another seat's message was not written for it, and that
		// seat's own carrier is not on this node, so its header names nobody.
		o.workingFor = nil
	}
	wake, ok := e.wakeFor(handle, ev, o)
	if !ok {
		return nil, false
	}
	return func(run sandbox.PendingRun) steer.Wake {
		w := e.stamped(wake, run, o, func(as wakeOrigin) bool { return e.writesAsLead(ctx, handle, run, as) })
		w.Meet, w.Seq, w.MeetKind = msg.MeetID.String(), msg.Seq, msg.Kind
		w.MeetSince, w.MeetAwaits = msg.Since, msg.Awaits
		if _, turn, err := meet.ParseKey(msg.From); err == nil && turn != "" {
			// A RUN'S OWN MESSAGE names its writer by its key, the name an
			// answer addresses it by: its seat's name would be the reader's own.
			w.Name = nameCut(msg.From)
		}
		return w
	}, true
}

// noteMeet files ev into v's run as a note for s's participant, joining it to
// the meet in the same write where v says so and taking it out with the
// meet's closing word.
func (e *Engine) noteMeet(ctx context.Context, s meetSeat, ev *events.Event, msg *types.MeetMessage,
	m meet.Meet, v meetVerdict) meetAct {

	handle := s.handle
	stamp, ok := e.meetStamp(ctx, handle, ev, msg, m)
	if !ok {
		e.settleMeet(ctx, handle, ev, meetTurn(msg.MeetID))
		return meetStale
	}
	err := e.fileMeetNote(ctx, msg, stamp, v)
	if fresh, moved := e.meetRunMoved(ctx, v.run, err); moved {
		// THE RUN WAS RELAUNCHED between its listing and the filing: the same
		// participant in a new job, so the note goes into that job at once
		// rather than leaving the seat's queue waiting on a read again.
		v.run, v.joins = fresh, !slices.Contains(fresh.Meets, m.ID)
		err = e.fileMeetNote(ctx, msg, stamp, v)
	}
	switch {
	case err == nil:
	case errors.Is(err, sandbox.ErrRunMeetsFull):
		return e.actOnMeet(ctx, s, ev, msg, m, meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork})
	case errors.Is(err, sandbox.ErrWakesSpent), errors.Is(err, sandbox.ErrWakeTooLarge):
		// NOT DELIVERED, the participant still in the meet: its writer is told
		// so, and the delivery is spent once they are.
		untold := e.tellNotDelivered(ctx, msg, s.key, meetRunFull)
		switch {
		case untold == nil:
		case !errors.Is(untold, errNobodyToTell):
			log.WarnContext(ctx, "meet_not_delivered_untold", "meet", msg.MeetID.String(), "seat", s.key,
				"error", untold.Error(), "detail", "the message is offered again until its writer is told, as "+
					"often as its inbox delivers one")
			return meetSilent
		case errors.Is(err, sandbox.ErrWakesSpent):
			// NEVER LOST UNSAID: without a close or a seat that left, the run would go
			// on in a meet that is over, or wait for an answer nobody was asked for;
			// a member's last message would be missed by a run that never knew of it.
			log.DebugContext(ctx, "meet_word_waits", "seat", handle, "turn_id", v.run.TurnID,
				"meet", msg.MeetID.String(), "seq", msg.Seq)
			return meetWaits
		default:
			log.WarnContext(ctx, "meet_message_unheard", "seat", handle, "meet", msg.MeetID.String(), "seq", msg.Seq,
				"for", msg.For, "error", err.Error(), "detail", "the run's record can never take it, and nobody is "+
					"left in the meet to tell")
		}
		e.settleMeet(ctx, handle, ev, meetTurn(msg.MeetID))
		return meetStale
	default:
		// THE RUN'S RECORD DID NOT ANSWER, or the run is ending: the next read
		// decides again, on the listing it then finds.
		log.DebugContext(ctx, "meet_note_not_filed", "seat", handle, "turn_id", v.run.TurnID,
			"meet", msg.MeetID.String(), "error", err.Error())
		return meetSilent
	}
	if v.joins {
		e.joinMeetRun(ctx, msg.MeetID, s.key, v.run)
	}
	e.settleMeet(ctx, handle, ev, v.run.TurnID)
	return meetNote
}

// hearBeside writes msg, ev's, on v's run, which waits for a person, as what carries it
// on in m beside its question, joining it there where v says so. ITS NEXT JOB'S SLOT IS
// CLAIMED FIRST, so nothing takes it before the run does: the seat leaves where another
// did already, or where the run is in as many meets as it may be. Of a meet that is over
// it hears the closing word alone, and only where it is the one to post what the meet came
// to: whatever else, the meet is taken off it.
func (e *Engine) hearBeside(ctx context.Context, s meetSeat, ev *events.Event, msg *types.MeetMessage,
	m meet.Meet, v meetVerdict) meetAct {

	leaves := func(why meet.Reason) meetAct {
		return e.actOnMeet(ctx, s, ev, msg, m, meetVerdict{act: meetLeave, run: v.run, why: why})
	}
	closing := msg.Kind == types.MeetKindClosing
	unheard := !m.Open() && (!closing || m.Poster() != s.key)
	if unheard {
		e.meetOverFor(ctx, v.run, m.ID)
	}
	stamp, ok := e.meetStamp(ctx, s.handle, ev, msg, m)
	rt := e.sandbox.Load()
	if unheard || !ok || rt == nil {
		e.settleMeet(ctx, s.handle, ev, meetTurn(msg.MeetID))
		return meetStale
	}
	claim, err := rt.coordinator.LendMeetClaim(v.run, m.ID)
	if err != nil && m.Open() {
		return leaves(claimRefusal(err))
	}
	sealed, err := e.runSteers.sealWake(v.run.TurnID, v.run.LaunchID, stamp(v.run))
	outcome := sandbox.HeardNotParked
	if err == nil {
		outcome, err = e.hearInMeet(ctx, s.handle, v.run, sandbox.Hearing{Launch: v.run.LaunchID, Meet: m.ID,
			Wake: &sealed, Closing: closing, Join: v.joins})
	}
	if err == nil && outcome != sandbox.HeardNotParked {
		if v.joins {
			e.joinMeetRun(ctx, m.ID, s.key, v.run)
		}
		e.settleMeet(ctx, s.handle, ev, v.run.TurnID)
		return meetHeardBy
	}
	rt.coordinator.ReleaseMeetClaim(claim)
	switch {
	case errors.Is(err, sandbox.ErrHeardPending):
		return meetWaits
	case errors.Is(err, sandbox.ErrRunMeetsFull):
		return leaves(meet.ReasonBusyOnWork)
	}
	// THE RUN MOVED ON, or its record did not answer: decided again on the listing the next
	// read finds.
	log.DebugContext(ctx, "meet_beside_unheard", "seat", s.handle, "turn_id", v.run.TurnID, "meet", m.ID.String(),
		"seq", msg.Seq, "outcome", string(outcome), "error", err)
	return meetSilent
}

// meetOverFor takes meet id off run: with what it heard there and has not gone on with
// while it waits for a person ([sandbox.Hearing.Closing]), and alone once it was answered.
// Best effort, as [Engine.dropMeet].
func (e *Engine) meetOverFor(ctx context.Context, run sandbox.PendingRun, id uuid.UUID) {
	switch outcome, err := e.runSteers.store.HearInMeet(context.WithoutCancel(ctx), run.TurnID,
		sandbox.Hearing{Launch: run.LaunchID, Meet: id, Closing: true}); {
	case err != nil:
		log.DebugContext(ctx, "meet_kept_on_run", "turn_id", run.TurnID, "meet", id.String(),
			"error", err.Error())
	case outcome == sandbox.HeardNotParked:
		e.dropMeet(ctx, run, id)
	}
}

// fileMeetNote seals stamp's wake for v's run and files it into the run's
// job, joining or leaving the meet in the same write.
func (e *Engine) fileMeetNote(ctx context.Context, msg *types.MeetMessage,
	stamp func(sandbox.PendingRun) steer.Wake, v meetVerdict) error {

	sealed, err := e.runSteers.sealWake(v.run.TurnID, v.run.LaunchID, stamp(v.run))
	if err != nil {
		return err
	}
	_, err = e.runSteers.store.FileWake(ctx, v.run.TurnID, sandbox.WakeFiling{Launch: v.run.LaunchID,
		Wake: sealed, Room: sandbox.RoomMeet,
		Meet: sandbox.MeetMove{ID: msg.MeetID, Join: v.joins, Leave: msg.Kind == types.MeetKindClosing}})
	return err
}

// meetRunMoved is run as its row now reads, true where a filing refused for
// run's job (err) met the same run live in another job: a relaunch.
func (e *Engine) meetRunMoved(ctx context.Context, run sandbox.PendingRun, err error) (sandbox.PendingRun, bool) {
	if !errors.Is(err, sandbox.ErrWakeClosed) {
		return run, false
	}
	fresh, found, gerr := e.runSteers.store.Get(ctx, run.TurnID)
	if gerr != nil || !found || fresh.LaunchID == run.LaunchID || fresh.Ending != nil ||
		!fresh.TakesItems() {
		return run, false
	}
	return fresh, true
}

// joinMeetRun records the participant key names in meet id, in run, after
// the run's row names the meet: a join the record refuses (the meet closed
// meanwhile, the participant left) leaves the note where it is, which the run
// reads as the meet's last word.
func (e *Engine) joinMeetRun(ctx context.Context, id uuid.UUID, key string, run sandbox.PendingRun) {
	var row types.MeetJoined
	at := e.runSteers.now().UTC()
	_, err := e.meets.Update(ctx, id, func(m meet.Meet) (meet.Meet, error) {
		next, joined, err := m.Join(key, meet.HowRun, run.LaunchID, run.TurnID, at)
		row = joined
		return next, err
	})
	switch {
	case err == nil:
		e.publishMeetRow(ctx, meetWriterOf(run), &row)
	case errors.Is(err, meet.ErrNoChange), errors.Is(err, meet.ErrClosed), errors.Is(err, meet.ErrNotParticipant):
	default:
		log.WarnContext(ctx, "meet_join_unrecorded", "seat", key, "meet", id.String(), "turn_id", run.TurnID,
			"error", err.Error(), "detail", "the run holds the meet's message and is not recorded in the meet")
	}
}

// leaveMeet records the participant key names left meet id for why, with its
// row, and tells the rest in it; false where the record could not be
// reached. One out of it already, or a meet closed or gone, is no change, and
// true.
func (e *Engine) leaveMeet(ctx context.Context, id uuid.UUID, key string, why meet.Reason) bool {
	return e.leaveMeetIf(ctx, id, key, why, nil)
}

// leaveMeetIf is [Engine.leaveMeet] where key's place in the meet passes mine
// (nil passes every place): a run's ending leaves only the place its own run
// holds. A leave the rest waited for, or that leaves fewer than two of them, closes the
// meet in the same write ([meet.Meet.LeaveSaid]): the engine's word to whoever is left
// says both, so its run hears the close. One the meet goes on without a word of is
// recorded alone.
func (e *Engine) leaveMeetIf(ctx context.Context, id uuid.UUID, key string, why meet.Reason,
	mine func(meet.Participant) bool) bool {

	var unsaid *types.MeetLeft
	at := e.runSteers.now().UTC()
	m, err := e.changeMeet(ctx, id, func(m meet.Meet) (meet.Meet, error) {
		if p, ok := m.Participant(key); ok && mine != nil && !mine(p) {
			return m, meet.ErrNoChange
		}
		next, row, err := m.LeaveSaid(key, why, at)
		unsaid = row
		return next, err
	}, changedAt(key, meet.StateLeft, at))
	if err == nil && unsaid != nil {
		e.publishMeetRow(ctx, meetWriter{}, unsaid)
	}
	e.sayOwed(ctx, m, wordSaid{})
	switch {
	case err == nil, errors.Is(err, meet.ErrNoChange), errors.Is(err, meet.ErrClosed),
		errors.Is(err, meet.ErrNotParticipant), errors.Is(err, meet.ErrNoMeet):
		return true
	}
	log.DebugContext(ctx, "meet_leave_unrecorded", "seat", key, "meet", id.String(), "error", err.Error())
	return false
}

// meetLeftWord and meetDeclinedWord are the engine's word to the rest of a
// meet on a participant out of it, by its key, worded as the meet tools word
// a reason.
func meetLeftWord(key string, why meet.Reason) string {
	return key + " left: " + builtin.ReasonSaid(why) + "."
}

func meetDeclinedWord(key string, why meet.Reason) string {
	return key + " cannot join: " + builtin.ReasonSaid(why) + "."
}

// meetTurn is the turn a meet's delivery no run took is recorded worked
// under: the meet's, so the ledger says which meet settled it.
func meetTurn(id uuid.UUID) string { return "meet:" + id.String() }

// meetSettled reports whether ev's delivery is recorded worked already.
func (e *Engine) meetSettled(ctx context.Context, handle string, ev *events.Event) bool {
	if e.runSteers.completions == nil {
		return false
	}
	keys := deliveryKeys(ev)
	worked := e.runSteers.completions.Worked(ctx, handle, keys)
	return slices.ContainsFunc(keys, func(key string) bool { return worked[key] })
}

// settleMeet records ev's delivery worked under turnID, so it runs no turn of
// its own when the inbox flows: the ack a held inbox cannot give.
func (e *Engine) settleMeet(ctx context.Context, handle string, ev *events.Event, turnID string) {
	if e.runSteers.completions == nil {
		return
	}
	at := e.runSteers.now().UTC()
	for _, key := range deliveryKeys(ev) {
		if err := e.runSteers.completions.Record(ctx, handle, key, turnID, at); err != nil {
			log.WarnContext(ctx, "meet_wake_unsettled", "seat", handle, "wake_id", ev.ID.String(),
				"error", err.Error(), "detail", "the next read decides it again")
			return
		}
	}
}

// meetSent is what one message's send did: its seq, whom it addressed
// ([meetAddressees]), which of the joined may not have been handed it
// ([Engine.deliverMeet]), and the meet as it left it, closed where it was the last.
type meetSent struct {
	meetAddressed
	Seq     int
	Unheard []string
	Meet    meet.Meet
}

// meetAddressed is every participant a message addressed, by key: the joined, it
// goes to; the called, still to join, whose start tells them what they were not
// sent ([types.MeetMessage.Since]); and those out of the meet, with why.
type meetAddressed struct {
	To     []string
	Called []string
	Absent []meetAbsent
}

// meetAbsent is an addressed participant a message did not go to, by key,
// and why.
type meetAbsent struct {
	Key    string
	Reason meet.Reason
}

// sendMeet numbers msg in m's record, publishes its row as by, and delivers it
// to every joined participant it addresses by key (an empty To is everyone in
// it but its writer). What a participant's message comes to is written with it
// ([meet.Meet.SendSaid]), and the engine's word of that is sent after it whatever became
// of it: to all but its writer, whose own call says the meet is over.
func (e *Engine) sendMeet(ctx context.Context, by meetWriter, m meet.Meet, msg types.MeetMessage) (meetSent, error) {
	return e.sendMeetUnless(ctx, by, m, msg, nil)
}

// sendMeetUnless is [Engine.sendMeet] for a message that hold (nil for none) keeps back
// in the same write, the record as hold leaves it ([meet.Meet.HoldUnread]): nothing is
// numbered then, a seq of 0 and no error. [meet.ErrNoChange] from hold lets it go.
func (e *Engine) sendMeetUnless(ctx context.Context, by meetWriter, m meet.Meet, msg types.MeetMessage,
	hold func(meet.Meet, time.Time) (meet.Meet, error)) (meetSent, error) {

	var seq int
	at := e.runSteers.now().UTC()
	final, err := e.changeMeet(ctx, m.ID, func(cur meet.Meet) (meet.Meet, error) {
		seq = 0
		if hold != nil {
			if held, err := hold(cur, at); !errors.Is(err, meet.ErrNoChange) {
				return held, err
			}
		}
		next, n, err := cur.SendSaid(msg.From, msg.To, msg.AsksAnswer, msg.Kind, at)
		seq = n
		return next, err
	}, func(cur meet.Meet) bool {
		p, in := cur.Participant(msg.From)
		switch {
		case !cur.LastAt.Equal(at):
			seq = 0
			return hold != nil && in && p.At.Equal(at)
		case in:
			seq = p.Spoke
		default:
			seq = cur.Seq
		}
		return true
	})
	defer func() { e.sayOwed(ctx, final, wordSaid{}) }()
	if err != nil || seq == 0 {
		return meetSent{Meet: final}, err
	}
	row := meet.MessageSent(final.ID, seq, msg.From, msg.To, msg.Text, msg.AsksAnswer, msg.Kind)
	e.publishMeetRow(ctx, by, &row)
	said := final.Message(seq, msg.From, msg.FromTurn, msg.To, msg.Text, msg.AsksAnswer, msg.Kind)
	sent := meetSent{meetAddressed: meetAddressees(final, msg.From, msg.To), Seq: seq, Meet: final}
	sent.Unheard, err = e.deliverMeet(ctx, final, said, by, sent.To)
	return sent, err
}

// meetAddressees is whom a message from from to to addresses in m, an empty to
// being everyone but from.
func meetAddressees(m meet.Meet, from string, to []string) meetAddressed {
	var addressed meetAddressed
	for _, p := range m.Participants {
		key := p.Key()
		if !slices.Contains(to, key) && (len(to) > 0 || key == from) {
			continue
		}
		switch p.State {
		case meet.StateJoined:
			addressed.To = append(addressed.To, key)
		case meet.StateCalled:
			addressed.Called = append(addressed.Called, key)
		default:
			addressed.Absent = append(addressed.Absent, meetAbsent{Key: key, Reason: p.Reason})
		}
	}
	return addressed
}

// deliverMeet publishes msg of m to each participant of to, by key, one wake
// each on its seat's inbox naming it ([types.MeetMessage.For]) and the outcome m waits
// for its word on, under the id the meet, seq and key derive, so a retried delivery is
// the same delivery: a partition of its own, decided alone, about the work that
// participant is met on ([Engine.aboutWork]).
// A participant's message is one hop past by, its writer's seat, as a meet's start is
// past its caller, so a turn it starts is held to the depth cap, and so is a person's
// ([meetWriter.Person]); the engine's word carries no hop and starts no turn. It
// answers who may not have been handed it, by key, with why: a wake whose publish got
// no answer may be there.
func (e *Engine) deliverMeet(ctx context.Context, m meet.Meet, msg types.MeetMessage, by meetWriter,
	to []string) ([]string, error) {

	if e.backends == nil || e.backends.Queue == nil {
		return to, errors.New("engine: no broker to deliver a meet's message on")
	}
	var (
		unheard []string
		errs    []error
	)
	missed := func(key string, err error) { unheard, errs = append(unheard, key), append(errs, err) }
	for _, key := range to {
		seat, _, err := meet.ParseKey(key)
		if err != nil {
			missed(key, err)
			continue
		}
		id, err := e.seatID(seat)
		if err != nil {
			missed(key, err)
			continue
		}
		p, _ := m.Participant(key)
		msg = e.aboutWork(ctx, m, p, msg)
		msg.For, msg.Awaits = key, m.Awaits(key)
		ev := events.New(msg, tracing.TraceOf(ctx))
		ev.ID = meetDeliveryID(m, msg.Seq, key)
		ev.Source = by.source()
		ev.DelegationDepth, ev.DelegationChain, ev.ParentTurnID = by.Depth, slices.Clone(by.Chain), msg.FromTurn
		if by.Seat != "" {
			ev.DelegationDepth, ev.DelegationChain = by.Depth+1, chainWith(by.Chain, by.Seat)
		}
		notify.Stamp(ev, notify.Fallback(ev.ID.String()), msg.Conversation)
		if err := e.backends.Queue.Publish(ctx, topics.AgentInbox(id), ev); err != nil {
			missed(key, err)
		}
	}
	return unheard, errors.Join(errs...)
}

// meetDeliveryID is the id of the wake that hands message seq of m to the
// participant key names, the same however often it is sent.
func meetDeliveryID(m meet.Meet, seq int, key string) uuid.UUID {
	return uuid.NewSHA1(meetWakeNamespace, []byte(m.ID.String()+"/"+strconv.Itoa(seq)+"/"+key))
}

// meetWakeNamespace is the namespace of [meetDeliveryID].
var meetWakeNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("crewlet.meet.message"))

// meetRunFull and meetRunUnreached say, of a participant in the meet, that it did not
// get a message, by its number, and why.
const (
	meetRunFull      = "did not get message %d: its run holds every note it may"
	meetRunUnreached = "may not have got message %d: it could not be handed to its run"
)

// errNobodyToTell is a message its run did not get whose writer cannot be told
// so: the engine's own word, which has none, any in a meet that is over, where
// nothing more is said, or that of a person the meet's record names no more.
var errNobodyToTell = errors.New("engine: nobody can be told that a meet's message was not delivered")

// tellNotDelivered tells msg's writer that the participant key names did not
// get it, and why: the engine's word through the meet, to them alone, which a person
// reads on its page. An error is nobody told: [errNobodyToTell], or a record that did
// not answer. A word that was numbered and not published is in the meet, where they
// read it.
func (e *Engine) tellNotDelivered(ctx context.Context, msg *types.MeetMessage, key, why string) error {
	switch {
	case msg.From == "":
		return errNobodyToTell
	case e.meets == nil:
		return nil
	}
	m, err := e.meets.Get(ctx, msg.MeetID)
	switch {
	case errors.Is(err, meet.ErrNoMeet):
		return nil
	case err != nil:
		return fmt.Errorf("engine: read meet %s: %w", msg.MeetID, err)
	case !m.Open():
		return errNobodyToTell
	}
	text := key + " " + fmt.Sprintf(why, msg.Seq) + ". It is still in the meet."
	sent, err := e.sendMeet(ctx, meetWriter{}, m, types.MeetMessage{To: []string{msg.From}, Text: text})
	switch {
	case err == nil, errors.Is(err, meet.ErrNoMeet):
	case errors.Is(err, meet.ErrClosed), errors.Is(err, meet.ErrNotParticipant):
		return errNobodyToTell
	case sent.Seq > 0:
		log.WarnContext(ctx, "meet_word_unpublished", "meet", msg.MeetID.String(), "seq", sent.Seq,
			"to", msg.From, "error", err.Error())
	default:
		return fmt.Errorf("engine: tell %s in meet %s: %w", msg.From, msg.MeetID, err)
	}
	return nil
}

// meetsIn is the meets evs start a turn in: a meet's start, or a message of
// one, in order, each once ([turnctx.Turn.Meets]).
func meetsIn(evs []*events.Event) []uuid.UUID {
	var out []uuid.UUID
	for _, ev := range evs {
		var id uuid.UUID
		if msg, ok := meetWake(ev); ok {
			id = msg.MeetID
		} else if start, ok := events.DataAs[*types.MeetStart](ev); ok && start != nil {
			id = start.MeetID
		}
		if id != uuid.Nil && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// startsElsewhere reports whether evs start a turn that a meet has in another conversation
// than its own ([types.MeetMessage.Elsewhere]).
func startsElsewhere(evs []*events.Event) bool {
	return slices.ContainsFunc(evs, func(ev *events.Event) bool {
		if msg, ok := meetWake(ev); ok {
			return msg.Elsewhere
		}
		start, ok := events.DataAs[*types.MeetStart](ev)
		return ok && start != nil && start.Message.Elsewhere
	})
}

// joinMeetTurn records the turn runID of handle, which a meet's message started
// (rule 5), as the seat's in that meet: the record then names the run its
// next messages reach. A seat no longer joined is left as it is: a turn never
// brings back a seat that left.
func (e *Engine) joinMeetTurn(ctx context.Context, handle, runID string, evs []*events.Event) {
	for _, ev := range evs {
		msg, ok := meetWake(ev)
		if !ok {
			continue
		}
		var row types.MeetJoined
		at := e.runSteers.now().UTC()
		_, err := e.meets.Update(ctx, msg.MeetID, func(m meet.Meet) (meet.Meet, error) {
			if p, ok := m.Participant(handle); !ok || p.State != meet.StateJoined {
				return m, meet.ErrNoChange
			}
			next, joined, err := m.Join(handle, meet.HowStarted, "", runID, at)
			row = joined
			return next, err
		})
		switch {
		case err == nil:
			e.publishMeetRow(ctx, meetWriter{Seat: handle, TurnID: runID}, &row)
		case errors.Is(err, meet.ErrNoChange), errors.Is(err, meet.ErrClosed), errors.Is(err, meet.ErrNoMeet):
		default:
			log.WarnContext(ctx, "meet_turn_unrecorded", "seat", handle, "meet", msg.MeetID.String(),
				"run_id", runID, "error", err.Error(), "detail", "the turn runs; the meet names the seat's last run")
		}
	}
}
