package engine

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// keptSessions is the sessions seats keep on the executor log, newest begun first, for a meet's reads
// and for those of the turns it starts.
type keptSessions struct {
	kept []executordomain.Session
	// taken is, by a turn whose row a later one's end took, that later turn.
	taken map[string]string
	fails error
}

func (k keptSessions) Session(_ context.Context, handle, turn string, _ statelog.Freshness) (
	executordomain.SessionRead, error) {

	if k.fails != nil {
		return executordomain.SessionRead{}, k.fails
	}
	if by, ok := k.taken[turn]; ok {
		return executordomain.SessionRead{}, &executordomain.TakenError{Handle: handle, Turn: turn, CarriedIn: by}
	}
	for _, s := range k.kept {
		if s.Turn == turn && s.Handle == handle {
			return executordomain.SessionRead{Session: s}, nil
		}
	}
	return executordomain.SessionRead{}, executordomain.ErrNotFound
}

// SessionsFor answers of each conversation the newest that ask's meet goes on with, as the log does
// (internal/executordomain's TestAMeetIsOfferedTheSessionsThatItMayBeAbout).
func (k keptSessions) SessionsFor(_ context.Context, ask executordomain.SessionsForAsk, _ statelog.Freshness) (
	[]executordomain.Session, error) {

	var out []executordomain.Session
	headed := map[string]bool{}
	for _, s := range k.kept {
		if s.Handle != ask.Handle || !s.Ended() || !s.HasObject() || headed[s.ConversationKey] ||
			!ask.Sight.GoesOn(s.ConversationKey, s.Turn, s.Emails, s.WorkedFor) {
			continue
		}
		headed[s.ConversationKey] = true
		theirs := s.WorkedFor != nil && (s.WorkedFor.Name != "" && s.WorkedFor.Name == ask.Works.Name && s.WorkedFor.Kind == ask.Works.Kind ||
			s.WorkedFor.Kind == executorkeep.WorkedForOwn && ask.Works.Kind == executorkeep.WorkedForSeat && ask.Works.Name == s.Handle)
		tells := s.WorkItem != "" || theirs && s.Emails == executorkeep.EmailNone && s.AskExcerpt != ""
		if ask.Item != "" && s.WorkItem == ask.Item || ask.Item == "" && tells {
			out = append(out, s)
		}
	}
	return out[:min(len(out), ask.Limit)], k.fails
}

func (k keptSessions) EndedSince(_ context.Context, ask executordomain.EndedSinceAsk, _ statelog.Freshness) (
	executordomain.EndedSince, error) {

	var out executordomain.EndedSince
	for _, s := range slices.Backward(k.kept) {
		if s.Handle == ask.Handle && (s.ConversationKey == ask.ConversationKey || ask.WorkItem != "" && s.WorkItem == ask.WorkItem) &&
			ask.Seen.Shows(s.Turn, s.Emails, s.WorkedFor) {
			out.Turns = append(out.Turns, s)
		}
	}
	out.Total = len(out.Turns)
	return out, k.fails
}

// SeenHead answers the newest of the conversation that seen shows, and the others of it as told beside that.
func (k keptSessions) SeenHead(_ context.Context, handle, conversation string, seen executordomain.HeadSight,
	_ statelog.Freshness) (executordomain.Head, error) {

	out := executordomain.Head{Position: statelog.Position{Stream: executordomain.Domain{}.Stream().Name, Generation: 1, Seq: 1}}
	for _, s := range k.kept {
		switch {
		case s.Handle != handle || s.ConversationKey != conversation || !seen.Shows(s.Turn, s.Emails, s.WorkedFor):
		case out.Session == nil && s.HasObject():
			out.Session = &s
		default:
			out.Endings = append([]executordomain.Session{s}, out.Endings...)
		}
	}
	return out, k.fails
}

func (k keptSessions) Head(context.Context, string, string, statelog.Freshness) (executordomain.Head, error) {
	return executordomain.Head{}, errors.New("a meet and its turns read what they may see alone")
}

