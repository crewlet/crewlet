package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// The meets an executor's run calls or is called to (docs/concepts/meets.md),
// as its tools reach them: every refusal and every answer is decided here, on
// the meet's record and the runs' rows, through the engine's one path for each
// step (the call, the send, the wait, the leave and the end); the tools only
// word the call.

// meetDesk is the engine's [builtin.MeetDesk] and the runner's [runner.Meets].
type meetDesk struct {
	engine  *Engine
	entries []tools.Entry
}

var (
	_ builtin.MeetDesk = (*meetDesk)(nil)
	_ runner.Meets     = (*meetDesk)(nil)
)

// newMeetDesk is the desk and its seven tools, nil without an engine.
func newMeetDesk(e *Engine) *meetDesk {
	if e == nil {
		return nil
	}
	d := &meetDesk{engine: e}
	d.entries = builtin.NewMeetTools(d)
	return d
}

// Entries is the seven meet tools, `call_meet` first.
func (d *meetDesk) Entries() []tools.Entry { return d.entries }

// MayCall reports whether the run of t may call a meet now: its call would
// start colleagues' turns within the delegation depth limit, as an ask's
// would, and the chart lets its seat call at least one agent colleague
// ([reachesIn]). Asked once, at launch: the offer is fixed for the run's life.
func (d *meetDesk) MayCall(ctx context.Context, t *turnctx.Turn) bool {
	c := d.engine.Company()
	if t == nil || t.Seat == nil || c == nil || c.Org == nil || c.Config == nil {
		return false
	}
	if turn.CheckDepth(t.Depth+1, c.Config.TurnEngine.DelegationDepthLimit) != nil {
		return false
	}
	from := t.Seat.Handle()
	for seat := range c.Org.AllRoles() {
		if ok, err := reachesIn(ctx, c.Org, from, seat.Handle(), d.engine.FleetTime()); err != nil {
			log.WarnContext(ctx, "meet_call_undecided", "seat", from, "error", err.Error(),
				"detail", "whether the seat may call a meet could not be decided, so it is not offered")
			return false
		} else if ok {
			return true
		}
	}
	return false
}

// Call calls a meet from t's run ([Engine.callMeet]): the meet it started, or
// none where a needed colleague could not join, with every seat's answer.
func (d *meetDesk) Call(ctx context.Context, t *turnctx.Turn, job string, call builtin.MeetCall) (
	builtin.MeetCalled, error) {

	const tool = builtin.CallMeetTool
	if _, err := d.runOf(ctx, tool, t, job, ""); err != nil {
		return builtin.MeetCalled{}, err
	}
	needed := make(map[string]bool, len(call.Colleagues)+len(call.Runs))
	seats := make([]meetInvite, 0, len(call.Colleagues)+len(call.Runs))
	for _, c := range call.Colleagues {
		needed[c.Seat] = needed[c.Seat] || c.Needed
		seats = append(seats, meetInvite{Seat: c.Seat, Session: c.Session, Needed: c.Needed})
	}
	for _, r := range call.Runs {
		in := meetInvite{Seat: t.Seat.Handle(), Run: r.Turn, Needed: r.Needed}
		needed[in.key()] = needed[in.key()] || r.Needed
		seats = append(seats, in)
	}
	called, err := d.engine.callMeet(ctx, meetCalling{Turn: t.RunID, Summary: call.Summary,
		Message: call.Message, AsksAnswer: call.AsksAnswer, Seats: seats})
	var runRefused *meetRunRefused
	switch {
	case errors.As(err, &runRefused):
		return builtin.MeetCalled{}, d.refuse(ctx, tool, t, "", builtin.MeetRefusedInvalid, runRefused.said)
	case errors.Is(err, sandbox.ErrRunMeetsFull):
		return builtin.MeetCalled{}, d.refuse(ctx, tool, t, "", builtin.MeetRefusedMeetsFull, fmt.Sprintf(
			"Your run is in %d meets, as many as a run may be: leave or close one before you call another.",
			sandbox.MaxRunMeets))
	case err != nil:
		return builtin.MeetCalled{}, d.fail(ctx, tool, t, "", err)
	}
	out := builtin.MeetCalled{Seats: make([]builtin.MeetSeat, 0, len(called.Seats))}
	for _, s := range called.Seats {
		out.Seats = append(out.Seats, builtin.MeetSeat{Seat: s.Seat, Needed: needed[s.Seat], State: s.State,
			How: s.How, On: s.On, Reason: s.Reason})
	}
	if called.Meet == nil {
		d.count(ctx, tool, meetCallNotStarted, t, "", nil)
		return out, nil
	}
	out.Meet, out.Closed, out.Unheard = called.Meet.ID, called.Closed, called.Unheard
	outcome := meetCallStarted
	if out.Closed {
		outcome = meetCallNotStarted
	}
	d.count(ctx, tool, outcome, t, out.Meet.String(), nil)
	return out, nil
}

