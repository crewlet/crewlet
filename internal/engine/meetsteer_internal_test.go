package engine

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// adaSays is what ada, a person with a seat, sends a meet with a new request.
func adaSays(text string) builtin.MeetSteer {
	return builtin.MeetSteer{By: "ada", ByKind: iam.ActorHuman, OperatorID: "ada.okonkwo", Text: text,
		Request: uuid.New()}
}

// saidBy is what the broker took of what name said in the rig's meet: each member's
// wakes by key, a copy (one id) counted once, and the rows, one id at one instant once.
func (r *owedRig) saidBy(name string) (wakes map[string][]*events.Event, rows []*events.Event) {
	r.q.mu.Lock()
	defer r.q.mu.Unlock()
	wakes = map[string][]*events.Event{}
	for _, ev := range r.q.took {
		if msg, ok := events.DataAs[*types.MeetMessage](ev); ok && msg.From == name {
			if !slices.ContainsFunc(wakes[msg.For], func(had *events.Event) bool { return had.ID == ev.ID }) {
				wakes[msg.For] = append(wakes[msg.For], ev)
			}
		}
		if row, ok := events.DataAs[*types.MeetMessageSent](ev); ok && row.Sender == name {
			if !slices.ContainsFunc(rows, func(had *events.Event) bool {
				return had.ID == ev.ID && had.Timestamp.Equal(ev.Timestamp)
			}) {
				rows = append(rows, ev)
			}
		}
	}
	return wakes, rows
}

// liveQueue is a keptQueue that takes nothing under a context that is over.
type liveQueue struct{ *keptQueue }

func (q liveQueue) Publish(ctx context.Context, subject string, ev *events.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return q.keptQueue.Publish(ctx, subject, ev)
}

// landedMeets is a meet store that says when a write of its has landed.
type landedMeets struct {
	coord.Meets
	landed func()
}

func (s landedMeets) UpdateMeet(ctx context.Context, id uuid.UUID, apply func(coord.Meet) (coord.Meet, error)) (
	coord.Meet, bool, error) {

	m, found, err := s.Meets.UpdateMeet(ctx, id, apply)
	if err == nil {
		s.landed()
	}
	return m, found, err
}

// WHAT A PERSON SAYS IN A MEET GOES TO EVERYONE JOINED IN IT AS THEIRS: a wake for each
// and one row for its page, which name who they are and no turn, a hop past the meet's
// caller, so a turn it starts is held to the depth cap. One still to join is told as its
// turn starts, and one that left is told nothing.
//
// Mutations, each red: send it as the caller's seat; leave out the hop, the writer's kind
// or the credential; send it to one still to join or one that left.
func TestWhatAPersonSaysGoesToEveryoneInTheMeetAsTheirs(t *testing.T) {
	t.Parallel()
	for _, said := range []builtin.MeetSteer{
		adaSays("Ship on Monday instead."),
		{By: "grace.hopper", ByKind: iam.ActorOperator, OperatorID: "grace.hopper", Text: "Ship on Monday instead.",
			Request: uuid.New()},
	} {
		r := newOwedRig(t)
		r.changes(t, func(m meet.Meet) (meet.Meet, error) {
			m.Depth = 2
			return m, nil
		})
		if seq, err := r.e.MeetSteers().Steer(t.Context(), r.m.ID, said); err != nil || seq != 1 {
			t.Fatalf("%s's message is number %d, %v; want 1", said.By, seq, err)
		}
		wakes, rows := r.saidBy(said.By)
		if got := slices.Sorted(maps.Keys(wakes)); !slices.Equal(got, []string{"cto", "qa", "swe"}) {
			t.Fatalf("%s's message went to %v, want everyone in the meet", said.By, got)
		}
		for key, evs := range wakes {
			ev := evs[0]
			msg, _ := events.DataAs[*types.MeetMessage](ev)
			if len(evs) != 1 || msg.FromKind != said.ByKind || msg.FromTurn != "" || msg.Text != said.Text ||
				msg.Seq != 1 || msg.AsksAnswer {
				t.Errorf("%s was handed %d messages, the first %+v; want %s's words once, as a %s's", key, len(evs), msg,
					said.By, said.ByKind)
			}
			if ev.Source != types.OperatorSource || ev.DelegationDepth != 3 || ev.ParentTurnID != "" {
				t.Errorf("%s's wake comes from %q at depth %d under turn %q, want a person's, one past the meet's 2",
					key, ev.Source, ev.DelegationDepth, ev.ParentTurnID)
			}
		}
		if len(rows) != 1 {
			t.Fatalf("the meet's page has %d rows of %s's message, want 1", len(rows), said.By)
		}
		row, _ := events.DataAs[*types.MeetMessageSent](rows[0])
		if row.SenderKind != said.ByKind || row.OperatorID != said.OperatorID || row.Content != said.Text ||
			row.Seq != 1 || row.TurnID != "" || rows[0].Source != types.OperatorSource {
			t.Errorf("the page's row from %q is %+v, want %s's words under their credential and no turn",
				rows[0].Source, row, said.By)
		}
	}

	r := newOwedRig(t)
	r.call(t, "qa")
	r.changes(t, func(m meet.Meet) (meet.Meet, error) {
		next, _, err := m.Leave("swe", meet.ReasonEnded, time.Now())
		return next, err
	})
	if _, err := r.e.MeetSteers().Steer(t.Context(), r.m.ID, adaSays("And the canary?")); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if wakes, _ := r.saidBy("ada"); len(wakes) != 1 || len(wakes["cto"]) != 1 {
		t.Errorf("with qa still to join and swe gone the message went to %v, want cto alone",
			slices.Sorted(maps.Keys(wakes)))
	}
}

