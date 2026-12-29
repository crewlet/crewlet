package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// Two conversations of an agent's emails.
const (
	hersThread = "email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7"
	hisThread  = "email:0193f0c3-1111-7a14-8b2f-61c9e2d0a7f7"
)

// asSeat, asOutsider and asStranger are whom a turn works for.
func asSeat(seat string) *types.WorkingFor {
	return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: seat}
}

func asOutsider(thread string) *types.WorkingFor {
	return &types.WorkingFor{Kind: types.WorkingForOutsider, Login: thread}
}

// WHAT THE ENGINE ITSELF SHOWS A TURN OF ITS AGENT'S PAST IS DECIDED AS A TOOL'S ANSWER IS: all of it to the
// agent's own work, an email's own conversation to work that it started, none to work for a colleague who
// doesn't lead the agent, nor for a stranger, NOR WHERE WHO MAY SEE IT CAN'T BE TOLD. And off a run's row it
// is decided as it was for its turn, whose row says that a stranger's wake started it and not whose.
//
// Mutations, each red: let the undecided see all, or leave the ceiling's kind out of a row's reading.
func TestWhatTheEngineTellsATurnOfItsPastIsBoundByTheSameDecision(t *testing.T) {
	t.Parallel()
	chart := audienceChart(t)
	e := &Engine{}
	e.epoch.current.Store(&Company{Org: chart})
	thread := executorkeep.EmailSight{Scope: executorkeep.EmailsOfThread, Conversation: hersThread}
	for name, tc := range map[string]struct {
		run  sandbox.PendingRun
		from []types.CanonicalIdentity
		want executorkeep.EmailSight
	}{
		"its own work":         {want: executorkeep.EmailSight{Scope: executorkeep.EmailsAll}},
		"an email's wake":      {run: sandbox.PendingRun{ConversationKey: hersThread, WorkingFor: asOutsider(hersThread)}, want: thread},
		"work for its writer":  {run: sandbox.PendingRun{ConversationKey: "chat:a", WorkingFor: asOutsider(hersThread)}, want: thread},
		"another agent's work": {run: sandbox.PendingRun{Requester: "qa"}, want: executorkeep.EmailSight{Scope: executorkeep.EmailsNone}},
		"a person's work, whom this node can't look up": {run: sandbox.PendingRun{Requester: "ada"},
			want: executorkeep.EmailSight{Scope: executorkeep.EmailsNone}},
		"a stranger's wake": {from: []types.CanonicalIdentity{{}}, run: sandbox.PendingRun{CeilingKind: authz.CeilingStranger},
			want: executorkeep.EmailSight{Scope: executorkeep.EmailsNone}},
	} {
		tc.run.TurnID, tc.run.AgentHandle, tc.want.Turn = "t1", "swe", "t1"
		turn := &turnctx.Turn{RunID: "t1", Seat: chart.AgentSeatByHandle("swe"), Org: chart, Senders: tc.from,
			ConversationKey: tc.run.ConversationKey, Requester: tc.run.Requester, WorkingFor: tc.run.WorkingFor}
		if got := e.emailSight(t.Context(), turn); got != tc.want {
			t.Errorf("%s: the turn sees %+v, want %+v", name, got, tc.want)
		}
		if got := e.emailSightOfRun(t.Context(), tc.run); got != tc.want {
			t.Errorf("%s: off its row the turn sees %+v, want %+v", name, got, tc.want)
		}
	}
	gone := sandbox.PendingRun{TurnID: "t1", AgentHandle: "nobody"}
	if got := e.emailSightOfRun(t.Context(), gone); got != (executorkeep.EmailSight{Scope: executorkeep.EmailsNone, Turn: "t1"}) {
		t.Errorf("a run of a seat that the company has no more sees %+v, want none", got)
	}
}