// Speak sends said to meet id from t's run ([Engine.sendMeet]). A `to` naming
// the speaker, a seat the meet never called or a person who has not spoken in it is
// refused before anything is numbered. A message numbered whose delivery failed is in the meet: its
// error says so, so the speaker reads the meet rather than say it again.
func (d *meetDesk) Speak(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID,
	said builtin.MeetSaid) (builtin.MeetSpoken, error) {

	const tool = builtin.SpeakInMeetTool
	in, err := d.placeOf(ctx, tool, t, job, id)
	if err != nil {
		return builtin.MeetSpoken{}, err
	}
	var people []string
	for _, to := range said.To {
		_, called := in.meet.Participant(to)
		if _, spoke := in.meet.Person(to); spoke {
			people = append(people, to)
		} else if to == in.key || !called {
			return builtin.MeetSpoken{}, d.refuse(ctx, tool, t, id.String(), builtin.MeetRefusedInvalid,
				"`to` names "+to+", who is not one of the others in this meet, nor a person who spoke in it: leave "+
					"`to` out to speak to everyone in it.")
		}
	}
	sent, err := d.say(ctx, tool, t, in, in.message(said.To, said.Text, said.AsksAnswer, ""), nil)
	if err != nil {
		return builtin.MeetSpoken{}, err
	}
	out := builtin.MeetSpoken{Seq: sent.Seq, To: sent.To, Called: sent.Called, People: people,
		Closing: d.closing(ctx, in, sent.Meet), Awaits: sent.Meet.Awaits(in.key)}
	for _, a := range sent.Absent {
		out.Absent = append(out.Absent, builtin.MeetAbsent{Seat: a.Key, Reason: a.Reason})
	}
	d.count(ctx, tool, meetCallSent, t, id.String(), nil)
	return out, nil
}

// say sends msg from in ([Engine.sendMeetUnless]), a refusal and a message not every
// run it went to was handed told as tool's.
func (d *meetDesk) say(ctx context.Context, tool string, t *turnctx.Turn, in meetPlace, msg types.MeetMessage,
	hold func(meet.Meet, time.Time) (meet.Meet, error)) (meetSent, error) {

	id := in.meet.ID
	if err := d.mayBeHeard(ctx, tool, t, in); err != nil {
		return meetSent{}, err
	}
	sent, err := d.engine.sendMeetUnless(ctx, meetWriterOf(in.run), in.meet, msg, hold)
	switch {
	case errors.Is(err, meet.ErrOutcomeStands):
		return sent, d.refuse(ctx, tool, t, id.String(), builtin.MeetRefusedOutcomeStands, fmt.Sprintf(
			"%s has put that meet's outcome, in message %d: say whether you are done with it, or what is missing "+
				"in it, with `%s`.", sent.Meet.Outcome.By, sent.Meet.Outcome.Seq, builtin.AnswerMeetOutcomeTool))
	case err != nil && sent.Seq == 0:
		return sent, d.refused(ctx, tool, t, in.run, id, err)
	case err != nil:
		return sent, d.fail(ctx, tool, t, id.String(), fmt.Errorf(
			"engine: message %d is in meet %s, and not every run it went to was handed it: %w", sent.Seq, id, err))
	}
	return sent, nil
}

// mayBeHeard refuses in's words where those of somebody outside the company came with its run's work since it
// joined: the others there work without them, and would hear them as a colleague's ([mayMeet]). It still hears them,
// says whether it is done, and leaves.
func (d *meetDesk) mayBeHeard(ctx context.Context, tool string, t *turnctx.Turn, in meetPlace) error {
	if mayJoinFor(runsFor(in.run), whomOf(in.meet.WorkingFor)) {
		return nil
	}
	return d.refuse(ctx, tool, t, in.meet.ID.String(), builtin.MeetRefusedApart, "Nothing was said: since you joined that "+
		"meet somebody outside the company has written in the conversation that your work is about, and the others' work "+
		"there came without their words. Leave it with `"+builtin.LeaveMeetTool+"` and no `why`, and if you still need "+
		"the others, call a new one.")
}

// closing is the closing word of m, which in's own call closed, as it tells in of it
// ([Engine.toldClosed]); nil for a meet still open.
func (d *meetDesk) closing(ctx context.Context, in meetPlace, m meet.Meet) *builtin.MeetMessage {
	if m.Open() {
		return nil
	}
	said := meetMessageOf(d.engine.toldClosed(ctx, in.run, m, in.key))
	return &said
}