// A PERSON'S REQUEST SENT AGAIN IS THE SAME MESSAGE, AND SENDS WHAT THE FIRST DID NOT:
// whatever went wrong, it has one number, everyone in the meet is handed it once and its
// page shows it once, in a meet closed since too. Only a publish that failed is answered
// as one: what the store or the person's own call lost was sent.
//
// Mutations, each red: number it again; send it under new ids or at another instant;
// answer a refused publish as sent; stop sending as the person stops waiting.
func TestAPersonsRequestSentAgainIsTheSameMessage(t *testing.T) {
	t.Parallel()
	refuses := func(which func(*events.Event) bool) func(*owedRig, func()) {
		return func(r *owedRig, _ func()) { r.q.refuse = which }
	}
	for name, c := range map[string]struct {
		breaks func(r *owedRig, stops func())
		unsent bool
	}{
		"nothing went wrong":          {func(*owedRig, func()) {}, false},
		"the store's answer was lost": {func(r *owedRig, _ func()) { r.meets.unsure = true }, false},
		"the person stopped waiting": {func(r *owedRig, stops func()) {
			r.e.meets = meet.NewStore(landedMeets{Meets: r.meets, landed: stops})
		}, false},
		"one member's wake was refused": {refuses(func(ev *events.Event) bool {
			msg, ok := events.DataAs[*types.MeetMessage](ev)
			return ok && msg.For == "qa"
		}), true},
		"the page's row was refused": {refuses(func(ev *events.Event) bool {
			_, ok := events.DataAs[*types.MeetMessageSent](ev)
			return ok
		}), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOwedRig(t)
			r.e.backends.Queue = liveQueue{r.q}
			ctx, stops := context.WithCancel(t.Context())
			defer stops()
			c.breaks(r, stops)
			said := adaSays("Ship on Monday instead.")
			steers := r.e.MeetSteers()
			if seq, err := steers.Steer(ctx, r.m.ID, said); seq != 1 || (err != nil) != c.unsent {
				t.Fatalf("sent first it is number %d, %v; want 1, unsent %v", seq, err, c.unsent)
			}
			r.q.refuse = nil
			heardOnce := func(when string) {
				t.Helper()
				wakes, rows := r.saidBy("ada")
				for _, key := range []string{"cto", "swe", "qa"} {
					if len(wakes[key]) != 1 {
						t.Errorf("%s %s was handed it %d times, want once", when, key, len(wakes[key]))
					}
				}
				if m := r.stored(t); len(rows) != 1 || m.Steered != 1 {
					t.Errorf("%s the page has %d rows of it and the record counts %d messages of people, want one of each",
						when, len(rows), m.Steered)
				}
			}
			if seq, err := steers.Steer(t.Context(), r.m.ID, said); err != nil || seq != 1 {
				t.Fatalf("sent again it is number %d, %v; want 1, sent", seq, err)
			}
			heardOnce("sent again")
			r.changes(t, func(m meet.Meet) (meet.Meet, error) { return closedBy(m, "cto") })
			if seq, err := steers.Steer(t.Context(), r.m.ID, said); err != nil || seq != 1 {
				t.Fatalf("sent again as the meet is over it is number %d, %v; want 1, sent", seq, err)
			}
			heardOnce("sent again as the meet is over")
		})
	}
}

