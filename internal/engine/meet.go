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
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// The meets an executor's run calls or is called to (docs/concepts/meets.md),
// as its tools reach them: every refusal and every answer is decided here, on
// the meet's record and the runs' rows, through the engine's one path for each
// step (the call, the send, the wait, the leave and the close); the tools only
// word the call.

// meetDesk is the engine's [builtin.MeetDesk] and the runner's [runner.Meets].
type meetDesk struct {
	engine  *Engine
	entries []tools.Entry
	// outcomes is the record a close's wait reads the answers off: the
	// engine's meet store, which a test wraps to see the wait begin.
	outcomes meetWatch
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
	if e.meets != nil {
		d.outcomes = e.meets
	}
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
		seats = append(seats, meetInvite{Seat: c.Seat, Needed: c.Needed})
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
			How: s.How, Reason: s.Reason})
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
// the speaker or a seat the meet never called is refused before anything is
// numbered. A message numbered whose delivery failed is in the meet: its
// error says so, so the speaker reads the meet rather than say it again.
func (d *meetDesk) Speak(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID,
	said builtin.MeetSaid) (builtin.MeetSpoken, error) {

	const tool = builtin.SpeakInMeetTool
	run, err := d.runOf(ctx, tool, t, job, id.String())
	if err != nil {
		return builtin.MeetSpoken{}, err
	}
	m, err := d.placeOf(ctx, tool, t, run, id)
	if err != nil {
		return builtin.MeetSpoken{}, err
	}
	key := meetSpeaker(m, run)
	for _, to := range said.To {
		if _, in := m.Participant(to); to == key || !in {
			return builtin.MeetSpoken{}, d.refuse(ctx, tool, t, id.String(), builtin.MeetRefusedInvalid,
				"`to` names "+to+", who is not one of the others in this meet: leave `to` out to speak to "+
					"everyone in it.")
		}
	}
	sent, err := d.engine.sendMeet(ctx, meetWriterOf(run), m,
		m.Message(0, key, run.TurnID, said.To, said.Text, said.AsksAnswer, false))
	switch {
	case err != nil && sent.Seq == 0:
		return builtin.MeetSpoken{}, d.refused(ctx, tool, t, run, id, err)
	case err != nil:
		return builtin.MeetSpoken{}, d.fail(ctx, tool, t, id.String(), fmt.Errorf(
			"engine: message %d is in meet %s, and not every run it went to was handed it: %w", sent.Seq, id, err))
	}
	out := builtin.MeetSpoken{Seq: sent.Seq, To: sent.To, Called: sent.Called, Closed: sent.Closed}
	for _, a := range sent.Absent {
		out.Absent = append(out.Absent, builtin.MeetAbsent{Seat: a.Key, Reason: a.Reason})
	}
	d.count(ctx, tool, meetCallSent, t, id.String(), nil)
	return out, nil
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
	if err != nil {
		// NO RUN IS NAMED: only a closed meet is taken off one, and a wait in it
		// hears the closing word rather than a refusal.
		return builtin.MeetHeard{}, d.refused(ctx, tool, t, sandbox.PendingRun{}, id, err)
	}
	out := meetHeardOf(waited)
	d.count(ctx, tool, meetCallOutcome(out.Ended), t, id.String(), nil)
	return out, nil
}

// meetHeardOf is waited as the tools answer it.
func meetHeardOf(waited meetWaited) builtin.MeetHeard {
	out := builtin.MeetHeard{Ended: builtin.MeetWaitEnd(waited.Ended), Owed: waited.Owed}
	for _, msg := range waited.Heard {
		out.Messages = append(out.Messages, builtin.MeetMessage{Seq: msg.Seq, From: msg.From, To: msg.To,
			Text: msg.Text, AsksAnswer: msg.AsksAnswer, Closing: msg.Closing})
	}
	return out
}