// Wait is t's job waiting in meet id ([Engine.waitInMeet]): held up to bound,
// or parked.
func (d *meetDesk) Wait(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID, park bool,
	bound time.Duration) (builtin.MeetHeard, error) {

	const tool = builtin.WaitInMeetTool
	if err := d.ready(ctx, tool, t, id.String()); err != nil {
		return builtin.MeetHeard{}, err
	}
	waited, err := d.engine.waitInMeet(ctx, t.RunID, job, id, park, bound)
	out := meetHeardOf(waited)
	switch {
	case errors.Is(err, meet.ErrEveryoneWaits):
		return builtin.MeetHeard{}, d.refuse(ctx, tool, t, id.String(), builtin.MeetRefusedEveryoneWaits,
			"Nobody else in that meet would speak while you wait."+builtin.OthersSaid(out)+" Say what they need, or "+
				"go on with your work: a message reaches you as a note at your next step.")
	case errors.Is(err, meet.ErrAwaited):
		reason, said := meetRefusalOf(err)
		return builtin.MeetHeard{}, d.refuse(ctx, tool, t, id.String(), reason, said+builtin.AskedSaid(out))
	case err != nil:
		// NO RUN IS NAMED: only a closed meet is taken off one, and a wait in it
		// hears the closing word rather than a refusal.
		return builtin.MeetHeard{}, d.refused(ctx, tool, t, sandbox.PendingRun{}, id, err)
	}
	d.count(ctx, tool, meetCallOutcome(out.Ended), t, id.String(), nil)
	return out, nil
}

// meetHeardOf is waited as the tools answer it.
func meetHeardOf(waited meetWaited) builtin.MeetHeard {
	out := builtin.MeetHeard{Ended: builtin.MeetWaitEnd(waited.Ended), Outcome: waited.Stands.Outcome,
		Awaits: waited.Stands.Awaits, Others: waited.Stands.Others, Asked: waited.Stands.Asked}
	for _, h := range waited.Heard {
		msg := meetMessageOf(h.msg)
		msg.Relation = h.wake.WriterIs()
		out.Messages = append(out.Messages, msg)
	}
	return out
}

// meetMessageOf is msg as the tools answer it.
func meetMessageOf(msg types.MeetMessage) builtin.MeetMessage {
	return builtin.MeetMessage{Seq: msg.Seq, From: msg.From, FromKind: msg.FromKind, To: msg.To, Kind: msg.Kind,
		Text: msg.Text, AsksAnswer: msg.AsksAnswer}
}

// Leave takes t's run's participant out of meet id ([Engine.leaveMeetIf]), why
// said first as its own message where it gave one, and the meet off its row. A why
// that reached not everybody holds up no leave: it answers who may not have it. One
// that was the meet's last message leaves nothing to leave.
func (d *meetDesk) Leave(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID, why string) (
	builtin.MeetGone, error) {

	const tool = builtin.LeaveMeetTool
	in, err := d.placeOf(ctx, tool, t, job, id)
	if err != nil {
		return builtin.MeetGone{}, err
	}
	var gone builtin.MeetGone
	if why != "" {
		if err := d.mayBeHeard(ctx, tool, t, in); err != nil {
			return builtin.MeetGone{}, err
		}
		// THE REASON IS THE SEAT'S WORDS, so it is the seat's message, fenced
		// as its own: the engine's word that it left carries none of them.
		sent, err := d.engine.sendMeet(ctx, meetWriterOf(in.run), in.meet, in.message(nil, why, false, ""))
		switch {
		case err != nil && sent.Seq == 0:
			return builtin.MeetGone{}, d.refused(ctx, tool, t, in.run, id, err)
		case err != nil:
			log.WarnContext(ctx, "meet_leaving_reason_undelivered", "meet", id.String(), "seq", sent.Seq,
				"to", sent.Unheard, "error", err.Error(), "detail", "the leave goes on, and its answer names them")
		}
		gone = builtin.MeetGone{Unheard: sent.Unheard, Closing: d.closing(ctx, in, sent.Meet)}
	}
	if !d.engine.leaveMeetIf(ctx, id, in.key, meet.ReasonLeft, func(p meet.Participant) bool {
		return p.TurnID == in.run.TurnID
	}) {
		return builtin.MeetGone{}, d.fail(ctx, tool, t, id.String(), fmt.Errorf(
			"engine: meet %s's record could not be reached", id))
	}
	d.engine.dropMeet(ctx, in.run, id)
	d.count(ctx, tool, meetCallLeft, t, id.String(), nil)
	return gone, nil
}