// silentQueue is a broker that answers nothing.
type silentQueue struct{ queue.EventQueue }

func (silentQueue) Publish(ctx context.Context, _ string, _ *events.Event) error {
	<-ctx.Done()
	return ctx.Err()
}

// A PERSON IS ANSWERED WHERE THE BROKER ANSWERS NOTHING: their message is numbered, and
// they are told it may not have arrived.
//
// Mutation: send it with no bound, and this goes red (every goroutine of the bubble waits).
func TestAPersonIsAnsweredWhereTheBrokerIsSilent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newOwedRig(t)
		r.e.backends.Queue = silentQueue{}
		seq, err := r.e.MeetSteers().Steer(t.Context(), r.m.ID, adaSays("Ship on Monday instead."))
		if seq != 1 || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the message is number %d, %v; want 1, and that the broker did not answer in time", seq, err)
		}
	})
}

// A MESSAGE THE MEET DOES NOT TAKE FROM A PERSON REACHES NOBODY, and the refusal says why:
// no such meet, one that is over, or one that took as many from people as it does.
//
// Mutation: send what the record refused, or answer one refusal as another, and this goes
// red.
func TestAMessageAMeetDoesNotTakeFromAPersonReachesNobody(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ready func(*testing.T, *owedRig)
		want  error
	}{
		"a meet nobody has": {func(_ *testing.T, r *owedRig) { r.m.ID = uuid.New() }, meet.ErrNoMeet},
		"a meet that is over": {func(t *testing.T, r *owedRig) {
			r.changes(t, func(m meet.Meet) (meet.Meet, error) { return closedBy(m, "cto") })
		}, meet.ErrClosed},
		"a meet that heard enough from people": {func(t *testing.T, r *owedRig) {
			for range meet.MaxSteers {
				r.changes(t, func(m meet.Meet) (meet.Meet, error) {
					next, _, err := m.Steer(iam.ActorHuman, "ada", uuid.New(), time.Now())
					return next, err
				})
			}
		}, meet.ErrSteersSpent},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOwedRig(t)
			c.ready(t, r)
			if seq, err := r.e.MeetSteers().Steer(t.Context(), r.m.ID, adaSays("One more thing.")); seq != 0 ||
				!errors.Is(err, c.want) {
				t.Errorf("the message is number %d, %v; want it refused as %v", seq, err, c.want)
			}
			if wakes, rows := r.saidBy("ada"); len(wakes) != 0 || len(rows) != 0 {
				t.Errorf("the refused message was handed to %v and has %d rows", slices.Sorted(maps.Keys(wakes)), len(rows))
			}
		})
	}
}