// A CONVERSATION GOES ON WITH NO TURN WHOSE EMAIL ITS NEXT ONE MAY NOT SEE: in a chat that several people
// write in, the lead has the agent read an email and a colleague writes next, whose turn would have the
// email in the very session it goes on with. That turn starts from the last one it may see, is told nothing
// of the other, and leaves it for a turn that may. WHO HAD THE AGENT WRITE AN EMAIL GOES ON where they were.
// What the next turn takes up, or is told, its own run holds from its launch on, and its harness that
// searches is handed the others by the same decision.
//
// Mutations, each red: read the head whole, hand the launch no mark, or no sight, or leave the mark off the
// records of its notes.
func TestAConversationGoesOnWithWhatItsNextTurnMaySee(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		works *types.WorkingFor
		base  string
		told  []string
		holds executorkeep.EmailHeld
		sees  executorkeep.EmailScope
	}{
		"a colleague": {works: asSeat("pm"), base: "plain", told: []string{"plain"}, sees: executorkeep.EmailsNone},
		"who had it write": {works: asSeat("qa"), base: "wrote", told: []string{"plain", "wrote"},
			holds: executorkeep.EmailWritten, sees: executorkeep.EmailsNone},
		"its own work": {base: "read", told: []string{"plain", "wrote", "read"}, holds: executorkeep.EmailOfMany,
			sees: executorkeep.EmailsAll},
		"the email's writer": {works: asOutsider(hersThread), base: "read", told: []string{"plain", "read"}, holds: hersThread,
			sees: executorkeep.EmailsOfThread},
	} {
		searched := &sightsAsked{}
		k := newConversingLaunch(t, 0, 0, func(o *sandbox.CoordinatorOptions) { o.Searches = searched })
		k.jobs.Searches = true
		k.c.Org.Roles = append(k.c.Org.Roles, &org.Role{Name: "QA", DeclaredHandle: "qa"}, &org.Role{Name: "PM", DeclaredHandle: "pm"})
		k.c.Org.Normalize()
		k.seat = k.c.Org.AgentSeatByHandle("swe")
		ended := func(turn string, held executorkeep.EmailHeld, worked string) {
			row := k.log.endedTurn(turn, "s-"+turn, turn+"'s transcript", 1000)
			row.Emails, row.WorkedFor = held, &executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: worked}
			k.log.rows[turn] = row
		}
		ended("plain", executorkeep.EmailNone, "pm")
		ended("wrote", executorkeep.EmailWritten, "qa")
		ended("read", hersThread, "pm")
		ended("site", executorkeep.EmailOfSite, "pm")
		id := uuid.NewString()
		turn := &turnctx.Turn{RunID: id, WorkKey: "wk-" + id, Seat: k.seat, Org: k.c.Org, ConversationKey: k.key, WorkingFor: tc.works}
		read := k.readFor(turn)
		if read.frozen() == nil || read.frozen().Session == nil || read.frozen().Session.Turn != tc.base ||
			!slices.Equal(read.told, tc.told) || read.holds() != tc.holds {
			t.Errorf("%s: the next turn goes on with %+v, is told of %q and holds %q; want %s, %q and %q", name, read.frozen(),
				read.told, read.holds(), tc.base, tc.told, tc.holds)
			continue
		}
		for _, hidden := range []string{"wrote", "read", "site"} {
			if !slices.Contains(tc.told, hidden) && strings.Contains(read.endingsBlock(), hidden) {
				t.Errorf("%s: the next turn is told of %q:\n%s", name, hidden, read.endingsBlock())
			}
		}
		l := launcherOn(k.e, k.c, k.seat, id)
		l.turn, l.conversation = turn, read
		if _, err := k.launch(t, l, l.ProbeSession(k.ctx), read.endingsBlock()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		row, found, err := k.e.sandbox.Load().pending.Get(k.ctx, id)
		if err != nil || !found || row.Emails != tc.holds {
			t.Errorf("%s: the run's row says that it holds %q (%v, %v), want %q", name, row.Emails, found, err, tc.holds)
		}
		if got := searched.last(); got.Scope != tc.sees || got.Turn != id {
			t.Errorf("%s: its harness is handed the sessions that %+v shows, want %q", name, got, tc.sees)
		}
		if got := identityOfRef(l.runTurnRef(k.ctx)).emails; got != tc.holds {
			t.Errorf("%s: what becomes of a note to the run says that its turn holds %q, want %q", name, got, tc.holds)
		}
	}
}

// sightsAsked is a log of searched sessions that has none, and what each launch asked it by.
type sightsAsked struct{ sights []executorkeep.EmailSight }

