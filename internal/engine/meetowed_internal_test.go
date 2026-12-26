package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
)

// unsureMeets is a meet store whose next write lands and is then answered with an
// error, where unsure is set.
type unsureMeets struct {
	coord.Meets
	mu     sync.Mutex
	unsure bool
}

func (s *unsureMeets) UpdateMeet(ctx context.Context, id uuid.UUID, apply func(coord.Meet) (coord.Meet, error)) (
	coord.Meet, bool, error) {

	m, found, err := s.Meets.UpdateMeet(ctx, id, apply)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil && s.unsure {
		s.unsure = false
		return coord.Meet{}, false, errors.New("the store's answer was lost")
	}
	return m, found, err
}

// keptQueue keeps what it takes and refuses what refuse names.
type keptQueue struct {
	queue.EventQueue
	mu     sync.Mutex
	refuse func(*events.Event) bool
	took   []*events.Event
}

func (q *keptQueue) Publish(_ context.Context, _ string, ev *events.Event) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.refuse != nil && q.refuse(ev) {
		return errors.New("the broker refused it")
	}
	q.took = append(q.took, ev)
	return nil
}

// owedRig is an engine of cto, swe and qa in one meet, each through a run of its
// own, on a store and a broker a case makes fail.
type owedRig struct {
	e     *Engine
	q     *keptQueue
	meets *unsureMeets
	m     meet.Meet
}

func newOwedRig(t *testing.T) *owedRig {
	t.Helper()
	fleet := coordmem.NewFleet()
	r := &owedRig{q: &keptQueue{}, meets: &unsureMeets{Meets: fleet}}
	r.e = &Engine{id: "n1", meets: meet.NewStore(r.meets), backends: &Backends{Queue: r.q},
		runSteers: &runSteers{now: time.Now, store: sandbox.NewCoordStore(fleet, unmeasuredFleet)}}
	r.e.epoch.current.Store(&Company{Org: audienceChart(t)})
	r.m = r.open(t, "swe", "qa")
	return r
}

// open is a meet cto called, seats joined in it, every one through its run.
func (r *owedRig) open(t *testing.T, seats ...string) meet.Meet {
	t.Helper()
	now := time.Now().UTC()
	var called []meet.Participant
	for _, seat := range seats {
		called = append(called, meet.Participant{Seat: seat, State: meet.StateCalled})
	}
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "cto", TurnID: "cto-turn"},
		Summary: "the release"}, called, now)
	for _, seat := range seats {
		if err == nil {
			m, _, err = m.Join(seat, meet.HowRun, "job-"+seat, seat+"-turn", now)
		}
	}
	if err == nil {
		err = r.e.meets.Create(t.Context(), m)
	}
	if err != nil {
		t.Fatalf("the meet: %v", err)
	}
	return m
}

// launch is seat's run in the meet launched, twice where again is set: its second
// launch may go on in a fresh session.
func (r *owedRig) launch(t *testing.T, seat string, again bool) sandbox.PendingRun {
	t.Helper()
	run := sandbox.PendingRun{TurnID: seat + "-turn", AgentHandle: seat, Role: seat, Harness: "claude-code",
		ConversationKey: "chatlet:" + seat, Meets: []uuid.UUID{r.m.ID}, CreatedAt: time.Now().UTC()}
	got, err := r.e.runSteers.store.BeginLaunch(t.Context(), run, sandbox.Fence{})
	if err == nil && again {
		got, err = r.e.runSteers.store.BeginLaunch(t.Context(), run, sandbox.Fence{})
	}
	if err != nil {
		t.Fatalf("BeginLaunch %s: %v", seat, err)
	}
	return got
}

