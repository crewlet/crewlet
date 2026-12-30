package engine

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// placed is the meet as its record holds it, but for ops's place, which edit moves.
func (r *unreadRig) placed(t *testing.T, edit func(*meet.Participant)) meet.Meet {
	t.Helper()
	m := r.stored(t)
	m.Participants = slices.Clone(m.Participants)
	edit(&m.Participants[slices.IndexFunc(m.Participants, func(p meet.Participant) bool { return p.Key() == "ops" })])
	return m
}

// A RUN THAT MAY WAIT IN ITS MEET IS TOLD WHAT EACH OF THE OTHERS IS DOING, off that
// one's row and never off a guess: at work, starting, waiting in the meet, for a person's
// answer or for something else outside it, ended, or not known where the row could not be
// read. One that was spoken to since it parked, or answered, is on its way, not waiting.
//
// Mutations, each red: tell one spoken to since, or answered, as waiting, a started turn
// with no row yet as ended, a run waiting on another run as at work, one waiting on a
// person as past reach of a message or one waiting on their permission as within it, or a
// row not read as either.
func TestARunIsToldWhatEachOfTheOthersInItsMeetIsDoing(t *testing.T) {
	t.Parallel()
	stored := func(t *testing.T, r *unreadRig) meet.Meet { t.Helper(); return r.stored(t) }
	for name, c := range map[string]struct {
		arrange func(*testing.T, *unreadRig) meet.Meet
		want    builtin.MeetDoing
	}{
		"at work": {stored, builtin.MeetDoingWork},
		"called, its turn to come": {func(t *testing.T, r *unreadRig) meet.Meet {
			return r.placed(t, func(p *meet.Participant) { p.State, p.TurnID = meet.StateCalled, "" })
		}, builtin.MeetDoingStart},
		"started, with no row yet": {func(t *testing.T, r *unreadRig) meet.Meet {
			return r.placed(t, func(p *meet.Participant) { p.How, p.TurnID = meet.HowStarted, "ops-next" })
		}, builtin.MeetDoingStart},
		"its row gone": {func(t *testing.T, r *unreadRig) meet.Meet {
			return r.placed(t, func(p *meet.Participant) { p.How, p.TurnID = meet.HowRun, "ops-gone" })
		}, builtin.MeetDoingEnded},
		"its ending decided": {func(t *testing.T, r *unreadRig) meet.Meet {
			if _, decided, err := r.store.DecideEnding(t.Context(), "ops-turn", sandbox.Decision{
				License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !decided {
				t.Fatalf("deciding ops's ending: %v, %v", decided, err)
			}
			return r.stored(t)
		}, builtin.MeetDoingEnded},
		"in a wait call": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.opsWaits(t, false)
			return r.stored(t)
		}, builtin.MeetDoingWaitHere},
		"parked here": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.opsParks(t, r.m.ID)
			return r.stored(t)
		}, builtin.MeetDoingWaitHere},
		"parked here, spoken to since": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.opsParks(t, r.m.ID)
			r.says(t, "swe", "here is the diff")
			return r.stored(t)
		}, builtin.MeetDoingStart},
		"parked in another meet": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.opsParks(t, uuid.New())
			return r.stored(t)
		}, builtin.MeetDoingWaitElsewhere},
		"waiting for another run": {func(t *testing.T, r *unreadRig) meet.Meet {
			const why = "it pushes the branch first"
			r.opsAsks(t, sandbox.Ask{Question: sandbox.RunWaitQuestion(why), Wait: &sandbox.RunWait{
				Turn: "ops-two", Seat: "ops", Reason: why}})
			return r.stored(t)
		}, builtin.MeetDoingWaitElsewhere},
		"waiting for a person": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.park(t, "ops-turn", sandboxtest.Question(besideAsked, sandbox.AskToRequester))
			return r.stored(t)
		}, builtin.MeetDoingWaitPerson},
		"waiting for a person, spoken to since": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.park(t, "ops-turn", sandboxtest.Question(besideAsked, sandbox.AskToRequester))
			r.says(t, "swe", "here is the diff")
			return r.stored(t)
		}, builtin.MeetDoingStart},
		"waiting for a person, gone on with in another meet": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.park(t, "ops-turn", sandboxtest.Question(besideAsked, sandbox.AskToRequester))
			if got, err := r.store.HearInMeet(t.Context(), "ops-turn", sandbox.Hearing{Meet: uuid.New(), Join: true,
				Launch: mustRow(t, r.store, "ops-turn").LaunchID}); err != nil || got != sandbox.HeardNow {
				t.Fatalf("HearInMeet = %s, %v", got, err)
			}
			return r.stored(t)
		}, builtin.MeetDoingStart},
		"answered by its person": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.park(t, "ops-turn", sandboxtest.Question(besideAsked, sandbox.AskToRequester))
			personAnswers(t, r.store, "ops-turn")
			return r.stored(t)
		}, builtin.MeetDoingStart},
		"waiting for a person's permission": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.park(t, "ops-turn", asksPermission())
			return r.stored(t)
		}, builtin.MeetDoingWaitElsewhere},
		"a place that names no run": {func(t *testing.T, r *unreadRig) meet.Meet {
			return r.placed(t, func(p *meet.Participant) { p.TurnID = "" })
		}, builtin.MeetDoingUnknown},
		"a row not read": {func(t *testing.T, r *unreadRig) meet.Meet {
			r.e.runSteers.store = failingStore{PendingStore: r.store, reads: true}
			return r.stored(t)
		}, builtin.MeetDoingUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUnreadRig(t)
			m := c.arrange(t, r)
			want := meetStanding{Others: []builtin.MeetOther{{Seat: "ops", Doing: c.want}}}
			if got := r.e.meetStands(t.Context(), m, "swe", true); !reflect.DeepEqual(got, want) {
				t.Errorf("swe is told that the meet stands %+v, want %+v", got, want)
			}
		})
	}
}