// sessionOn is a session swe keeps, of a turn that ended in conversation on the Worklet task
// item, "" for none, working for whom kind says.
func sessionOn(turn, conversation, item string, kind executorkeep.WorkedForKind) executordomain.Session {
	s := executordomain.Session{Handle: "swe", Turn: turn, ConversationKey: conversation,
		Object: objstore.Object{Key: objstore.KeyAt(time.Now())}, WorkedFor: &executorkeep.WorkedFor{Kind: kind},
		Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}, EndedAt: time.Now().UTC()}
	if item != "" {
		s.WorkItem = taskItem(item).Ref()
	}
	return s
}

func taskItem(id string) *types.WorkItem {
	return &types.WorkItem{Backend: types.WorkWorklet, ID: id, Key: "ENG-" + id}
}

// atWork records run, working, and what its calls wrote, and answers its row.
func (r *meetRig) atWork(t *testing.T, run sandbox.PendingRun, wrote ...types.WrittenRecord) sandbox.PendingRun {
	t.Helper()
	run.Role, run.Harness = run.AgentHandle, cmp.Or(run.Harness, "claude-code")
	run.CreatedAt = time.Now().UTC()
	begun, err := r.rt.pending.BeginLaunch(t.Context(), run, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch %s: %v", run.TurnID, err)
	}
	if len(wrote) > 0 {
		if _, err := r.rt.pending.AppendBridgeCall(t.Context(), run.TurnID, sandbox.BridgeAppend{Launch: begun.LaunchID,
			Round: begun.Round, Call: sandbox.BridgeCall{Name: "comment", Seq: 1}, Wrote: wrote}); err != nil {
			t.Fatalf("AppendBridgeCall %s: %v", run.TurnID, err)
		}
	}
	return r.row(t, run.TurnID)
}