// WHOSE SEATS DECIDE WHO MAY SPEAK IN A MEET: everyone still in it, one still to join
// among them, a seat there twice once, and none that left. Of a meet that nobody is in any
// more, closed or about to be, it is everyone it called, so whoever could speak there is
// told that it is over. An engine with no meets has none to speak in.
//
// Mutations, each red: count one that left; leave out one still to join; name nobody of a
// meet that is over, or of an open one that everybody left.
func TestTheSeatsThatDecideWhoMaySpeakInAMeet(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	seats := func() []string {
		t.Helper()
		got, err := r.e.MeetSteers().Seats(t.Context(), r.m.ID)
		if err != nil {
			t.Fatalf("Seats: %v", err)
		}
		return slices.Sorted(slices.Values(got))
	}
	r.call(t, "qa")
	r.changes(t, func(m meet.Meet) (meet.Meet, error) {
		m.Participants = append(slices.Clone(m.Participants), meet.Participant{Seat: "swe", Run: uuid.NewString(),
			State: meet.StateCalled})
		return m, nil
	})
	if got := seats(); !slices.Equal(got, []string{"cto", "qa", "swe"}) {
		t.Errorf("the seats in the meet are %v, want each once", got)
	}
	r.changes(t, func(m meet.Meet) (meet.Meet, error) {
		next, _, err := m.Decline("qa", meet.ReasonLost, time.Now())
		return next, err
	})
	if got := seats(); !slices.Equal(got, []string{"cto", "swe"}) {
		t.Errorf("with qa gone the seats in the meet are %v, want cto and swe", got)
	}
	r.changes(t, func(m meet.Meet) (meet.Meet, error) { return closedBy(m, "cto") })
	if got := seats(); !slices.Equal(got, []string{"cto", "qa", "swe"}) {
		t.Errorf("the seats of the meet that is over are %v, want everyone it called", got)
	}
	r = newOwedRig(t)
	r.changes(t, func(m meet.Meet) (meet.Meet, error) {
		m.Participants = slices.Clone(m.Participants)
		for i := range m.Participants {
			m.Participants[i].State = meet.StateLeft
		}
		return m, nil
	})
	if got := seats(); !r.m.Open() || !slices.Equal(got, []string{"cto", "qa", "swe"}) {
		t.Errorf("the seats of the open meet everybody left are %v, want everyone it called", got)
	}
	if _, err := r.e.MeetSteers().Seats(t.Context(), uuid.New()); !errors.Is(err, meet.ErrNoMeet) {
		t.Errorf("the seats of a meet nobody has: %v, want ErrNoMeet", err)
	}
	if none := (&Engine{}).MeetSteers(); none != nil {
		t.Errorf("an engine with no meets sends what people say in them to %v", none)
	}
}

// WHAT A MEMBER DID NOT GET OF A PERSON'S MESSAGE IS SAID ON THE MEET'S PAGE, to them and
// no member; and nobody is told where the record names them no more, so the delivery is
// not kept for it.
//
// Mutation: refuse the word because its reader is no member, hand it to the members, or
// answer a person let go as told, and this goes red.
func TestAPersonIsToldOnThePageWhatAMemberDidNotGet(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	if _, err := r.e.MeetSteers().Steer(t.Context(), r.m.ID, adaSays("Ship on Monday instead.")); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	wakes, _ := r.saidBy("ada")
	msg, _ := events.DataAs[*types.MeetMessage](wakes["qa"][0])
	if err := r.e.tellNotDelivered(t.Context(), msg, "qa", meetRunFull); err != nil {
		t.Fatalf("telling ada: %v", err)
	}
	words, rows := r.saidBy("")
	if len(words) != 0 || len(rows) != 1 {
		t.Fatalf("the word went to %v and has %d rows, want the page's row alone", slices.Sorted(maps.Keys(words)),
			len(rows))
	}
	row, _ := events.DataAs[*types.MeetMessageSent](rows[0])
	if !slices.Equal(row.To, []string{"ada"}) || !strings.HasPrefix(row.Content, "qa did not get message 1") {
		t.Errorf("the page says %q to %v, want ada told that qa did not get message 1", row.Content, row.To)
	}
	gone := *msg
	gone.From = "grace.hopper"
	if err := r.e.tellNotDelivered(t.Context(), &gone, "qa", meetRunFull); !errors.Is(err, errNobodyToTell) {
		t.Errorf("telling somebody the record does not name answered %v, want errNobodyToTell", err)
	}
}

// leadSays numbers text on the meet's record as Lead's, a person of the company, and is
// the wake that hands it to swe, delivered nowhere yet.
func (r *unreadRig) leadSays(t *testing.T, text string) *events.Event {
	t.Helper()
	m := r.changes(t, func(cur meet.Meet) (meet.Meet, error) {
		next, _, err := cur.Steer(iam.ActorHuman, "lead", uuid.New(), time.Now())
		return next, err
	})
	lead, _ := m.Person("lead")
	ev := events.New(meetFor("swe", m.PersonMessage(lead, text)), events.TraceContext{})
	ev.ID = meetDeliveryID(m, m.Seq, "swe")
	return ev
}

// asksLead has Lead say something swe is handed, swe ask them for an answer ago before
// now, and ops park.
func (r *unreadRig) asksLead(t *testing.T, ago time.Duration) {
	t.Helper()
	r.decide(t, r.leadSays(t, "Ship on Monday instead."))
	r.reads(t)
	r.changes(t, func(cur meet.Meet) (meet.Meet, error) {
		next, _, err := cur.Send("swe", []string{"lead"}, true, "", time.Now().Add(-ago))
		return next, err
	})
	r.opsWaits(t, true)
}