func (r *owedRig) stored(t *testing.T) meet.Meet {
	t.Helper()
	m, err := r.e.meets.Get(t.Context(), r.m.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	return m
}

// heard is the engine's words each participant was sent, by key, a copy (one id)
// counted once; rows is how often each type's row was published, a copy (one id at
// one instant, the event log's key) counted once.
func (r *owedRig) heard() (words map[string][]string, rows map[string]int) {
	words, rows = map[string][]string{}, map[string]int{}
	r.q.mu.Lock()
	defer r.q.mu.Unlock()
	type copied struct {
		id uuid.UUID
		at string
	}
	seen := map[copied]bool{}
	for _, ev := range r.q.took {
		msg, wake := events.DataAs[*types.MeetMessage](ev)
		c := copied{id: ev.ID}
		if !wake {
			c.at = ev.Timestamp.UTC().Format(time.RFC3339Nano)
		}
		if seen[c] {
			continue
		}
		seen[c] = true
		if wake && msg.From == "" {
			words[msg.For] = append(words[msg.For], msg.Text)
		} else if !wake {
			rows[ev.Type]++
		}
	}
	return words, rows
}

// owedCase is a change the rest of a meet must hear: who hears it, a piece of the
// word, and the row that tells it.
type owedCase struct {
	name string
	// ready puts the meet where change makes it.
	ready  func(*testing.T, *owedRig)
	change func(*testing.T, *owedRig)
	hears  []string
	says   string
	row    string
}

func owedCases() []owedCase {
	leaves := func(seat string) func(*testing.T, *owedRig) {
		return func(t *testing.T, r *owedRig) { r.e.leaveMeet(t.Context(), r.m.ID, seat, meet.ReasonEnded) }
	}
	return []owedCase{
		{"a leave", nil, leaves("qa"), []string{"cto", "swe"}, "qa left", types.MeetLeft{}.EventType()},
		{"the leave that closes", func(t *testing.T, r *owedRig) { r.m = r.open(t, "swe") }, leaves("swe"),
			[]string{"cto"}, "Nobody else is left", types.MeetClosed{}.EventType()},
		{"a decline", func(t *testing.T, r *owedRig) { r.call(t, "qa") },
			func(t *testing.T, r *owedRig) {
				_, _ = r.e.declineMeetSeat(t.Context(), meetWriter{}, r.m.ID, "qa", meet.ReasonLost)
			}, []string{"cto", "swe"}, "qa cannot join", types.MeetDeclined{}.EventType()},
		{"an idle close", nil, func(t *testing.T, r *owedRig) {
			_, _ = r.e.closeIdleMeet(t.Context(), r.m.ID, time.Now().Add(time.Minute))
		}, []string{"cto", "swe", "qa"}, meetIdleWord, types.MeetClosed{}.EventType()},
		{"the budget's close", func(t *testing.T, r *owedRig) { r.spend(t) }, func(t *testing.T, r *owedRig) {
			_, _ = r.e.sendMeet(t.Context(), meetWriter{Seat: "cto", TurnID: "cto-turn"}, r.stored(t),
				types.MeetMessage{From: "cto", FromTurn: "cto-turn", Text: "the last one"})
		}, []string{"cto", "swe", "qa"}, meetBudgetWord, types.MeetClosed{}.EventType()},
		{"a fresh session", func(t *testing.T, r *owedRig) { r.launch(t, "swe", true) },
			func(t *testing.T, r *owedRig) {
				run, _, _ := r.e.runSteers.store.Get(t.Context(), "swe-turn")
				r.e.sayRelaunched(t.Context(), "swe-turn", run.LaunchID)
			}, []string{"cto", "swe", "qa"}, "fresh session", types.MeetMessageSent{}.EventType()},
	}
}

// call puts seat back to called, as its start is still on its way.
func (r *owedRig) call(t *testing.T, seat string) {
	t.Helper()
	m, err := r.e.meets.Update(t.Context(), r.m.ID, func(m meet.Meet) (meet.Meet, error) {
		m.Participants = slices.Clone(m.Participants)
		for i, p := range m.Participants {
			if p.Seat == seat {
				m.Participants[i] = meet.Participant{Seat: seat, State: meet.StateCalled}
			}
		}
		return m, nil
	})
	if err != nil {
		t.Fatalf("calling %s: %v", seat, err)
	}
	r.m = m
}

// spend leaves one message of the meet's budget.
func (r *owedRig) spend(t *testing.T) {
	t.Helper()
	if _, err := r.e.meets.Update(t.Context(), r.m.ID, func(m meet.Meet) (meet.Meet, error) {
		m.Used = m.Budget - 1
		return m, nil
	}); err != nil {
		t.Fatalf("spending the budget: %v", err)
	}
}

// settled holds the rig to c told once: each of c.hears heard the engine's word once,
// nobody else did, its row is there once, and the record owes nothing.
func (r *owedRig) settled(t *testing.T, c owedCase, when string) {
	t.Helper()
	words, rows := r.heard()
	for _, key := range []string{"cto", "swe", "qa"} {
		want := 0
		if slices.Contains(c.hears, key) {
			want = 1
		}
		if got := words[key]; len(got) != want || want == 1 && !strings.Contains(got[0], c.says) {
			t.Errorf("%s, %s heard %q, want %d words saying %q", when, key, got, want, c.says)
		}
	}
	if rows[c.row] != 1 {
		t.Errorf("%s the history has %d rows of %s, want 1 (all: %v)", when, rows[c.row], c.row, rows)
	}
	if m := r.stored(t); len(m.Unsent) != 0 {
		t.Errorf("%s the meet still owes %+v", when, m.Unsent)
	}
}

// A CHANGE WHOSE WRITE LANDED IS TOLD THOUGH THE STORE'S ANSWER WAS LOST: everybody
// left in the meet hears each change once, its row is in the history once, and a
// sweep afterwards sends nothing more.
//
// Mutation: tell nobody where the write answered an error ([Engine.changeMeet] without
// its second read), and every case goes red.
func TestAChangeWhoseAnswerWasLostIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, c := range owedCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newOwedRig(t)
			if c.ready != nil {
				c.ready(t, r)
			}
			r.meets.unsure = true
			c.change(t, r)
			if r.meets.unsure {
				t.Fatal("the change wrote nothing, so no answer was lost")
			}
			r.settled(t, c, "after the change")
			r.sweep(t)
			r.settled(t, c, "after a sweep")
		})
	}
}