// HOW A MEET STANDS SAYS WHO IS DONE WITH ITS OUTCOME, WHO OWES A WORD, AND WHETHER THE
// MEET WAITS FOR THE READER'S OWN, and of the others only those still in it, only where
// they were asked for. Of a meet that is over nothing stands: its closing word says it all.
//
// Mutations, each red: tell of one that left; read the others whoever asks; tell a closed
// meet as one that waits.
func TestHowAMeetStandsSaysWhoIsDoneAndWhoseWordItWaitsFor(t *testing.T) {
	t.Parallel()
	r := newUnreadRig(t)
	r.saysAs(t, "ops", "ship on Friday", types.MeetKindOutcome)
	m := r.stored(t)
	want := meetStanding{Outcome: 1, Awaits: types.MeetAwaits{Seq: 1}, Others: []builtin.MeetOther{
		{Seat: "ops", Done: true, Doing: builtin.MeetDoingWork}}}
	if got := r.e.meetStands(t.Context(), m, "swe", true); !reflect.DeepEqual(got, want) {
		t.Errorf("the one asked is told %+v, want %+v", got, want)
	}
	want.Others = nil
	if got := r.e.meetStands(t.Context(), m, "swe", false); !reflect.DeepEqual(got, want) {
		t.Errorf("with no other asked for it is told %+v, want %+v", got, want)
	}
	want = meetStanding{Outcome: 1, Others: []builtin.MeetOther{{Seat: "swe", Owes: true, Doing: builtin.MeetDoingWork}}}
	if got := r.e.meetStands(t.Context(), m, "ops", true); !reflect.DeepEqual(got, want) {
		t.Errorf("the one that put the outcome is told %+v, want %+v", got, want)
	}
	left := r.placed(t, func(p *meet.Participant) { p.State = meet.StateLeft })
	if got := r.e.meetStands(t.Context(), left, "swe", true); got.Others != nil {
		t.Errorf("one that left is told of as %+v", got.Others)
	}
	closed, err := m.CloseNow("ops", time.Now())
	if err != nil {
		t.Fatalf("CloseNow: %v", err)
	}
	for _, over := range []meet.Meet{closed, {}} {
		if got := r.e.meetStands(t.Context(), over, "swe", true); !reflect.DeepEqual(got, meetStanding{}) {
			t.Errorf("a meet that is over stands %+v", got)
		}
	}
}