// A COLLEAGUE IS MET IN THEIR OWN SESSION ON THE WORK THE MEET IS ABOUT, the caller's, or that of
// the session of theirs its call names. A run of theirs on it joins and takes no slot, and one that
// read a message of its conversation is on it. One on another task is left to its own work, whichever
// of the two commented on the other. One that waits for a person's answer on it joins where none at
// work can, a session they ended on it is gone on with, and one new to it starts one, each in a slot.
//
// Mutations, each red: join a run on a task that one of the two commented on; start a new
// session where the seat ended one on the item in another conversation; go on with one in a
// conversation at other work, or an outsider's, unasked; look for a named session's run on
// the caller's work, or by what was written; join another run than the nearest; leave out
// what a run read; leave a run waiting for an answer out, join it before one at work or with
// no slot, or join one waiting for a permission.
func TestAColleagueIsMetInTheirOwnSessionOnTheWork(t *testing.T) {
	t.Parallel()
	const change, seats = "gitlet:change:c1", executorkeep.WorkedForSeat
	task := worklet.ItemConversation
	run := func(turn, conversation, item string) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: turn, AgentHandle: "swe", ConversationKey: conversation,
			WorkItem: taskItem(item)}
	}
	quiet := run("quiet", task("1"), "1")
	quiet.Harness = "reads-no-notes"
	review := sandbox.PendingRun{TurnID: "review", AgentHandle: "swe", ConversationKey: "forge:acme/api#12",
		WorkItem: &types.WorkItem{Backend: "forge", ID: "7#12", Key: "acme/api#12"}}
	bare := sessionOn("old", change, "1", seats)
	bare.Object = objstore.Object{}

	joins := func(turn, session, on string) meetSeatAnswer {
		return meetSeatAnswer{State: meet.StateJoined, How: meet.HowRun, TurnID: turn, Session: session, On: on}
	}
	starts := func(session, on string) meetSeatAnswer {
		return meetSeatAnswer{State: meet.StateCalled, Session: session, On: on}
	}
	answer, permission := sandboxtest.Question(besideAsked, sandbox.AskToRequester), asksPermission()
	type atWork struct {
		run sandbox.PendingRun
		// wrote is the tasks its calls commented on, read a conversation it read a
		// message of, and waits what it is parked on, of a person.
		wrote []string
		read  string
		waits sandbox.Ask
	}
	cases := []struct {
		name string
		runs []atWork
		kept keptSessions
		// names is the turn whose session the call says the meet is about.
		names string
		want  meetSeatAnswer
		// lent is that a slot is held for the run that joins.
		lent bool
	}{
		{name: "new to it", want: starts("", "")},
		{name: "at work on it in another conversation", runs: []atWork{{run: run("own", change, "1")}},
			want: joins("own", "own", "")},
		{name: "at work in its conversation under another item", runs: []atWork{{run: run("talk", task("1"), "2")}},
			want: joins("talk", "", "ENG-2")},
		{name: "at work on it, taking no message", runs: []atWork{{run: quiet}},
			want: declined("", meet.ReasonBusyOnWork)},
		{name: "at work on a task whose run commented on it",
			runs: []atWork{{run: run("other", task("2"), "2"), wrote: []string{"1"}}}, want: starts("", "")},
		{name: "at work on a task the caller commented on", runs: []atWork{{run: run("other", task("3"), "3")}},
			want: starts("", "")},
		{name: "at work on another task, having ended a session on it",
			runs: []atWork{{run: run("other", task("3"), "3")}},
			kept: keptSessions{kept: []executordomain.Session{sessionOn("old", change, "1", seats)}}, want: starts("old", "")},
		{name: "at work on a pull request, having commented on it", runs: []atWork{{run: review, wrote: []string{"1"}}},
			want: joins("review", "review", "acme/api#12")},
		{name: "at work on another task, having read a message of its conversation",
			runs: []atWork{{run: run("other", task("2"), "2"), read: task("1")}}, want: joins("other", "other", "ENG-2")},
		{name: "in two runs", runs: []atWork{{run: review, wrote: []string{"1"}}, {run: run("own", task("1"), "1")}},
			want: joins("own", "", "")},
		{name: "having ended one in its conversation, and one elsewhere since",
			kept: keptSessions{kept: []executordomain.Session{sessionOn("later", change, "1", seats),
				sessionOn("old", task("1"), "1", seats)}}, want: starts("", "")},
		{name: "having ended one in a conversation at other work now", runs: []atWork{{run: run("other", change, "9")}},
			kept: keptSessions{kept: []executordomain.Session{sessionOn("old", change, "1", seats)}}, want: starts("", "")},
		{name: "having ended one in a conversation a run at other work read a message of",
			runs: []atWork{{run: run("other", task("9"), "9"), read: change}},
			kept: keptSessions{kept: []executordomain.Session{sessionOn("old", change, "1", seats)}}, want: starts("", "")},
		{name: "having ended an outsider's",
			kept: keptSessions{kept: []executordomain.Session{sessionOn("old", change, "1", executorkeep.WorkedForOutsider)}},
			want: starts("", "")},
		{name: "having ended one that is not kept", kept: keptSessions{kept: []executordomain.Session{bare}},
			want: starts("", "")},
		{name: "whose sessions cannot be read", kept: keptSessions{fails: errors.New("no answer")}, want: starts("", "")},

		{name: "waiting for a person's answer on it", runs: []atWork{{run: run("asks", task("1"), "1"), waits: answer}},
			want: joins("asks", "", ""), lent: true},
		{name: "waiting for an answer on it, at work on it too",
			runs: []atWork{{run: run("asks", task("1"), "1"), waits: answer}, {run: run("own", change, "1")}},
			want: joins("own", "own", "")},
		{name: "waiting for an answer on it, taking no message as it works on it",
			runs: []atWork{{run: run("asks", change, "1"), waits: answer}, {run: quiet}},
			want: joins("asks", "asks", ""), lent: true},
		{name: "waiting for answers on it in two runs",
			runs: []atWork{{run: run("far", change, "1"), waits: answer}, {run: run("asks", task("1"), "1"), waits: answer}},
			want: joins("asks", "", ""), lent: true},
		{name: "waiting for an answer on another task",
			runs: []atWork{{run: run("asks", task("2"), "2"), waits: answer}}, want: starts("", "")},
		{name: "waiting for a permission on it",
			runs: []atWork{{run: run("asks", task("1"), "1"), waits: permission}},
			want: declined("", meet.ReasonBusyOnWork)},
		{name: "waiting for an answer on it, as many other runs at work as it may have",
			runs: []atWork{{run: run("asks", task("1"), "1"), waits: answer}, {run: run("a", task("8"), "8")},
				{run: run("b", task("9"), "9")}}, want: declined("", meet.ReasonAtCapacity)},
		{name: "in the session named, waiting for an answer", names: "asks",
			runs: []atWork{{run: run("asks", task("2"), "2"), waits: answer}},
			want: joins("asks", "asks", "ENG-2"), lent: true},

		{name: "in the running session named", runs: []atWork{{run: run("other", task("2"), "2")}}, names: "other",
			want: joins("other", "other", "ENG-2")},
		{name: "in the running session named, on no task and in no conversation",
			runs: []atWork{{run: sandbox.PendingRun{TurnID: "other", AgentHandle: "swe"}}}, names: "other",
			want: joins("other", "", "")},
		{name: "in the ended session named", names: "old",
			kept: keptSessions{kept: []executordomain.Session{sessionOn("old", task("2"), "2", seats)}},
			want: starts("old", "native:2")},
		{name: "in the ended session named, taken up by a run", names: "old",
			runs: []atWork{{run: run("now", task("2"), "2")}},
			kept: keptSessions{kept: []executordomain.Session{sessionOn("old", task("2"), "2", seats)}},
			want: joins("now", "now", "ENG-2")},
		{name: "in the session named, carried on by a later turn", names: "old",
			kept: keptSessions{kept: []executordomain.Session{sessionOn("later", task("2"), "2", seats)},
				taken: map[string]string{"old": "later"}}, want: starts("later", "native:2")},
		{name: "in the session named, with a run on the caller's work", names: "old",
			runs: []atWork{{run: run("own", task("1"), "1")}},
			kept: keptSessions{kept: []executordomain.Session{sessionOn("old", task("2"), "2", seats)}},
			want: starts("old", "native:2")},
		{name: "in the session named, with a run that commented on its task", names: "old",
			runs: []atWork{{run: review, wrote: []string{"2"}}},
			kept: keptSessions{kept: []executordomain.Session{sessionOn("old", task("2"), "2", seats)}},
			want: starts("old", "native:2")},
	}

	r := newMeetRig(t)
	lead := r.atWork(t, sandbox.PendingRun{TurnID: "lead-on-task", AgentHandle: "lead", ConversationKey: task("1"),
		WorkItem: taskItem("1")}, types.ItemWritten(*taskItem("3")))
	for i, tc := range cases {
		// ONE ENGINE FOR THEM ALL, each case's turns named apart.
		of := func(turn string) string {
			if turn == "" {
				return ""
			}
			return turn + "-" + strconv.Itoa(i)
		}
		t.Run(tc.name, func(t *testing.T) {
			kept := keptSessions{fails: tc.kept.fails, taken: map[string]string{}}
			for _, s := range tc.kept.kept {
				s.Turn = of(s.Turn)
				kept.kept = append(kept.kept, s)
			}
			for turn, by := range tc.kept.taken {
				kept.taken[of(turn)] = of(by)
			}
			r.e.executorSessions = kept
			for _, w := range tc.runs {
				var wrote []types.WrittenRecord
				for _, id := range w.wrote {
					wrote = append(wrote, types.ItemWritten(*taskItem(id)))
				}
				w.run.TurnID = of(w.run.TurnID)
				row := r.atWork(t, w.run, wrote...)
				if w.waits.Question != "" {
					r.parksOn(t, row.TurnID, w.waits)
				}
				if w.read == "" {
					continue
				}
				said := wakeAbout("w-"+row.TurnID, "Have a look at this")
				said.Conversation = w.read
				if err := r.e.runSteers.fileWake(t.Context(), row.TurnID, row.LaunchID, said); err != nil {
					t.Fatalf("fileWake %s: %v", row.TurnID, err)
				}
				readAll(t, r.rt.pending, row.TurnID)
			}
			want := tc.want
			want.Seat, want.TurnID, want.Session = "swe", of(want.TurnID), of(want.Session)
			slots := 0
			if want.State == meet.StateCalled || tc.lent {
				slots = 1
			}

			r.recount(t, "swe")
			got := r.answered(t, lead, meetInvite{Seat: "swe", Session: of(tc.names)})
			held, claim := r.reserved("swe"), got.Claim
			got.Claim, got.Epoch, got.LaunchID = uuid.Nil, 0, ""
			if got != want || held != slots {
				t.Errorf("swe answers %+v holding %d slots, want %+v holding %d", got, held, want, slots)
			}

			r.e.releaseMeetClaims([]uuid.UUID{claim})
			for _, w := range tc.runs {
				r.ends(t, of(w.run.TurnID))
			}
			r.recount(t, "swe")
		})
	}
}