// PutOutcome puts outcome to everyone in meet id, by which t's run is done with it
// ([meet.Meet.SendSaid]), as a message of its own ([meetDesk.say]); held over what was
// said to that run and never handed to it ([meetDesk.held]).
func (d *meetDesk) PutOutcome(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID, outcome string) (
	builtin.MeetEnding, error) {

	const tool = builtin.CloseMeetTool
	in, err := d.placeOf(ctx, tool, t, job, id)
	if err != nil {
		return builtin.MeetEnding{}, err
	}
	read, err := d.engine.meetRead(ctx, in.run, in.meet, in.key)
	if err != nil {
		return builtin.MeetEnding{}, d.refused(ctx, tool, t, in.run, id, err)
	}
	sent, err := d.say(ctx, tool, t, in, in.message(nil, outcome, false, types.MeetKindOutcome),
		func(cur meet.Meet, at time.Time) (meet.Meet, error) { return in.unread(cur, read, at) })
	switch {
	case err != nil:
		return builtin.MeetEnding{}, err
	case sent.Seq == 0:
		return d.held(ctx, tool, t, in, sent.Meet, read)
	}
	d.count(ctx, tool, meetCallPut, t, id.String(), nil)
	return builtin.MeetEnding{Seq: sent.Seq, Heard: d.standing(ctx, in, sent.Meet)}, nil
}

// SayMissing says to everyone in meet id what t's run still misses in its outcome.
func (d *meetDesk) SayMissing(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID, missing string) (
	builtin.MeetEnding, error) {

	const tool = builtin.AnswerMeetOutcomeTool
	in, err := d.placeOf(ctx, tool, t, job, id)
	if err != nil {
		return builtin.MeetEnding{}, err
	}
	sent, err := d.say(ctx, tool, t, in, in.message(nil, missing, false, types.MeetKindMissing), nil)
	if err != nil {
		return builtin.MeetEnding{}, err
	}
	d.count(ctx, tool, meetCallMissing, t, id.String(), nil)
	return builtin.MeetEnding{Seq: sent.Seq, Heard: d.standing(ctx, in, sent.Meet)}, nil
}

// SayDone says that t's run is done with the outcome standing in meet id
// ([meet.Meet.DoneSaid]). Said again, it changes nothing and answers how the meet stands.
func (d *meetDesk) SayDone(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID) (
	builtin.MeetEnding, error) {

	return d.end(ctx, builtin.AnswerMeetOutcomeTool, meetCallDone, t, job, id,
		func(cur meet.Meet, key string, at time.Time) (meet.Meet, *types.MeetDone, error) {
			next, row, err := cur.DoneSaid(key, at)
			return next, &row, err
		})
}

// CloseNow closes meet id on the outcome standing in it, whoever is not done with it
// ([meet.Meet.CloseNow]).
func (d *meetDesk) CloseNow(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID) (
	builtin.MeetEnding, error) {

	return d.end(ctx, builtin.CloseMeetTool, meetCallClosed, t, job, id,
		func(cur meet.Meet, key string, at time.Time) (meet.Meet, *types.MeetDone, error) {
			next, err := cur.CloseNow(key, at)
			return next, nil, err
		})
}

// end is change, which brings meet id nearer its end, made from t's run in one write
// with the hold on what was said to it and never handed to it ([meetDesk.held]): its
// row published as the run's, then every word the write owes.
func (d *meetDesk) end(ctx context.Context, tool string, counted meetCallOutcome, t *turnctx.Turn, job string,
	id uuid.UUID, change func(meet.Meet, string, time.Time) (meet.Meet, *types.MeetDone, error)) (
	builtin.MeetEnding, error) {

	in, err := d.placeOf(ctx, tool, t, job, id)
	if err != nil {
		return builtin.MeetEnding{}, err
	}
	read, err := d.engine.meetRead(ctx, in.run, in.meet, in.key)
	if err != nil {
		return builtin.MeetEnding{}, d.refused(ctx, tool, t, in.run, id, err)
	}
	var (
		row  *types.MeetDone
		held bool
	)
	at := d.engine.runSteers.now().UTC()
	final, err := d.engine.changeMeet(ctx, id, func(cur meet.Meet) (next meet.Meet, err error) {
		row, held = nil, false
		if next, err = in.unread(cur, read, at); !errors.Is(err, meet.ErrNoChange) {
			held = err == nil
			return next, err
		}
		next, row, err = change(cur, in.key, at)
		return next, err
	}, func(cur meet.Meet) bool {
		return cur.ClosedAt.Equal(at) || changedAt(in.key, meet.StateJoined, at)(cur)
	})
	switch {
	case errors.Is(err, meet.ErrNoChange):
		row = nil // SAID ALREADY: how the meet stands is still the answer.
	case err != nil:
		d.engine.sayOwed(ctx, final, wordSaid{})
		return builtin.MeetEnding{}, d.refused(ctx, tool, t, in.run, id, err)
	case held:
		return d.held(ctx, tool, t, in, final, read)
	case row != nil:
		d.engine.publishMeetRow(ctx, meetWriterOf(in.run), row)
	}
	d.engine.sayOwed(ctx, final, wordSaid{at: final.ClosedAt, by: meetWriterOf(in.run)})
	d.count(ctx, tool, counted, t, id.String(), nil)
	return builtin.MeetEnding{Heard: d.standing(ctx, in, final)}, nil
}