// Leave takes t's run's participant out of meet id ([Engine.leaveMeetIf]), why
// said first as its own message where it gave one, and the meet off its row. A why
// that reached not everybody holds up no leave: it answers who may not have it.
func (d *meetDesk) Leave(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID, why string) (
	[]string, error) {

	const tool = builtin.LeaveMeetTool
	run, err := d.runOf(ctx, tool, t, job, id.String())
	if err != nil {
		return nil, err
	}
	m, err := d.placeOf(ctx, tool, t, run, id)
	if err != nil {
		return nil, err
	}
	key := meetSpeaker(m, run)
	var unheard []string
	if why != "" {
		// THE REASON IS THE SEAT'S WORDS, so it is the seat's message, fenced
		// as its own: the engine's word that it left carries none of them.
		sent, err := d.engine.sendMeet(ctx, meetWriterOf(run), m,
			m.Message(0, key, run.TurnID, nil, why, false, false))
		switch {
		case err != nil && sent.Seq == 0:
			return nil, d.refused(ctx, tool, t, run, id, err)
		case err != nil:
			log.WarnContext(ctx, "meet_leaving_reason_undelivered", "meet", id.String(), "seq", sent.Seq,
				"to", sent.Unheard, "error", err.Error(), "detail", "the leave goes on, and its answer names them")
		}
		unheard = sent.Unheard
	}
	if !d.engine.leaveMeetIf(ctx, id, key, meet.ReasonLeft, func(p meet.Participant) bool {
		return p.TurnID == run.TurnID
	}) {
		return nil, d.fail(ctx, tool, t, id.String(), fmt.Errorf("engine: meet %s's record could not be reached", id))
	}
	d.engine.dropMeet(ctx, run, id)
	d.count(ctx, tool, meetCallLeft, t, id.String(), nil)
	return unheard, nil
}

// Close closes meet id from t's run with outcome: Crewlet's closing word and
// the close in one write ([meet.Meet.CloseSaid]), the word to everyone else in it
// and the close's row, with the outcome, as the closer's ([Engine.sendOwed]). A
// close of this seat's whose answer was lost, its row still waiting for the
// outcome, is taken up where it stopped ([closedUnrecorded]). One over something
// said to the closer that its run has not been handed leaves the meet open, once
// for each message ([meet.Meet.HoldClose], [meetDesk.unread]).
// It then waits up to bound for the others' answers ([awaitOutcome]), and
// only then takes the meet off the closer's row.
func (d *meetDesk) Close(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID, outcome string,
	bound time.Duration) (builtin.MeetAnswered, error) {

	const tool = builtin.CloseMeetTool
	run, err := d.runOf(ctx, tool, t, job, id.String())
	if err != nil {
		return builtin.MeetAnswered{}, err
	}
	m, err := d.placeOf(ctx, tool, t, run, id)
	if err != nil {
		return builtin.MeetAnswered{}, err
	}
	key := meetSpeaker(m, run)
	read, err := d.engine.meetRead(ctx, run, m, key)
	if err != nil {
		return builtin.MeetAnswered{}, d.refused(ctx, tool, t, run, id, err)
	}
	at := d.engine.runSteers.now().UTC()
	final, err := d.engine.changeMeet(ctx, id, func(cur meet.Meet) (meet.Meet, error) {
		if p, in := cur.Participant(key); !in || p.State != meet.StateJoined {
			return meet.Meet{}, errMeetLeft
		}
		if closedUnrecorded(cur, key) {
			return meet.Meet{}, errCloseUnrecorded
		}
		if held, holdErr := cur.HoldClose(key, read, at); !errors.Is(holdErr, meet.ErrNoChange) {
			return held, holdErr
		}
		return cur.CloseSaid(key, meet.CloseOutcome, at)
	}, func(cur meet.Meet) bool {
		return closedAt(key, at)(cur) || cur.Open() && changedAt(key, meet.StateJoined, at)(cur)
	})
	switch {
	case err != nil && !errors.Is(err, errCloseUnrecorded):
		d.engine.sayOwed(ctx, final, wordSaid{})
		return builtin.MeetAnswered{}, d.refused(ctx, tool, t, run, id, err)
	case final.Open():
		return d.unread(ctx, t, run, final, key, read)
	}
	d.engine.sayOwed(ctx, final, wordSaid{at: final.ClosedAt, by: meetWriterOf(run),
		outcome: redact.Secrets(outcome)})
	answered, owed, err := awaitOutcome(ctx, d.outcomes, id, key, bound)
	d.engine.dropMeet(ctx, run, id)
	if err != nil {
		// THE MEET IS CLOSED whatever the wait came to: its answers are as
		// the close left them, which the closer's post may say.
		log.WarnContext(ctx, "seat_meet_answers_unread", "meet_id", id.String(), "error", err.Error())
		answered, owed = final, outcomeOwed(final, key)
	}
	out := builtin.MeetAnswered{Owed: owed}
	for _, c := range answered.Confirmations {
		out.Answers = append(out.Answers, builtin.MeetAnswer{Seat: c.Seat, Verdict: c.Verdict, At: c.At})
	}
	d.readObjections(ctx, id, out.Answers)
	d.count(ctx, tool, meetCallClosed, t, id.String(), nil)
	return out, nil
}

// meetCloseHears is how long a close that leaves the meet open waits for what its
// closer had not been handed. A nudge brings a message as it is said; one whose
// nudge was missed waits for the held inbox's next read ([routeMeetBackstop]), and
// half as long again leaves that read time to hand it over. Past it the closer reads
// it in the meet.
const meetCloseHears = routeMeetBackstop * 3 / 2