// sweep is one maintenance sweep that closes nothing.
func (r *owedRig) sweep(t *testing.T) {
	t.Helper()
	if _, err := (&meetSweep{e: r.e}).Sweep(t.Context(), time.Time{}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
}

// A WORD THE BROKER DID NOT TAKE STAYS OWED TO WHOEVER IT DID NOT REACH, and a sweep
// sends it: whether the broker refused everything or one participant's wake alone,
// everybody ends up told once and the history has one row.
//
// Mutation: clear a word whose wake failed, or have the sweep send only what an open
// meet owes, and cases go red.
func TestAWordTheBrokerRefusedIsSentByTheSweepOnce(t *testing.T) {
	t.Parallel()
	refusals := map[string]func(*events.Event) bool{
		"everything": func(ev *events.Event) bool { return true },
		"cto's wake": func(ev *events.Event) bool {
			msg, wake := events.DataAs[*types.MeetMessage](ev)
			return wake && msg.For == "cto"
		},
	}
	for _, c := range owedCases() {
		for broker, refuse := range refusals {
			t.Run(c.name+"/"+broker, func(t *testing.T) {
				t.Parallel()
				r := newOwedRig(t)
				if c.ready != nil {
					c.ready(t, r)
				}
				r.q.refuse = refuse
				c.change(t, r)
				if m := r.stored(t); len(m.Unsent) != 1 || !slices.Contains(m.Unsent[0].To, "cto") {
					t.Fatalf("the meet owes %+v, want the word still owed to cto", m.Unsent)
				}
				r.q.refuse = nil
				r.sweep(t)
				r.settled(t, c, "after the sweep")
			})
		}
	}
}

// TWO NODES SENDING ONE WORD AT ONCE ARE HEARD ONCE: each sends under the same ids,
// from the record each read before the other cleared it.
//
// Mutation: mint an id or a row's instant per send, and this goes red.
func TestTwoNodesSendingOneWordAreHeardOnce(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	c := owedCases()[0]
	r.q.refuse = func(*events.Event) bool { return true }
	c.change(t, r)
	r.q.refuse = nil
	owing := r.stored(t)
	for range 2 {
		if err := r.e.sendOwed(t.Context(), owing, wordSaid{}); err != nil {
			t.Fatalf("sendOwed: %v", err)
		}
	}
	if len(r.q.took) < 4 {
		t.Fatalf("%d events went out, want both nodes' copies", len(r.q.took))
	}
	r.settled(t, c, "after both")
}

// AN OUTCOME IS THE CLOSER'S TO RECORD: a close whose answer was lost tells everyone
// else and leaves its row waiting for the outcome, which the closer's own next call of
// it brings; once the closer's run is gone the sweep records the close without one.
//
// Mutation: let a sweep record the close while its closer's run works, or refuse the
// closer's next call as a closed meet's, and this goes red.
func TestACloseCutShortIsTakenUpByItsCloser(t *testing.T) {
	t.Parallel()
	outcomes := func(r *owedRig) (out []string) {
		for _, ev := range r.q.took {
			if row, ok := events.DataAs[*types.MeetClosed](ev); ok {
				out = append(out, row.Outcome)
			}
		}
		return out
	}
	cut := func(t *testing.T, r *owedRig) {
		t.Helper()
		if _, err := r.e.meets.Update(t.Context(), r.m.ID, func(m meet.Meet) (meet.Meet, error) {
			return m.CloseSaid("swe", meet.CloseOutcome, time.Now())
		}); err != nil {
			t.Fatalf("the close: %v", err)
		}
		r.sweep(t)
	}
	t.Run("the closer calls again", func(t *testing.T) {
		t.Parallel()
		r := newOwedRig(t)
		run := r.launch(t, "swe", false)
		cut(t, r)
		if words, _ := r.heard(); len(words["cto"]) != 1 || len(words["qa"]) != 1 || len(words["swe"]) != 0 {
			t.Errorf("the close was told %v, want cto and qa once and never swe", words)
		}
		if got := outcomes(r); len(got) != 0 {
			t.Fatalf("the sweep recorded the close (%q) while swe's run may still bring its outcome", got)
		}
		if _, err := newMeetDesk(r.e).Close(t.Context(), &turnctx.Turn{RunID: "swe-turn"}, run.LaunchID, r.m.ID,
			"ship on Friday", 0); err != nil {
			t.Fatalf("swe's next close_meet: %v", err)
		}
		if got := outcomes(r); !slices.Equal(got, []string{"ship on Friday"}) {
			t.Errorf("the close is recorded with %q, want its outcome once", got)
		}
		if m := r.stored(t); len(m.Unsent) != 0 {
			t.Errorf("the meet still owes %+v", m.Unsent)
		}
	})
	t.Run("the closer's run is gone", func(t *testing.T) {
		t.Parallel()
		r := newOwedRig(t)
		cut(t, r)
		if got := outcomes(r); !slices.Equal(got, []string{""}) {
			t.Errorf("the close is recorded as %q, want once with no outcome", got)
		}
	})
}

// A CLOSE THAT LANDED UNHEARD IS A CLOSE TO ITS CALLER: the seat is answered as if the
// store had, and the outcome is on the row.
//
// Mutation: answer the store's error where the close is on the record, and this goes
// red.
func TestACloseWhoseAnswerWasLostIsAnsweredAsClosed(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	run := r.launch(t, "swe", false)
	r.meets.unsure = true
	if _, err := newMeetDesk(r.e).Close(t.Context(), &turnctx.Turn{RunID: "swe-turn"}, run.LaunchID, r.m.ID,
		"ship on Friday", 0); err != nil {
		t.Fatalf("close_meet: %v", err)
	}
	r.settled(t, owedCase{hears: []string{"cto", "qa"}, says: "swe", row: types.MeetClosed{}.EventType()},
		"after the close")
}

// A MEMBER'S MESSAGE SENDS WHAT THE MEET STILL OWES: whoever decides it does not wait
// for the sweep. The engine's own word does not, its sender being at it.
//
// Mutation: send nothing in [Engine.meetOf], or send on the engine's own words, and
// this goes red.
func TestAMembersMessageSendsWhatTheMeetOwes(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	c := owedCases()[0]
	r.q.refuse = func(*events.Event) bool { return true }
	c.change(t, r)
	r.q.refuse = nil
	owing := r.stored(t)
	decide := func(from string) {
		msg := owing.Message(owing.Seq, from, "", nil, "words", false, false)
		msg.For = "swe"
		r.e.meetOf(t.Context(), "swe", events.New(msg, tracing.TraceOf(t.Context())), &msg)
	}
	decide("")
	if got := r.stored(t); len(got.Unsent) != 1 {
		t.Fatalf("the engine's own word sent what the meet owes: %+v", got.Unsent)
	}
	decide("cto")
	r.settled(t, c, "after cto's message")
}

// A SEAT THE COMPANY NO LONGER HAS HOLDS NO WORD FOR EVER: once the word is a sweep
// old its place counts as told, and before that, or on a node running no company, it
// does not.
//
// Mutation: count it told at once, or never, or judge it with no company, and this goes
// red.
func TestAWordToASeatThatIsGoneIsLetGo(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	now := time.Now()
	r.e.runSteers.now = func() time.Time { return now }
	company := *r.e.Company()
	chart := *company.Org
	unit := *chart.Units[0]
	unit.Roles = slices.DeleteFunc(slices.Clone(unit.Roles), func(role *org.Role) bool { return role.Handle() == "swe" })
	chart.Units = []*org.Unit{&unit}
	company.Org = &chart
	r.e.epoch.current.Store(&company)

	r.e.leaveMeet(t.Context(), r.m.ID, "qa", meet.ReasonEnded)
	owes := func() []string {
		if m := r.stored(t); len(m.Unsent) == 1 {
			return m.Unsent[0].To
		}
		return nil
	}
	if got := owes(); !slices.Equal(got, []string{"swe"}) {
		t.Fatalf("qa's leave is still owed to %q, want swe alone, whom this node may not know yet", got)
	}
	now = now.Add(maintenance.Interval)
	r.e.epoch.current.Store(nil)
	r.sweep(t)
	if got := owes(); !slices.Equal(got, []string{"swe"}) {
		t.Errorf("a node with no company let the word go: owed to %q", got)
	}
	r.e.epoch.current.Store(&company)
	r.sweep(t)
	if got := owes(); len(got) != 0 {
		t.Errorf("the word is owed to %q for ever", got)
	}
}

// A MEET WHOSE WORD CANNOT BE SENT HOLDS UP NO OTHER, AND IS SAID ONCE: the sweep goes
// on to the next meet, is no failed job, and logs the meet on its first failed sweep
// alone, and again once it failed anew.
//
// Mutation: stop at the first failure, or forget what the last sweep said, and this
// goes red.
func TestAMeetWhoseWordCannotBeSentHoldsUpNoOtherAndIsSaidOnce(t *testing.T) {
	logged := captureLogs(t)
	r := newOwedRig(t)
	bad, good := r.m, r.open(t, "swe", "qa")
	r.q.refuse = func(*events.Event) bool { return true }
	for _, m := range []meet.Meet{bad, good} {
		r.e.leaveMeet(t.Context(), m.ID, "qa", meet.ReasonEnded)
	}
	r.q.refuse = func(ev *events.Event) bool {
		msg, wake := events.DataAs[*types.MeetMessage](ev)
		return wake && msg.MeetID == bad.ID
	}
	said := func() (n int) {
		for _, line := range logged.records(t) {
			if line["msg"] == "meet_word_unsent" && line["meet"] == bad.ID.String() {
				n++
			}
		}
		return n
	}
	before := said()
	s := &meetSweep{e: r.e}
	for range 3 {
		if _, err := s.Sweep(t.Context(), time.Time{}); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
	}
	if got := said() - before; got != 1 {
		t.Errorf("three sweeps said the failing meet %d times, want once", got)
	}
	if m, err := r.e.meets.Get(t.Context(), good.ID); err != nil || len(m.Unsent) != 0 {
		t.Errorf("the other meet still owes %+v (%v)", m.Unsent, err)
	}
}

// A CALL THAT REACHED NOBODY SAYS SO, AND ITS MEET IS CLOSED: no seat it named could
// be started, so the caller is told the meet is over, each seat declined, and its run
// is in it no more. One seat in it, the meet stands.
//
// Mutation: answer the meet as started, or leave it on the caller's row, and this goes
// red.
func TestACallThatReachedNobodyIsAnsweredClosed(t *testing.T) {
	t.Parallel()
	for _, reached := range []bool{false, true} {
		r := newMeetRig(t)
		id, now := uuid.New(), time.Now().UTC()
		caller := r.row(t, "lead-turn")
		// NEITHER IS A SEAT OF THE COMPANY by now, so no start of either is published.
		m, _, err := meet.Open(id, meetCallOf(caller, id, "the release plan"), []meet.Participant{
			{Seat: "gone", State: meet.StateCalled}, {Seat: "other", State: meet.StateCalled}}, now)
		if err == nil {
			err = r.e.meets.Create(t.Context(), m)
		}
		if err == nil && reached {
			_, _, err = r.e.joinMeetSeat(t.Context(), id, "other", meet.HowStarted, "", "run-2")
		}
		if err != nil {
			t.Fatalf("the meet: %v", err)
		}
		c := standingCall{caller: caller, invites: []meetInvite{{Seat: "gone"}, {Seat: "other"}},
			answers: map[string]meetSeatAnswer{"gone": {Seat: "gone", State: meet.StateCalled},
				"other": {Seat: "other", State: meet.StateCalled}}}
		got := r.e.beginMeet(t.Context(), m, c, m.Message(1, "lead", "lead-turn", nil, "Ship it?", false, false))
		in := slices.Contains(r.row(t, "lead-turn").Meets, id)
		if got.Closed == reached || r.meetOf(t, id).Open() != reached || in != reached {
			t.Errorf("other reached %v: the call is answered closed %v, its meet open %v, lead's run in it %v",
				reached, got.Closed, r.meetOf(t, id).Open(), in)
		}
		if got.Seats[0].State != meet.StateDeclined || (got.Seats[1].State == meet.StateDeclined) == reached {
			t.Errorf("other reached %v: the seats are answered %+v", reached, got.Seats)
		}
	}
}

// A PARKED RUN IS CARRIED ON BY A SWEEP where the meet closed and its closer never sent
// the word: the word reaches the run from the record alone.
//
// Mutation: list only open meets in the sweep, and this goes red.
func TestASweepCarriesOnARunParkedInAMeetThatClosedUnsaid(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.quietMeet(t, "swe-work")
	if got := <-r.waitIn(t, "swe-work", m.ID, true); got.err != nil || got.got.Ended != meetHoldParked {
		t.Fatalf("the park answered %+v, %v; want parked", got.got, got.err)
	}
	if err := r.rt.pending.MarkAwaiting(t.Context(), "swe-work",
		sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	closed := r.closeRecord(t, m.ID, "lead")
	if _, err := (&meetSweep{e: r.e}).Sweep(t.Context(), time.Time{}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	eventually(t, "swe-work to hear the closing word", func() bool {
		row := r.row(t, "swe-work")
		return row.MeetWait != nil && row.MeetWait.Heard != nil &&
			row.MeetWait.Heard.ID == meetWakeID(closed, closed.Seq, "swe")
	})
}