// THE CLOSING WORD SAYS HOW THE MEET CLOSED AND WHAT IS LEFT TO DO, to each reader as
// itself: why, on which message's outcome, and who was not done with it; and one of them,
// the outcome's writer or who is left where that one went, is to post it, once.
//
// Mutations, each red: leave out who was not done; tell every reader to post it, or the
// one that left; say another's close as the engine's.
func TestTheClosingWordSaysHowTheMeetClosedAndWhatIsLeftToDo(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	open := func(t *testing.T) meet.Meet {
		t.Helper()
		m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "ops", TurnID: "ops-turn"},
			Summary: "the canary"}, []meet.Participant{{Seat: "swe", State: meet.StateCalled},
			{Seat: "qa", State: meet.StateCalled}}, at)
		for _, seat := range []string{"swe", "qa"} {
			if err == nil {
				m, _, err = m.Join(seat, meet.HowRun, "job-"+seat, seat+"-turn", at)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	// change is one step of a meet's record; steps folds them.
	type change = func(meet.Meet) (meet.Meet, error)
	put := func(m meet.Meet) (meet.Meet, error) {
		m, _, err := m.SendSaid("swe", nil, false, types.MeetKindOutcome, at)
		return m, err
	}
	done := func(key string) change {
		return func(m meet.Meet) (meet.Meet, error) { m, _, err := m.DoneSaid(key, at); return m, err }
	}
	left := func(key string) change {
		return func(m meet.Meet) (meet.Meet, error) {
			m, _, err := m.LeaveSaid(key, meet.ReasonEnded, at)
			return m, err
		}
	}
	now := func(key string) change {
		return func(m meet.Meet) (meet.Meet, error) { return m.CloseNow(key, at) }
	}
	engine := func(why meet.CloseReason) change {
		return func(m meet.Meet) (meet.Meet, error) { return m.CloseSaid("", why, "", at) }
	}
	// posts is what the one that posts what is told to, citing meet.
	posts := func(what, and string) string {
		return "Post " + what + " once where the work lives (its work item, change or page, or chat where it has none), " +
			"citing meet MEET" + and + ", unless it is there already."
	}
	const settled = "what it settled, and what is still open,"
	missed := " and saying who was not done with it"
	for name, c := range map[string]struct {
		steps []change
		says  map[string]string // by reader, "" being anybody
	}{
		"everyone done": {[]change{put, done("ops"), done("qa")}, map[string]string{
			"swe": "Everyone in this meet is done with the outcome in message 1, so the engine closed it. " + posts("it", ""),
			"ops": "Everyone in this meet is done with the outcome in message 1, so the engine closed it. swe posts it " +
				"where the work lives.",
		}},
		"the last not done leaves": {[]change{put, done("ops"), left("qa")}, map[string]string{
			"swe": meetLeftWord("qa", meet.ReasonEnded) + " Everyone in this meet is done with the outcome in message 1, " +
				"so the engine closed it. " + posts("it", ""),
		}},
		"closed on the rest by its writer": {[]change{put, done("qa"), now("swe")}, map[string]string{
			"swe": "You closed this meet on the outcome in message 1, without waiting for ops. " + posts("it", missed),
			"ops": "swe closed this meet on the outcome in message 1, without waiting for you. swe posts it where the " +
				"work lives.",
			"": "swe closed this meet on the outcome in message 1, without waiting for ops. swe posts it where the work lives.",
		}},
		"closed on the rest by another": {[]change{put, now("qa")}, map[string]string{
			"swe": "qa closed this meet on the outcome in message 1, without waiting for ops. " + posts("it", missed),
			"qa": "You closed this meet on the outcome in message 1, without waiting for ops. swe posts it where the " +
				"work lives.",
		}},
		"idle, no outcome put": {[]change{engine(meet.CloseIdle)}, map[string]string{
			"ops": "Nothing was said in this meet for an hour, so the engine closed it. " + posts(settled, ""),
			"swe": "Nothing was said in this meet for an hour, so the engine closed it. ops posts " + settled +
				" where the work lives.",
		}},
		"idle, some not done": {[]change{put, engine(meet.CloseIdle)}, map[string]string{
			"swe": "Nothing was said in this meet for an hour, so the engine closed it. The outcome in message 1 stands; not " +
				"done with it: ops and qa. " + posts("it", missed),
			"qa": "Nothing was said in this meet for an hour, so the engine closed it. The outcome in message 1 stands; not " +
				"done with it: ops and you. swe posts it where the work lives.",
		}},
		"its messages spent": {[]change{put, engine(meet.CloseBudget)}, map[string]string{
			"swe": "This meet's messages are spent, so the engine closed it. The outcome in message 1 stands; not done with " +
				"it: ops and qa. " + posts("it", missed),
		}},
		"its writer gone, one left": {[]change{put, left("swe"), left("ops")}, map[string]string{
			"qa": meetLeftWord("ops", meet.ReasonEnded) + " Nobody else is left in this meet, so the engine closed it. The " +
				"outcome in message 1 stands; not done with it: you. swe, who put it, has left. " + posts("it", missed),
		}},
		"for a reason a later build wrote": {[]change{put, engine(meet.CloseOutcome), func(m meet.Meet) (meet.Meet, error) {
			m.CloseReason = "adjourned"
			return m, nil
		}}, map[string]string{"ops": "This meet is closed. The outcome in message 1 stands; not done with it: you and qa. " +
			"swe posts it where the work lives."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := open(t)
			for i, step := range c.steps {
				var err error
				if m, err = step(m); err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
			}
			if m.Open() {
				t.Fatalf("the meet is open: %+v", m)
			}
			for reader, want := range c.says {
				want = strings.ReplaceAll(want, "MEET", m.ID.String())
				if got := meetCloseSaid(m, reader); got != want {
					t.Errorf("%q is told\n%s\nwant\n%s", reader, got, want)
				}
			}
		})
	}
}