// unread is a close of run's, in t, that left m open: something was said there to
// key's participant past message read, the last the run had been handed. It is
// answered with what comes of it within [meetCloseHears], as a wait in the meet is,
// Crewlet's own word sent first where m still owes it.
func (d *meetDesk) unread(ctx context.Context, t *turnctx.Turn, run sandbox.PendingRun, m meet.Meet, key string,
	read int) (builtin.MeetAnswered, error) {

	const tool = builtin.CloseMeetTool
	d.engine.sayOwed(ctx, m, wordSaid{})
	waited, err := d.engine.hearMeet(ctx, run, m.ID, key, meetCloseHears)
	if err != nil {
		return builtin.MeetAnswered{}, d.refused(ctx, tool, t, run, m.ID, err)
	}
	d.count(ctx, tool, meetCallUnread, t, m.ID.String(), nil)
	return builtin.MeetAnswered{Unread: &builtin.MeetUnread{Heard: meetHeardOf(waited), After: read}}, nil
}

// readObjections fills each objection's reason in answers from the meet's
// rows, where alone it is kept ([types.MeetConfirmed]); one not read yet stays
// empty, and the close's answer says where to read it.
func (d *meetDesk) readObjections(ctx context.Context, id uuid.UUID, answers []builtin.MeetAnswer) {
	fleet := d.engine.History()
	objected := slices.ContainsFunc(answers, func(a builtin.MeetAnswer) bool {
		return a.Verdict == meet.VerdictObject
	})
	if fleet == nil || !objected {
		return
	}
	detail, _, err := fleet.Meet(ctx, id)
	if err != nil {
		log.DebugContext(ctx, "seat_meet_objections_unread", "meet_id", id.String(), "error", err.Error())
		return
	}
	read, _ := meetReadOf(id, detail.Rows, nil, 0)
	for i, a := range answers {
		for _, r := range read.Answers {
			if r.Seat == a.Seat && a.Verdict == meet.VerdictObject {
				answers[i].Reason = r.Reason
			}
		}
	}
}

// errOwnOutcome and errNoOutcome refuse an answer to an outcome that is not
// the caller's to answer: its own, or none, Crewlet having closed the meet.
var (
	errOwnOutcome = errors.New("engine: the closer's outcome is the others' to answer")
	errNoOutcome  = errors.New("engine: Crewlet closed the meet with no outcome to answer")
)