// A RUN WAITS FOR THE PERSON IT ASKED, WHOEVER ELSE WAITS, AND ONLY UNTIL THEIR ANSWER IS
// DUE: they may have gone without a word. The wait is held in the call, also where the run
// asked to be parked, since nothing would carry it on; what they say ends it, as any
// message does, heard as a person's and with what they are to the run; and once their
// answer is due it is refused, saying who has not answered which message.
//
// Mutations, each red: refuse it as everyone's; park it; hold it for the call's whole
// bound; go on waiting past the due; refuse it without saying who was asked; answer what
// they said without their kind or what they are to the run.
func TestAWaitForAPersonsAnswerLastsUntilItIsDue(t *testing.T) {
	t.Parallel()
	t.Run("their answer ends it", func(t *testing.T) {
		t.Parallel()
		r := newUnreadRig(t)
		r.asksLead(t, 0)
		end := r.waits(t, true)
		listens(t, r, end)
		r.decide(t, r.leadSays(t, "Monday the 4th."))
		got := <-end
		heard := meetHeardOf(got.got).Messages
		if got.err != nil || got.got.Ended != meetHeard || len(heard) != 1 || heard[0].Text != "Monday the 4th." ||
			heard[0].FromKind != iam.ActorHuman || heard[0].Relation != steer.RelationRequester {
			t.Fatalf("the wait answered %+v, %v; want Lead's answer, a person's the run works for", heard, got.err)
		}
		r.stoodDown(t)
	})
	t.Run("held until it is due", func(t *testing.T) {
		t.Parallel()
		r := newUnreadRig(t)
		r.asksLead(t, time.Minute)
		found := r.stored(t)
		placed, hold, err := r.e.placeMeetWait(t.Context(), found, "swe", r.job, found.Seq, true, waitBound)
		if err != nil || hold <= 0 || hold > meet.AnswerWait-time.Minute {
			t.Fatalf("the wait is held for %s, %v; want it held for what is left of the answer's %s", hold, err,
				meet.AnswerWait)
		}
		lead, _ := placed.Person("lead")
		if p, _ := placed.Participant("swe"); p.Waiting == nil || !p.Waiting.Until.Equal(lead.Due()) {
			t.Errorf("on the record swe waits %+v, want until Lead's answer is due at %s", p.Waiting, lead.Due())
		}
	})
	for name, c := range map[string]struct {
		outcome bool
		want    error
	}{
		"past it nobody is left to speak":                  {false, meet.ErrEveryoneWaits},
		"past it the meet waits for the waiter's own word": {true, meet.ErrAwaited},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUnreadRig(t)
			if c.outcome {
				r.decide(t, r.saysAs(t, "ops", "ship on Friday", types.MeetKindOutcome))
			}
			r.asksLead(t, meet.AnswerWait)
			got := r.unheld(t, r.waits(t, true))
			lead, _ := r.stored(t).Person("lead")
			want := []builtin.MeetAsked{{Name: "lead", Seq: lead.Asked, Late: true}}
			if !errors.Is(got.err, c.want) || !reflect.DeepEqual(got.got.Stands.Asked, want) {
				t.Errorf("the wait answered %+v, %v; want it refused as %v, with %+v", got.got.Stands, got.err, c.want, want)
			}
			r.stoodDown(t)
		})
	}
}