// standing is what a call of in's that waits for nothing hears back of m: Crewlet's
// closing word where it is over, else how it stands.
func (d *meetDesk) standing(ctx context.Context, in meetPlace, m meet.Meet) builtin.MeetHeard {
	if said := d.closing(ctx, in, m); said != nil {
		return builtin.MeetHeard{Messages: []builtin.MeetMessage{*said}}
	}
	return meetHeardOf(meetWaited{Stands: d.engine.meetStands(ctx, m, in.key, true)})
}

// meetHeldHears is how long a call that was held waits for what its caller had not been
// handed. A nudge brings a message as it is said; one whose nudge was missed waits for
// the held inbox's next read ([routeMeetBackstop]), and half as long again leaves that
// read time to hand it over. Past it the caller reads it in the meet.
const meetHeldHears = routeMeetBackstop * 3 / 2

// held is a call of in's, in t, that m kept back ([meet.Meet.HoldUnread]): something was
// said there to in past message read, the last its run had been handed. It is answered
// with what comes of it within [meetHeldHears], as a wait in the meet is, Crewlet's own
// word sent first where m still owes it.
func (d *meetDesk) held(ctx context.Context, tool string, t *turnctx.Turn, in meetPlace, m meet.Meet, read int) (
	builtin.MeetEnding, error) {

	d.engine.sayOwed(ctx, m, wordSaid{})
	waited, err := d.engine.hearMeet(ctx, in.run, m.ID, in.key, meetHeldHears)
	if err != nil {
		return builtin.MeetEnding{}, d.refused(ctx, tool, t, in.run, m.ID, err)
	}
	d.count(ctx, tool, meetCallUnread, t, m.ID.String(), nil)
	return builtin.MeetEnding{Held: true, After: read, Heard: meetHeardOf(waited)}, nil
}

// Read is meet id as its rows across the fleet hold it ([eventfan.Fleet.Meet]),
// the record's seats where it is kept still, for a seat that called it or was
// called to it, from any run of it. Where a node keeping the history did not
// answer, a meet found is said to be incomplete, and one not found is
// [builtin.ErrMeetUnheard], never unknown: it may be in that node's part.
func (d *meetDesk) Read(ctx context.Context, t *turnctx.Turn, id uuid.UUID, after int) (builtin.MeetRead, error) {
	const tool = builtin.ReadMeetTool
	detail, coverage, err := d.engine.History().Meet(ctx, id)
	if err != nil {
		return builtin.MeetRead{}, d.fail(ctx, tool, t, id.String(), err)
	}
	var record *meet.Meet
	switch m, err := d.engine.meets.Get(ctx, id); {
	case err == nil:
		record = &m
	case !errors.Is(err, meet.ErrNoMeet):
		log.DebugContext(ctx, "seat_meet_record_unread", "meet_id", id.String(), "error", err.Error())
	}
	read, found := meetReadOf(id, detail.Rows, record, after)
	seat := t.Seat.Handle()
	switch {
	case !found && !coverage.Complete:
		return builtin.MeetRead{}, d.fail(ctx, tool, t, id.String(), fmt.Errorf("engine: read meet %s, "+
			"unanswered by %s: %w", id, words.And(coverage.Missing()), builtin.ErrMeetUnheard))
	case !found:
		return builtin.MeetRead{}, d.refuse(ctx, tool, t, id.String(), builtin.MeetRefusedUnknown,
			"No meet has that id: check the id the call answered.")
	case seat != read.CalledBy && !slices.ContainsFunc(read.Participants, func(p builtin.MeetSeat) bool {
		return types.MeetSeatOf(p.Seat) == seat
	}):
		return builtin.MeetRead{}, d.refuse(ctx, tool, t, id.String(), builtin.MeetRefusedNotIn,
			"Your seat neither called that meet nor was called to it, so it reads none of it.")
	}
	switch {
	case !coverage.Complete:
		read.Incomplete = meetReadUnheard
	case detail.Cut:
		read.Incomplete = meetReadCut
	}
	d.count(ctx, tool, meetCallRead, t, id.String(), nil)
	return read, nil
}