func (s *sightsAsked) Searched(_ context.Context, _, _, _ string, _ executorkeep.SearchedKept,
	sight executorkeep.EmailSight) (sandbox.SearchedRows, error) {
	s.sights = append(s.sights, sight)
	return sandbox.SearchedRows{}, nil
}

func (s *sightsAsked) last() executorkeep.EmailSight {
	if len(s.sights) == 0 {
		return executorkeep.EmailSight{}
	}
	return s.sights[len(s.sights)-1]
}

// A TURN BEGINS WITH WHAT ITS WAKES BRING OF EMAILS beyond its own conversation: what a site sent, apart from
// all else, and what the turn that planned a follow-up held, whose words its task has. A turn whose run
// recorded no row says it at its end.
//
// Mutation: read a site's email as any other, or drop a fire's mark.
func TestATurnHoldsWhatItsWakesBringOfEmails(t *testing.T) {
	t.Parallel()
	emailOfSite := &types.ExternalNotification{NotificationSource: emailwake.Source, Metadata: map[string]string{
		"email_id": uuid.NewString(), "email_who": string(email.WhoSite)}}
	about, ok := emailwake.AboutOf(emailOfSite)
	if !ok || about.Who != email.WhoSite {
		t.Fatalf("the premise: the wake is about %+v, %v", about, ok)
	}
	fire := func(held executorkeep.EmailHeld) *events.Event {
		return events.New(types.TaskAssigned{FollowUp: &types.FollowUpFire{ID: uuid.NewString(), Seat: "swe", Task: "call back",
			Emails: held}}, events.TraceContext{})
	}
	site, chat := events.New(*emailOfSite, events.TraceContext{}), events.New(types.TaskAssigned{TaskID: "task-1"}, events.TraceContext{})
	for name, tc := range map[string]struct {
		wakes []*events.Event
		want  executorkeep.EmailHeld
	}{
		"nothing of any":            {wakes: []*events.Event{chat, fire("")}},
		"a site's":                  {wakes: []*events.Event{chat, site}, want: executorkeep.EmailOfSite},
		"a follow-up out of one":    {wakes: []*events.Event{fire(hersThread)}, want: hersThread},
		"follow-ups out of several": {wakes: []*events.Event{fire(hersThread), fire(hisThread)}, want: executorkeep.EmailOfMany},
	} {
		got := emailsBrought(tc.wakes)
		if got != tc.want {
			t.Errorf("%s: a turn begins with %q, want %q", name, got, tc.want)
		}
		if end := telTurnEnd(turnTelemetry{handle: "swe", emails: got}, executorkeep.Ending{}); end.Emails != tc.want {
			t.Errorf("%s: its end says %q, want %q", name, end.Emails, tc.want)
		}
	}
}