// recount has the node count handle's seat's runs off their rows, which a case wrote.
func (r *meetRig) recount(t *testing.T, handle string) {
	t.Helper()
	if err := r.rt.coordinator.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: handle}); err != nil {
		t.Fatalf("recounting %s's runs: %v", handle, err)
	}
}

// answered is what caller's call of in is answered, nothing written and its claim held. ASKED AS A TOOL'S
// CALL IS, with the ceiling of whoever calls bound to it: the seat's own work, which nothing bounds.
func (r *meetRig) answered(t *testing.T, caller sandbox.PendingRun, in meetInvite) meetSeatAnswer {
	t.Helper()
	c, _, err := r.e.claimedCall(builtin.OutsideAnyTurn(t.Context()), uuid.New(), meetCalling{Turn: caller.TurnID, Summary: "the release plan",
		Message: "Can we ship on Friday?", Seats: []meetInvite{in}})
	if err != nil {
		t.Fatalf("%s's call of %+v: %v", caller.TurnID, in, err)
	}
	return c.answers[in.key()]
}

// A MEET ABOUT A COLLEAGUE'S SESSION GOES ON IN IT. The caller is told the task it is on and
// the record names it; the turn the call starts continues its conversation and is charged to
// that task, by the meet that called it; and what is said later goes to them as about that
// work. The meet itself stays on the caller's own, where its outcome is posted.
//
// Mutations, each red: drop the session the caller names, or the task it is told; start the
// turn in the meet's conversation, or on its item; keep the session off the record; or say a
// later message about the caller's work.
func TestAMeetAboutAColleaguesSessionGoesOnInIt(t *testing.T) {
	t.Parallel()
	theirs := worklet.ItemConversation("2")
	r := newMeetRig(t)
	kept := keptSessions{kept: []executordomain.Session{sessionOn("old", theirs, "2", executorkeep.WorkedForSeat)}}
	r.e.executorSessions, r.e.executorHeads = kept, kept
	turns := &heardTurns{}
	r.e.backends.Queue.AddPublishListener(turns.hear(func() {}))
	var mu sync.Mutex
	var said []types.MeetMessage
	r.e.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
		if msg, ok := events.DataAs[*types.MeetMessage](ev); ok && msg.For == "swe" {
			mu.Lock()
			defer mu.Unlock()
			said = append(said, *msg)
		}
	})
	onTheirs := func(conversation string, item *types.WorkItem) bool {
		return conversation == theirs && item != nil && item.ID == "2"
	}

	lead, job := r.deskTurn(t, "lead-turn")
	got, err := newMeetDesk(r.e).Call(t.Context(), lead, job, builtin.MeetCall{Summary: "the release plan",
		Message: "Can we ship on Friday?", AsksAnswer: true,
		Colleagues: []builtin.MeetColleague{{Seat: "swe", Session: "old", Needed: true}}})
	if err != nil || got.Meet == uuid.Nil {
		t.Fatalf("the call opened nothing: %+v, %v", got.Seats, err)
	}
	told := builtin.MeetSeat{Seat: "swe", Needed: true, State: meet.StateCalled, On: "native:2"}
	if len(got.Seats) != 1 || got.Seats[0] != told {
		t.Errorf("lead is told %+v, want %+v", got.Seats, told)
	}
	m := r.meetOf(t, got.Meet)
	if p := r.participant(t, m.ID, "swe"); p.Session != "old" || m.Conversation != "chatlet:c1" || m.WorkItem != nil {
		t.Errorf("the meet is on %s, %+v, with swe met in %q; want lead's thread, no task, and swe's session named",
			m.Conversation, m.WorkItem, p.Session)
	}
	var started *types.AgentTurnStarted
	eventually(t, "swe's turn to start", func() bool {
		starts, _, _ := turns.told()
		i := slices.IndexFunc(starts, func(s types.AgentTurnStarted) bool { return s.AgentHandle == "swe" })
		if i >= 0 {
			started = &starts[i]
		}
		return started != nil
	})
	if !onTheirs(started.ConversationKey, started.WorkItem) || started.WorkItemBasis != types.BasisCalledBy {
		t.Errorf("swe's turn is in %q on %+v (%s), want in its session's conversation, on its task",
			started.ConversationKey, started.WorkItem, started.WorkItemBasis)
	}

	if _, err := r.e.deliverMeet(t.Context(), m, m.Message(2, "lead", "lead-turn", nil, "And the notes?", false, ""),
		meetWriter{Seat: "lead", TurnID: "lead-turn"}, []string{"swe"}); err != nil {
		t.Fatalf("deliverMeet: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(said) != 1 || !onTheirs(said[0].Conversation, said[0].WorkItem) || !said[0].Elsewhere {
		t.Errorf("the later message reaches swe as %+v, want one about its session's work, elsewhere than the meet's", said)
	}
}