// meetReadUnheard and meetReadCut are a read's [builtin.MeetRead.Incomplete]:
// a node keeping the history that did not answer, and rows past one read's
// bound or this build's reading.
const (
	meetReadUnheard = "A node that keeps the company's history did not answer, so messages or seats of this " +
		"meet may be missing: read it again shortly for the rest."
	meetReadCut = "Only part of this meet could be read: some of its rows were past what one read carries, " +
		"or written by a newer build."
)

// meetReadOf is meet id as rows hold it, the messages past after, its
// participants by key ([meet.Participant.Key]) the record's where it is kept
// still (it alone says which were needed), and whether anything of it was
// found. A row this build cannot read cuts it.
func meetReadOf(id uuid.UUID, rows []store.EventRecord, record *meet.Meet, after int) (builtin.MeetRead, bool) {
	out := builtin.MeetRead{Meet: id.String(), Participants: []builtin.MeetSeat{}, Messages: []builtin.MeetMessage{}}
	found := false
	var closed types.MeetClosed
	place := func(seat, run string) *builtin.MeetSeat {
		key := meet.Participant{Seat: seat, Run: run}.Key()
		if i := slices.IndexFunc(out.Participants, func(p builtin.MeetSeat) bool { return p.Seat == key }); i >= 0 {
			return &out.Participants[i]
		}
		out.Participants = append(out.Participants, builtin.MeetSeat{Seat: key, State: meet.StateCalled})
		return &out.Participants[len(out.Participants)-1]
	}
	for _, row := range rows {
		var ev events.Event
		if err := json.Unmarshal(row.Payload, &ev); err != nil || ev.Data == nil {
			out.Incomplete = meetReadCut
			continue
		}
		found = true
		at := row.Time.UTC()
		switch r := ev.Data.(type) {
		case *types.MeetCalled:
			out.Summary, out.CalledBy, out.OpenedAt = r.Summary, r.Caller, at
			caller := place(r.Caller, "")
			caller.State, caller.How = meet.StateJoined, meet.HowRun
			for _, seat := range r.Seats {
				place(seat, "")
			}
			for _, run := range r.Runs {
				place(r.Caller, run).How = meet.HowRun
			}
		case *types.MeetJoined:
			p := place(r.Seat, r.Run)
			p.State, p.How, p.Reason = meet.StateJoined, meet.How(r.How), ""
		case *types.MeetDeclined:
			p := place(r.Seat, r.Run)
			p.State, p.Reason = meet.StateDeclined, meet.Reason(r.Reason)
		case *types.MeetLeft:
			p := place(r.Seat, r.Run)
			p.State, p.Reason = meet.StateLeft, meet.Reason(r.Reason)
		case *types.MeetMessageSent:
			if r.Kind == types.MeetKindOutcome {
				out.Outcome = r.Seq // THE LAST ONE STANDS, and messages come in their order.
			}
			if r.Seq > after {
				out.Messages = append(out.Messages, builtin.MeetMessage{Seq: r.Seq, From: r.Sender,
					FromKind: r.SenderKind, To: r.To, Kind: r.Kind, Text: r.Content, AsksAnswer: r.AsksAnswer, At: at})
			}
		case *types.MeetClosed:
			closed = *r
			out.ClosedAt, out.ClosedBy, out.CloseReason = at, r.ClosedBy, meet.CloseReason(r.CloseReason)
		}
	}
	if record == nil {
		for i, p := range out.Participants {
			out.Participants[i].Done = closed.OutcomeSeq > 0 && p.State == meet.StateJoined &&
				!slices.Contains(closed.Without, p.Seat)
		}
		return out, found
	}
	out.Summary, out.CalledBy = cmp.Or(out.Summary, record.Summary), cmp.Or(out.CalledBy, record.Caller.Seat)
	out.OpenedAt = cmp.Or(out.OpenedAt, record.OpenedAt)
	if !record.Open() && out.ClosedAt.IsZero() {
		out.ClosedAt, out.ClosedBy, out.CloseReason = record.ClosedAt, record.ClosedBy, record.CloseReason
	}
	if record.Outcome != nil {
		out.Outcome = record.Outcome.Seq
	}
	out.Participants = out.Participants[:0]
	for _, p := range record.Participants {
		how := p.How
		if p.Run != "" {
			how = meet.HowRun
		}
		out.Participants = append(out.Participants, builtin.MeetSeat{Seat: p.Key(), Needed: p.Needed,
			State: p.State, How: how, Reason: p.Reason, Done: record.IsDone(p)})
	}
	return out, true
}

// ready refuses a call on a node that keeps no run rows or meets: the desk
// acts on both.
func (d *meetDesk) ready(ctx context.Context, tool string, t *turnctx.Turn, id string) error {
	if d.engine.runSteers == nil || d.engine.meets == nil {
		return d.fail(ctx, tool, t, id, errors.New("engine: this node keeps no run rows or meets"))
	}
	return nil
}