// A RUN TOLD OF TURNS THAT HOLD EMAILS HOLDS THEM FROM THEN ON, AND SAYS SO FIRST. What the seat ended
// meanwhile is asked by what the run's turn may see, on the log and among the runs whose end is not there yet;
// and where its row can't say what it is told, it is told nothing.
//
// Mutations, each red: ask the log by no bound of the run's own, tell a hidden end off its row, leave the
// run's row as it was, or tell on where the row is gone.
func TestARunToldOfTurnsWithEmailsHoldsThem(t *testing.T) {
	t.Parallel()
	r := newRunsRig(t).charted(t)
	launch := func(turn, conversation string, w *types.WorkingFor, held executorkeep.EmailHeld) {
		r.begin(t, sandbox.PendingRun{TurnID: turn, AgentID: sweAgent, AgentHandle: "swe", Role: "SWE", Harness: "claude-code",
			WorkingFor: w, TaskDescription: "the words of " + turn, ConversationKey: conversation, TraceID: "tr-1", Emails: held,
			CreatedAt: time.Now().UTC(), Steer: sandbox.RunSteer{Seat: r.steers.anchor(turn, sweAgent, "swe")}})
	}
	launch("own", "chat:a", nil, "")
	launch("qas", "chat:a", asSeat("qa"), "")
	launch("unlogged", "chat:a", nil, hisThread)
	if _, wrote, err := r.store.OweEnd(t.Context(), "unlogged", []byte(`{"outcome":"completed","completed_work":"told him"}`),
		sandbox.EndFacts{}); err != nil || !wrote {
		t.Fatalf("OweEnd = %v, %v", wrote, err)
	}
	var asked executordomain.EndedSinceAsk
	r.desk.ended = func(_ context.Context, ask executordomain.EndedSinceAsk) (executordomain.EndedSince, error) {
		asked = ask
		var out executordomain.EndedSince
		if held := executorkeep.EmailHeld(hersThread); ask.Sight.Shows("logged", held) {
			out.Turns = []executordomain.Session{{Handle: "swe", Turn: "logged", ConversationKey: "chat:a", Emails: held,
				Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, CompletedWork: "answered her"}}}
		}
		out.Total = len(out.Turns)
		return out, nil
	}
	told := func(turn string, scope executorkeep.EmailScope, want []string, holds executorkeep.EmailHeld) {
		t.Helper()
		got, err := r.desk.Meanwhile(t.Context(), turn, 0)
		if err != nil {
			t.Fatal(err)
		}
		var turns []string
		for _, s := range got.Turns {
			turns = append(turns, s.Turn)
		}
		if !slices.Equal(turns, want) || got.Total != len(want) || asked.Sight.Scope != scope {
			t.Errorf("%s is told of %q (%d in all) by %+v, want %q by %q", turn, turns, got.Total, asked.Sight, want, scope)
		}
		if row := mustRow(t, r.store, turn); row.Emails != holds {
			t.Errorf("the row of %s says that it holds %q, want %q", turn, row.Emails, holds)
		}
	}
	told("qas", executorkeep.EmailsNone, nil, executorkeep.EmailNone)
	told("own", executorkeep.EmailsAll, []string{"logged", "unlogged"}, executorkeep.EmailOfMany)

	launch("reading", "chat:b", nil, hersThread)
	launch("answering", hersThread, asOutsider(hersThread), "")
	around, err := r.desk.Around(t.Context(), "own")
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, run := range around {
		titles[run.Turn] = run.Title
		if !run.OwnSeat || run.Stage == "" || run.Started.IsZero() {
			t.Errorf("%s is shown as %+v, want where it stands", run.Turn, run)
		}
	}
	if len(titles) != 3 || titles["qas"] != "the words of qas" || titles["reading"] != "" || titles["answering"] != "" {
		t.Errorf("the runs around are titled %q, want no title of one that holds an email", titles)
	}

	rt := r.e.sandbox.Load()
	r.e.sandbox.Store(&sandboxRuntime{pending: unheld{rt.pending}, coordinator: rt.coordinator})
	launch("late", "chat:a", nil, "")
	if got, err := r.desk.Meanwhile(t.Context(), "late", 0); !errors.Is(err, sandbox.ErrRunGone) || len(got.Turns) != 0 {
		t.Errorf("a run whose row can't say what it holds is told %+v, %v", got, err)
	}
}

// unheld is a store whose rows can't say what a run holds of emails.
type unheld struct{ sandbox.PendingStore }

func (unheld) HoldEmails(context.Context, string, executorkeep.EmailHeld) (executorkeep.EmailHeld, error) {
	return executorkeep.EmailNone, sandbox.ErrRunGone
}

// THE TOOLS SAY WHAT A RUN HOLDS ON ITS ROW, and a node without rows says that it can't.
func TestWhatAToolHoldsIsOnTheRunsRow(t *testing.T) {
	t.Parallel()
	if _, err := (&Engine{}).holdEmails(t.Context(), "own", hersThread); !errors.Is(err, errNoRunRows) {
		t.Errorf("a node with no runs answers %v", err)
	}
	r := newRunsRig(t)
	r.launch(t, "own", "", "claude-code", "x", "")
	past := r.e.emailPast()
	if _, err := past.Holds(t.Context(), "own", hersThread); err != nil {
		t.Fatal(err)
	}
	if held, err := past.Holds(t.Context(), "own", executorkeep.EmailWritten); err != nil || held != executorkeep.EmailOfMany {
		t.Errorf("a run that read an email and wrote one holds %q, %v", held, err)
	}
	if row := mustRow(t, r.store, "own"); row.Emails != executorkeep.EmailOfMany {
		t.Errorf("its row says %q", row.Emails)
	}
	if _, err := past.Holds(t.Context(), "gone", hersThread); !errors.Is(err, sandbox.ErrRunGone) {
		t.Errorf("a run with no row answers %v", err)
	}
}