// Answer records t's run's seat's verdict on closed meet id's outcome, with
// its row, an objection's reason on it alone, and the meet off the run's row.
func (d *meetDesk) Answer(ctx context.Context, t *turnctx.Turn, job string, id uuid.UUID,
	verdict meet.Verdict, reason string) error {

	const tool = builtin.AnswerMeetOutcomeTool
	run, err := d.runOf(ctx, tool, t, job, id.String())
	if err != nil {
		return err
	}
	seat := run.AgentHandle
	var row types.MeetConfirmed
	at := d.engine.runSteers.now().UTC()
	_, err = d.engine.meets.Update(ctx, id, func(cur meet.Meet) (meet.Meet, error) {
		switch {
		case cur.Open():
		case types.MeetSeatOf(cur.ClosedBy) == seat:
			return meet.Meet{}, errOwnOutcome
		case cur.ClosedBy == "":
			return meet.Meet{}, errNoOutcome
		}
		next, r, aerr := cur.Answer(meetSpeaker(cur, run), verdict, at)
		row = r
		return next, aerr
	})
	switch {
	case errors.Is(err, errOwnOutcome):
		return d.refuse(ctx, tool, t, id.String(), builtin.MeetRefusedInvalid, "Your seat closed that meet: "+
			"its outcome is your seat's to post, and the others answer it.")
	case errors.Is(err, meet.ErrRunAnswers):
		return d.refuse(ctx, tool, t, id.String(), builtin.MeetRefusedInvalid, "This run was in that meet as "+
			"a run of your seat, and its outcome is your seat's word: the run your seat met in answers it.")
	case errors.Is(err, errNoOutcome):
		return d.refuse(ctx, tool, t, id.String(), builtin.MeetRefusedInvalid, "Crewlet closed that meet with "+
			"no outcome, so there is none to answer: whoever called it posts what was settled.")
	case err != nil:
		return d.refused(ctx, tool, t, run, id, err)
	}
	if verdict == meet.VerdictObject {
		row.Reason = redact.Secrets(reason)
	}
	d.engine.publishMeetRow(ctx, meetWriterOf(run), &row)
	d.engine.dropMeet(ctx, run, id)
	d.count(ctx, tool, meetCallAnswered, t, id.String(), nil)
	return nil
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
	meetReadUnheard = "A node that keeps the company's history did not answer, so messages, seats or " +
		"answers of this meet may be missing: read it again shortly for the rest."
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
			if r.Seq > after {
				out.Messages = append(out.Messages, builtin.MeetMessage{Seq: r.Seq, From: r.Sender, To: r.To,
					Text: r.Content, AsksAnswer: r.AsksAnswer, Closing: r.Closing, At: at})
			}
		case *types.MeetClosed:
			out.ClosedAt, out.ClosedBy, out.CloseReason = at, r.ClosedBy, meet.CloseReason(r.CloseReason)
			out.MeetOutcome = r.Outcome
		case *types.MeetConfirmed:
			out.Answers = append(out.Answers, builtin.MeetAnswer{Seat: r.Seat, Verdict: meet.Verdict(r.Verdict),
				Reason: r.Reason, At: at})
		}
	}
	if record == nil {
		return out, found
	}
	out.Summary, out.CalledBy = cmp.Or(out.Summary, record.Summary), cmp.Or(out.CalledBy, record.Caller.Seat)
	out.OpenedAt = cmp.Or(out.OpenedAt, record.OpenedAt)
	if !record.Open() && out.ClosedAt.IsZero() {
		out.ClosedAt, out.ClosedBy, out.CloseReason = record.ClosedAt, record.ClosedBy, record.CloseReason
	}
	out.Participants = out.Participants[:0]
	for _, p := range record.Participants {
		how := p.How
		if p.Run != "" {
			how = meet.HowRun
		}
		out.Participants = append(out.Participants, builtin.MeetSeat{Seat: p.Key(), Needed: p.Needed,
			State: p.State, How: how, Reason: p.Reason})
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

// placeOf is meet id for a call of run's in it: the participant it speaks as
// ([meetSpeaker]) joined in the open meet through this run, or the refusal of
// any other place.
func (d *meetDesk) placeOf(ctx context.Context, tool string, t *turnctx.Turn, run sandbox.PendingRun,
	id uuid.UUID) (meet.Meet, error) {

	m, err := d.engine.meets.Get(ctx, id)
	if err != nil {
		return meet.Meet{}, d.refused(ctx, tool, t, run, id, err)
	}
	key := meetSpeaker(m, run)
	p, in := m.Participant(key)
	switch {
	case !in:
		err = meet.ErrNotParticipant
	case p.State == meet.StateDeclined || p.State == meet.StateLeft:
		err = errMeetLeft
	case tool == builtin.CloseMeetTool && closedUnrecorded(m, key):
	case !m.Open():
		err = meet.ErrClosed
	case p.State != meet.StateJoined || !runInMeet(run, m, key):
		err = meet.ErrNotParticipant
	}
	if err != nil {
		return meet.Meet{}, d.refused(ctx, tool, t, run, id, err)
	}
	return m, nil
}

// closedUnrecorded reports that key closed m with an outcome its row does not have
// yet: the close landed and its call never learnt it ([Engine.closeMayRecord]).
func closedUnrecorded(m meet.Meet, key string) bool {
	return m.CloseReason == meet.CloseOutcome && m.ClosedBy == key &&
		slices.ContainsFunc(m.Unsent, func(w meet.Word) bool { return w.Kind == meet.WordClosing && !w.Recorded })
}

// errCloseUnrecorded leaves such a close as it stands.
var errCloseUnrecorded = errors.New("engine: the meet is closed by this seat, its outcome not yet recorded")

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
	case errors.Is(err, meet.ErrNotClosed):
		return builtin.MeetRefusedNotClosed, "That meet is still open: its outcome is answered once a member " +
			"closes it."
	case errors.Is(err, meet.ErrAlreadyConfirmed):
		return builtin.MeetRefusedAnswered, "Your seat has answered that meet's outcome already."
	case errors.Is(err, meet.ErrBudgetSpent):
		return builtin.MeetRefusedBudget, "That meet's messages are spent: post what it settled where the " +
			"work lives."
	case errors.Is(err, meet.ErrEveryoneWaits):
		return builtin.MeetRefusedEveryoneWaits, "Everyone else in that meet is waiting already, so nobody " +
			"would speak: say what they need, or go on with your work."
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
	meetCallClosed     meetCallOutcome = "closed"
	meetCallUnread     meetCallOutcome = "unread"
	meetCallAnswered   meetCallOutcome = "answered"
	meetCallRead       meetCallOutcome = "read"
	meetCallFailed     meetCallOutcome = "failed"
)

// meetCallOutcomes is every outcome but a wait's end and a refusal's.
var meetCallOutcomes = []meetCallOutcome{meetCallStarted, meetCallNotStarted, meetCallSent, meetCallLeft,
	meetCallClosed, meetCallUnread, meetCallAnswered, meetCallRead, meetCallFailed}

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