// A PERSON WHO SPEAKS IN A MEET IS THE SAME TO A RUN IN ITS WAIT'S ANSWER AS IN ITS NOTE: whom it
// works for, by their seat or, holding none, by their login, whether they woke it or a colleague
// handed their work on to it; and anybody else as they stand to its seat.
//
// Mutation: answer the wait with the relation the message is stamped with, and she whose work was
// handed on is a colleague there.
func TestAPersonIsTheSameToARunInItsWaitAsInItsNote(t *testing.T) {
	t.Parallel()
	r := newChartRig(t)
	withSeats(r)
	apps := []iam.Grant{iam.GrantWorklet}
	m := meet.Meet{ID: uuid.New(), Caller: meet.Caller{Seat: "ops"}, WorkingFor: forSeat("ceo")}
	grace, lead := meet.Person{Kind: iam.ActorOperator, Name: "grace.hopper", Spoke: 1},
		meet.Person{Kind: iam.ActorHuman, Name: "lead", Spoke: 1}
	for name, tc := range map[string]struct {
		run  sandbox.PendingRun
		says meet.Person
		want steer.Relation
	}{
		"she whose work was handed on": {sandbox.PendingRun{Requester: "ops", WorkingFor: &types.WorkingFor{
			Kind: types.WorkingForCredential, Login: "grace.hopper", Apps: apps}}, grace, steer.RelationRequester},
		"she who woke it": {sandbox.PendingRun{RequesterLogin: "grace.hopper", RequesterApps: apps}, grace,
			steer.RelationRequester},
		"she, of another's run": {sandbox.PendingRun{Requester: "lead"}, grace, steer.RelationColleague},
		"he whose work was handed on": {sandbox.PendingRun{Requester: "ops", WorkingFor: &types.WorkingFor{
			Kind: types.WorkingForSeat, Seat: "lead", Grants: &apps}}, lead, steer.RelationRequester},
		"one who leads its seat": {sandbox.PendingRun{Requester: "lead"},
			meet.Person{Kind: iam.ActorHuman, Name: "boss", Spoke: 1}, steer.RelationLead},
	} {
		tc.run.TurnID, tc.run.AgentHandle = "run-1", "swe"
		msg := m.PersonMessage(tc.says, "Ship on Monday instead.")
		stamp, ok := r.e.meetStamp(t.Context(), "swe", events.New(msg, events.TraceContext{}), &msg, m)
		if !ok {
			t.Fatalf("%s: no run can be handed the message", name)
		}
		wake, b := stamp(tc.run), provenance.NewBoundary()
		if got := meetHeardOf(meetWaited{Heard: []meetHeardMsg{{msg: msg, wake: wake}}}).Messages[0]; got.Relation != tc.want {
			t.Errorf("%s: the wait answers that %s is its %s, want its %s", name, got.From, got.Relation, tc.want)
		}
		if note, says := prompts.WakeMessage(wake, b, ""), tc.want.Said(prompts.WakeWriter(wake, b)); !strings.Contains(note, says) {
			t.Errorf("%s: its note does not say %q:\n%s", name, says, note)
		}
	}
}

// A MEMBER MAY ASK SOMEBODY WHO SPOKE IN ITS MEET, by name, beside members or alone, and
// nobody else outside it. What it asks is theirs to answer on the record, and addressed
// to them alone it is handed to no member.
//
// Mutations, each red: refuse a person who spoke; take one who did not; hand the question
// to every member; leave the person out of the answer or off the record.
func TestAMemberAsksAPersonWhoSpokeInItsMeet(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	desk := newMeetDesk(r.e)
	lead, job := r.deskTurn(t, "lead-turn")
	asks := func(to ...string) (builtin.MeetSpoken, error) {
		return desk.Speak(t.Context(), lead, job, m.ID, builtin.MeetSaid{Text: "Which Monday?", To: to, AsksAnswer: true})
	}
	if _, err := asks("ada"); meetRefusedFor(err) != builtin.MeetRefusedInvalid {
		t.Errorf("a question to somebody who has not spoken answered %v, want it refused invalid", err)
	}
	if _, err := r.e.MeetSteers().Steer(t.Context(), m.ID, adaSays("Ship on Monday instead.")); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if got, err := asks("ada"); err != nil || got.Seq != 3 || !slices.Equal(got.People, []string{"ada"}) ||
		len(got.To) != 0 || len(got.Absent) != 0 {
		t.Fatalf("a question to ada answered %+v, %v; want message 3, to them alone", got, err)
	}
	if got := r.meetOf(t, m.ID).Unanswered(); len(got) != 1 || got[0].Name != "ada" || got[0].Asked != 3 {
		t.Errorf("the record waits for %+v, want ada's answer to message 3", got)
	}
	if got, err := asks("swe", "ada"); err != nil || !slices.Equal(got.To, []string{"swe"}) ||
		!slices.Equal(got.People, []string{"ada"}) {
		t.Errorf("a question to swe and ada answered %+v, %v; want it to both", got, err)
	}
}