// A CALL NAMES ONLY A SESSION THE COLLEAGUE MAY BE MET IN, and is told which it may not name,
// with nobody asked: a turn that is none of theirs, one that ended in no conversation, which
// no turn can go on with, or one an outsider asked for, which only a run for the same person
// shares. One that cannot be read keeps the colleague out, as does one gone once the call is
// read again, and the call goes on by who else can join.
//
// Mutations, each red: claim a slot on a session nobody found; read another seat's turn as
// the colleague's; go on with a session in no conversation; meet a company's work in a
// running outsider's; or refuse the whole call for a session that could not be read.
func TestACallNamesOnlyASessionTheColleagueMayBeMetIn(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	r.atWork(t, sandbox.PendingRun{TurnID: "bobs", AgentHandle: "swe", ConversationKey: "mail:t1", WorkingFor: bob})
	call := func(session string) (meetCalled, error) {
		return r.e.callMeet(t.Context(), meetCalling{Turn: "lead-turn", Summary: "the release plan",
			Message: "Can we ship on Friday?", Seats: []meetInvite{{Seat: "swe", Session: session, Needed: true}}})
	}
	r.e.executorSessions = keptSessions{kept: []executordomain.Session{
		sessionOn("nowhere", "", "2", executorkeep.WorkedForSeat)}}
	for name, tc := range map[string]struct{ session, says string }{
		"no turn at all":                    {uuid.NewString(), "swe has no session by the turn id"},
		"another seat's turn":               {"lead-turn", "swe has no session by the turn id"},
		"one that ended in no conversation": {"nowhere", "swe has no session by the turn id"},
		"an outsider's run":                 {"bobs", apartLine},
	} {
		got, err := call(tc.session)
		refused, ok := errors.AsType[*meetRunRefused](err)
		if !ok || !errors.Is(err, errMeetRunRefused) || !strings.Contains(refused.said, tc.says) || got.Meet != nil {
			t.Errorf("%s: the call answers %+v, %v; want refused, saying %q", name, got, err, tc.says)
		}
	}

	none := declined("swe", meet.ReasonUnavailable)
	r.e.executorSessions = keptSessions{fails: errors.New("no answer")}
	if got, err := call("old"); err != nil || got.Meet != nil || !slices.Equal(got.Seats, []meetSeatAnswer{none}) {
		t.Errorf("a session that cannot be read answers %+v, %v; want swe unavailable", got, err)
	}
	r.e.executorSessions = keptSessions{}
	answers := map[string]meetSeatAnswer{}
	if err := r.e.checkMeetSessions(t.Context(), r.row(t, "lead-turn"), []meetInvite{{Seat: "swe", Session: "old"}},
		answers, true); err != nil || answers["swe"] != none {
		t.Errorf("a session gone as the call is read again answers %+v, %v; want swe unavailable", answers, err)
	}
	if n := r.reserved("swe"); n != 0 {
		t.Errorf("swe holds %d slots after calls that met nobody", n)
	}
	for name, seats := range map[string][]meetInvite{
		"two sessions of one colleague": {{Seat: "swe", Session: "a"}, {Seat: "swe", Session: "b"}},
		"a run of the caller's own":     {{Seat: "lead", Run: "lead-two", Session: "a"}},
	} {
		if got, err := meetInvitesOf(r.row(t, "lead-turn"), seats); err == nil {
			t.Errorf("%s: invites %+v, want refused", name, got)
		}
	}
}