// runOf is t's run as the store holds it, for a call made in its job job: the
// refusal of a job no longer running, whose calls act in no meet.
func (d *meetDesk) runOf(ctx context.Context, tool string, t *turnctx.Turn, job, id string) (
	sandbox.PendingRun, error) {

	if err := d.ready(ctx, tool, t, id); err != nil {
		return sandbox.PendingRun{}, err
	}
	run, found, err := d.engine.runSteers.store.Get(ctx, t.RunID)
	switch {
	case err != nil:
		return sandbox.PendingRun{}, d.fail(ctx, tool, t, id, fmt.Errorf("engine: reading run %s: %w", t.RunID,
			err))
	case !found || run.Ending != nil || run.LaunchID != job:
		return sandbox.PendingRun{}, d.refuse(ctx, tool, t, id, builtin.MeetRefusedCallerDone,
			"Your job is no longer running, so it acts in no meet.")
	}
	return run, nil
}

// meetPlace is a call's place in a meet: the run that makes it, the meet as the call
// found it, and the key of the participant the run speaks as there ([meetSpeaker]).
type meetPlace struct {
	run  sandbox.PendingRun
	meet meet.Meet
	key  string
}

// message is what p says in its meet, to to (empty for everyone), of kind.
func (p meetPlace) message(to []string, text string, asksAnswer bool, kind types.MeetMessageKind) types.MeetMessage {
	return p.meet.Message(0, p.key, p.run.TurnID, to, text, asksAnswer, kind)
}

// unread is cur, p's meet as a write finds it, with p's call held over what was said to
// it past message read ([meet.Meet.HoldUnread]).
func (p meetPlace) unread(cur meet.Meet, read int, at time.Time) (meet.Meet, error) {
	if in, _ := cur.Participant(p.key); cur.Open() && in.State != meet.StateJoined {
		return meet.Meet{}, errMeetLeft
	}
	return cur.HoldUnread(p.key, read, at)
}

// placeOf is the place in meet id of a call of tool made in job, t's: joined in the open
// meet through t's run, or the refusal of any other place, and of a job no longer
// running ([meetDesk.runOf]).
func (d *meetDesk) placeOf(ctx context.Context, tool string, t *turnctx.Turn, job string, id uuid.UUID) (
	meetPlace, error) {

	run, err := d.runOf(ctx, tool, t, job, id.String())
	if err != nil {
		return meetPlace{}, err
	}
	m, err := d.engine.meets.Get(ctx, id)
	if err != nil {
		return meetPlace{}, d.refused(ctx, tool, t, run, id, err)
	}
	key := meetSpeaker(m, run)
	p, in := m.Participant(key)
	switch {
	case !in:
		err = meet.ErrNotParticipant
	case p.State == meet.StateDeclined || p.State == meet.StateLeft:
		err = errMeetLeft
	case !m.Open():
		err = meet.ErrClosed
	case p.State != meet.StateJoined || !runInMeet(run, m, key):
		err = meet.ErrNotParticipant
	}
	if err != nil {
		return meetPlace{}, d.refused(ctx, tool, t, run, id, err)
	}
	return meetPlace{run: run, meet: m, key: key}, nil
}

// refused is err as the tool is told it: a refusal of the meet's record or of
// the wait ([meetRefusalOf]), a closed meet's with its closing word, which run
// may not have heard yet ([Engine.toldClosed]); any other error is the node's
// failure to decide.
func (d *meetDesk) refused(ctx context.Context, tool string, t *turnctx.Turn, run sandbox.PendingRun,
	id uuid.UUID, err error) error {

	reason, said := meetRefusalOf(err)
	if reason == "" {
		return d.fail(ctx, tool, t, id.String(), err)
	}
	if reason == builtin.MeetRefusedClosed {
		// A RECORD THAT DOES NOT ANSWER FOR IT leaves the meet on the run's row,
		// where the word on its way still finds the run.
		if m, getErr := d.engine.meets.Get(ctx, id); getErr == nil && !m.Open() {
			said += " " + d.engine.toldClosed(ctx, run, m, meetSpeaker(m, run)).Text
		}
	}
	return d.refuse(ctx, tool, t, id.String(), reason, said)
}