// A LAPSED CLAIM IS TAKEN AGAIN WHERE THE RECORD SAYS THE SEAT IS MET: in the conversation of
// the session it names, else in the meet's own, whatever the seat ended on the task since.
// The turn goes on there, so a second run of the seat may not start beside it.
//
// Mutations, each red: decide the seat again without the session the record names; or, where
// it names none, look for one to go on with.
func TestALapsedClaimIsTakenAgainWhereTheRecordSaysTheSeatIsMet(t *testing.T) {
	t.Parallel()
	own, theirs := worklet.ItemConversation("1"), "gitlet:change:c1"
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	lead := r.atWork(t, sandbox.PendingRun{TurnID: "lead-on-task", AgentHandle: "lead", ConversationKey: own,
		WorkItem: taskItem("1")})
	r.e.executorSessions = keptSessions{kept: []executordomain.Session{
		sessionOn("old", theirs, "1", executorkeep.WorkedForSeat)}}
	claimed := func(conversation string) error {
		claim, err := r.rt.coordinator.ClaimMeet(t.Context(), sandbox.MeetAsk{Handle: "swe",
			Conversation: conversation, Meet: uuid.New()})
		if err == nil {
			r.rt.coordinator.ReleaseMeetClaim(claim)
		}
		return err
	}
	for _, tc := range []struct{ session, met, free string }{{"old", theirs, own}, {"", own, theirs}} {
		id := uuid.New()
		m, _, err := meet.Open(id, meetCallOf(lead, id, "the release plan"),
			[]meet.Participant{{Seat: "swe", State: meet.StateCalled, Session: tc.session}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		bound := r.e.bindMeetClaim(t.Context(), r.rt, m, "swe", uuid.New(), "run-in-"+tc.met)
		if bound.release == nil {
			t.Fatalf("met in session %q, swe's claim came to %+v, want it taken again", tc.session, bound)
		}
		if there, apart := claimed(tc.met), claimed(tc.free); !errors.Is(there, sandbox.ErrConversationBusy) || apart != nil {
			t.Errorf("met in session %q: a second claim in %s is %v and one in %s %v, want the first alone refused",
				tc.session, tc.met, there, tc.free, apart)
		}
		bound.release()
	}
}