// meetRefusalOf is the refusal err is and what the run is told of it, "" for
// an error that is none.
func meetRefusalOf(err error) (builtin.MeetRefusal, string) {
	switch {
	case errors.Is(err, meet.ErrNoMeet):
		return builtin.MeetRefusedUnknown, "No meet has that id: check the id the call answered."
	case errors.Is(err, errMeetLeft):
		return builtin.MeetRefusedLeft, "Your seat is out of that meet: it declined or left, so nothing more " +
			"is said to it there."
	case errors.Is(err, meet.ErrNotParticipant):
		return builtin.MeetRefusedNotIn, "Your seat is not in that meet through this run: only the seats it " +
			"called take part, each in the run that joined it."
	case errors.Is(err, meet.ErrClosed):
		return builtin.MeetRefusedClosed, "That meet is closed: say anything more in a new one, or where the " +
			"work lives."
	case errors.Is(err, meet.ErrNoOutcome):
		return builtin.MeetRefusedNoOutcome, "Nobody has put an outcome to that meet, so nobody was asked whether " +
			"they are done: put it with `" + builtin.CloseMeetTool + "` and `meet_outcome`."
	case errors.Is(err, meet.ErrBudgetSpent):
		return builtin.MeetRefusedBudget, "That meet's messages are spent: post what it settled where the " +
			"work lives."
	case errors.Is(err, meet.ErrAwaited):
		return builtin.MeetRefusedAwaited, "Everyone else in that meet is done with its outcome, or waits too, so " +
			"nobody is left to say more: say whether you have said and got all you needed, or what is missing, " +
			"with `" + builtin.AnswerMeetOutcomeTool + "`."
	case errors.Is(err, errHoldCut):
		return builtin.MeetRefusedCallerDone, "Your job moved on, so it waits in no meet."
	}
	return "", ""
}

// meetCallOutcome is what became of one call of the meet tools, the
// [metrics.SeatMeetCalls] counter's `outcome`: one per answer the tool gives,
// a wait's end ([builtin.MeetWaitEnd]), failed, or refused for a
// [builtin.MeetRefusal] ("refused_" and its reason).
type meetCallOutcome string

const (
	meetCallStarted    meetCallOutcome = "started"
	meetCallNotStarted meetCallOutcome = "not_started"
	meetCallSent       meetCallOutcome = "sent"
	meetCallLeft       meetCallOutcome = "left"
	meetCallPut        meetCallOutcome = "put"
	meetCallDone       meetCallOutcome = "done"
	meetCallMissing    meetCallOutcome = "missing"
	meetCallClosed     meetCallOutcome = "closed"
	meetCallUnread     meetCallOutcome = "unread"
	meetCallRead       meetCallOutcome = "read"
	meetCallFailed     meetCallOutcome = "failed"
)

// meetCallOutcomes is every outcome but a wait's end and a refusal's.
var meetCallOutcomes = []meetCallOutcome{meetCallStarted, meetCallNotStarted, meetCallSent, meetCallLeft, meetCallPut,
	meetCallDone, meetCallMissing, meetCallClosed, meetCallUnread, meetCallRead, meetCallFailed}

// Valid reports whether o is one this build counts.
func (o meetCallOutcome) Valid() bool {
	if slices.Contains(meetCallOutcomes, o) || builtin.MeetWaitEnd(o).Valid() {
		return true
	}
	reason, ok := strings.CutPrefix(string(o), "refused_")
	return ok && builtin.MeetRefusal(reason).Valid()
}

// count counts one call of tool ([metrics.SeatMeetCalls]) and says it,
// refusals and failures with the error.
func (d *meetDesk) count(ctx context.Context, tool string, outcome meetCallOutcome, t *turnctx.Turn,
	meetID string, err error) {

	if !slices.Contains(builtin.MeetToolNames(), tool) || !outcome.Valid() {
		log.ErrorContext(ctx, "seat_meet_outcome_unknown", "tool", tool, "outcome", string(outcome))
		return
	}
	d.engine.metrics.Add(metrics.SeatMeetCalls, 1, metrics.Attrs{"tool": tool, "outcome": string(outcome)})
	attrs := []any{"tool", tool, "outcome", string(outcome), "meet_id", meetID}
	if t != nil {
		attrs = append(attrs, "turn_id", t.RunID)
	}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	log.InfoContext(ctx, "seat_meet_call", attrs...)
}

// refuse is the refusal for reason, said as said, counted for tool.
func (d *meetDesk) refuse(ctx context.Context, tool string, t *turnctx.Turn, meetID string,
	reason builtin.MeetRefusal, said string) error {

	d.count(ctx, tool, meetCallOutcome("refused_"+string(reason)), t, meetID, nil)
	return &builtin.MeetRefused{Reason: reason, Said: said}
}

// fail is err, a node that could not decide, counted for tool.
func (d *meetDesk) fail(ctx context.Context, tool string, t *turnctx.Turn, meetID string, err error) error {
	d.count(ctx, tool, meetCallFailed, t, meetID, err)
	return err
}
