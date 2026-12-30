package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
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
// is decided as it was for its turn, whose row says that a stranger's wake started it and not whose. WHOEVER'S CALL
// THE ENGINE DECIDES IT IN, it goes by whom that turn works for, and never by who calls.
//
// Mutations, each red: let the undecided see all, leave the ceiling's kind out of a row's reading, or take the ceiling
// that is bound to a call.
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
		for of, ctx := range map[string]context.Context{"by itself": t.Context(), "in a call": builtin.OutsideAnyTurn(t.Context())} {
			if got := e.emailSight(ctx, turn); got != tc.want {
				t.Errorf("%s: %s the turn sees %+v, want %+v", name, of, got, tc.want)
			}
			if got := e.goesOnWithRun(ctx, tc.run).Emails; got != tc.want {
				t.Errorf("%s: %s, off its row, the turn sees %+v, want %+v", name, of, got, tc.want)
			}
		}
	}
	gone := sandbox.PendingRun{TurnID: "t1", AgentHandle: "nobody"}
	if got := e.goesOnWithRun(t.Context(), gone).Emails; got != (executorkeep.EmailSight{Scope: executorkeep.EmailsNone, Turn: "t1"}) {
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
		"its own work with their words": {works: types.WithWords(nil, "swe", hersThread), base: "read", told: []string{"plain", "read"},
			holds: hersThread, sees: executorkeep.EmailsOfThread},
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
// and where its row can't say what it is told, it is told nothing. WHO HAD AN EMAIL WRITTEN BY ANOTHER RUN has
// theirs told of it, or that one would write it again: BUT NOT WHERE AN OUTSIDER'S WORDS CAME WITH THE WORK, which
// answers that outsider and writes first to nobody.
//
// Mutations, each red: ask the log by no bound of the run's own, tell a hidden end off its row, leave the
// run's row as it was, or what it is told without a word of what it holds by that, tell on where the row is gone,
// weigh an end off its row by the emails alone, or leave out whose words came with the run's work.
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
	launch("wrote", "chat:a", asSeat("qa"), executorkeep.EmailWritten)
	for _, ends := range []string{"unlogged", "wrote"} {
		if _, wrote, err := r.store.OweEnd(t.Context(), ends, []byte(`{"outcome":"completed","completed_work":"told him"}`),
			sandbox.EndFacts{}); err != nil || !wrote {
			t.Fatalf("OweEnd of %s = %v, %v", ends, wrote, err)
		}
	}
	var asked executordomain.EndedSinceAsk
	r.desk.ended = func(_ context.Context, ask executordomain.EndedSinceAsk) (executordomain.EndedSince, error) {
		asked = ask
		var out executordomain.EndedSince
		if held := executorkeep.EmailHeld(hersThread); ask.Seen.Shows("logged", held, nil) {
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
		if !slices.Equal(turns, want) || got.Total != len(want) || asked.Seen.Emails.Scope != scope {
			t.Errorf("%s is told of %q (%d in all) by %+v, want %q by %q", turn, turns, got.Total, asked.Seen, want, scope)
		}
		if row := mustRow(t, r.store, turn); row.Emails != holds || got.Emails != holds {
			t.Errorf("the row of %s says that it holds %q, and what it is told %q; want %q", turn, row.Emails, got.Emails, holds)
		}
	}
	launch("pms", "chat:a", asSeat("pm"), "")
	launch("qas-with-hers", "chat:a", types.WithWords(asSeat("qa"), "swe", hersThread), "")
	told("pms", executorkeep.EmailsNone, nil, executorkeep.EmailNone)
	told("qas-with-hers", executorkeep.EmailsNone, nil, executorkeep.EmailNone)
	told("qas", executorkeep.EmailsNone, []string{"wrote"}, executorkeep.EmailWritten)
	told("own", executorkeep.EmailsAll, []string{"logged", "unlogged", "wrote"}, executorkeep.EmailOfMany)

	launch("reading", "chat:b", nil, hersThread)
	launch("answering", hersThread, asOutsider(hersThread), "")
	around, err := r.desk.Around(t.Context(), &turnctx.Turn{RunID: "own"})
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
	if len(titles) != 5 || titles["pms"] != "the words of pms" || titles["qas"]+titles["reading"]+titles["answering"] != "" {
		t.Errorf("the runs around are titled %q, want no title of one that holds an email", titles)
	}

	rt := r.e.sandbox.Load()
	r.e.sandbox.Store(&sandboxRuntime{pending: unheld{rt.pending}, coordinator: rt.coordinator})
	launch("late", "chat:a", nil, "")
	if got, err := r.desk.Meanwhile(t.Context(), "late", 0); !errors.Is(err, sandbox.ErrRunGone) || len(got.Turns) != 0 {
		t.Errorf("a run whose row can't say what it holds is told %+v, %v", got, err)
	}
}

// A RUN THAT A MEET STARTED IN ANOTHER CONVERSATION THAN ITS OWN IS TOLD, WHENEVER IT GOES ON, OF NO TURN THAT ITS START WOULD
// NOT HAVE READ: of none but those whose work came with the same words from outside the company as its own, whether the
// log has their end or a run's row still owes it. Its row says that it was started so, as no wake does by then. One that
// its own conversation woke is told of them all.
//
// Mutations, each red: leave out of its row where it was started; or go by what it may see of emails alone as it goes on.
func TestARunStartedElsewhereIsToldOfNoOtherWordsAsItGoesOn(t *testing.T) {
	t.Parallel()
	r := newRunsRig(t).charted(t)
	launch := func(turn string, w *types.WorkingFor, base *sandbox.ConversationBase) {
		r.begin(t, sandbox.PendingRun{TurnID: turn, AgentID: sweAgent, AgentHandle: "swe", Role: "SWE", Harness: "claude-code",
			WorkingFor: w, TaskDescription: "the words of " + turn, ConversationKey: "chat:a", TraceID: "tr-1", Base: base,
			CreatedAt: time.Now().UTC(), Steer: sandbox.RunSteer{Seat: r.steers.anchor(turn, sweAgent, "swe")}})
	}
	hers := types.WithWords(asSeat("qa"), "swe", hersThread)
	launch("owed", asSeat("qa"), nil)
	launch("owed-hers", hers, nil)
	for _, ends := range []string{"owed", "owed-hers"} {
		if _, wrote, err := r.store.OweEnd(t.Context(), ends, []byte(`{"outcome":"completed","completed_work":"done"}`),
			sandbox.EndFacts{}); err != nil || !wrote {
			t.Fatalf("OweEnd of %s = %v, %v", ends, wrote, err)
		}
	}
	r.desk.ended = func(_ context.Context, ask executordomain.EndedSinceAsk) (executordomain.EndedSince, error) {
		var out executordomain.EndedSince
		for _, s := range []executordomain.Session{keptOf("logged", "chat:a", "", forLead, ""), keptOf("logged-hers", "chat:a", "", forLeadWithHers, "")} {
			if ask.Seen.Shows(s.Turn, s.Emails, s.WorkedFor) {
				out.Turns = append(out.Turns, s)
			}
		}
		out.Total = len(out.Turns)
		return out, nil
	}
	launch("elsewhere", asSeat("pm"), &sandbox.ConversationBase{ReadThrough: 1, Elsewhere: true})
	launch("elsewhere-hers", types.WithWords(asSeat("pm"), "swe", hersThread), &sandbox.ConversationBase{ReadThrough: 1, Elsewhere: true})
	launch("woken", asSeat("pm"), &sandbox.ConversationBase{ReadThrough: 1})
	for turn, want := range map[string][]string{
		"elsewhere":      {"logged", "owed"},
		"elsewhere-hers": {"logged-hers", "owed-hers"},
		"woken":          {"logged", "logged-hers", "owed", "owed-hers"},
	} {
		got, err := r.desk.Meanwhile(t.Context(), turn, 0)
		if err != nil {
			t.Fatal(err)
		}
		var turns []string
		for _, s := range got.Turns {
			turns = append(turns, s.Turn)
		}
		if slices.Sort(turns); !slices.Equal(turns, want) {
			t.Errorf("%s is told of %q as it goes on, want %q", turn, turns, want)
		}
	}
}

// EVERY RECORD OF A TURN SAYS WHAT ITS RUN'S BRIEF TOLD IT OF EMAILS, FROM THAT BRIEF ON, the one that ends its part included: the
// review sent it back while another turn of its seat had answered an email, and the run that follows is told of that one.
//
// Mutation: end the part by what the turn held as it began.
func TestATurnToldOfAnEmailSaysSoToItsPartsEnd(t *testing.T) {
	t.Parallel()
	c := newSteerCaseOn(t, &reviewWatch{sendBack: 1}, nil)
	company, desk := c.e.Company(), newRunsDesk(c.e)
	company.Config.TurnEngine.MaxIterations = 2 // room for the round that the review sends back
	desk.ended = func(context.Context, executordomain.EndedSinceAsk) (executordomain.EndedSince, error) {
		answered := keptOf("answered", "chat:b", "", forLead, hersThread)
		answered.AskExcerpt = "what would the ladder cost"
		return executordomain.EndedSince{Turns: []executordomain.Session{answered}, Total: 1, Unbriefed: 1}, nil
	}
	company.RunsAround = desk
	parkOnARun(t, c.e, c.rig, "run-1")
	before := len(c.q.History())
	if err := c.rig.collect(t, "run-1"); err != nil || len(c.rig.started()) != 2 {
		t.Fatalf("premise: the review sends the turn to a second run: %v, %d runs", err, len(c.rig.started()))
	}
	told, ends := false, 0
	for _, ev := range c.q.History()[before:] {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if told = told || strings.Contains(string(raw), "what would the ladder cost"); told && ev.Emails != hersThread &&
			strings.Contains(string(raw), "run-1") {
			t.Errorf("%s says that its turn held %q of its agent's emails, want %q", ev.Type, ev.Emails, hersThread)
		}
		if _, ok := events.DataAs[*types.AgentTurnCompleted](ev); ok && told {
			ends++
		}
	}
	if !told || ends != 1 {
		t.Errorf("the brief is on the record: %v, and after it %d ends of the turn's part, want the one", told, ends)
	}
}

// unheld is a store whose rows can't say what a run holds of emails.
type unheld struct{ sandbox.PendingStore }

func (unheld) HoldEmails(context.Context, string, executorkeep.EmailHeld) (executorkeep.EmailHeld, error) {
	return executorkeep.EmailNone, sandbox.ErrRunGone
}

// THE TOOLS SAY WHAT A RUN HOLDS ON ITS ROW, and whose words came with its work, and a node without rows says that it
// can't. THE EVENT OF A TOOL HAS IT OFF THAT ROW, and holds some where the row can't be read: what an agent looked up
// of an email would be shown to everybody otherwise. A node that keeps no runs has none that read an email, so there
// its conversation says it all.
//
// Mutation: let an unread row hold none, or some where there are no rows.
func TestWhatAToolHoldsIsOnTheRunsRow(t *testing.T) {
	t.Parallel()
	if _, err := (&Engine{}).holdEmails(t.Context(), "own", hersThread); !errors.Is(err, errNoRunRows) {
		t.Errorf("a node with no runs answers %v", err)
	}
	if err := (&Engine{}).holdWords(t.Context(), "own", hersThread); !errors.Is(err, errNoRunRows) {
		t.Errorf("a node with no runs says whose words came with one: %v", err)
	}
	r := newRunsRig(t)
	r.launch(t, "own", "", "claude-code", "x", "")
	past := r.e.emailPast()
	if err := past.Words(t.Context(), "own", hersThread); err != nil {
		t.Fatal(err)
	}
	if of, _ := sandbox.CarrierOf(mustRow(t, r.store, "own")).OutsidersWords(); of != hersThread {
		t.Errorf("its row says that the words of %q came with it", of)
	}
	if err := past.Words(t.Context(), "gone", hersThread); !errors.Is(err, sandbox.ErrRunGone) {
		t.Errorf("the words for a run with no row are taken: %v", err)
	}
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

	r.launch(t, "reading", "", "claude-code", "x", "")
	if _, err := past.Holds(t.Context(), "reading", hersThread); err != nil {
		t.Fatal(err)
	}
	rt, unread := r.e.sandbox.Load(), &Engine{}
	unread.sandbox.Store(&sandboxRuntime{pending: unheld{rt.pending}, coordinator: rt.coordinator})
	for name, tc := range map[string]struct {
		on           *Engine
		conversation string
		want         executorkeep.EmailHeld
	}{
		"off its row":                          {r.e, "chat:a", hersThread},
		"off its row, in another conversation": {r.e, hisThread, executorkeep.EmailOfMany},
		"with a row that can't be read":        {unread, "chat:a", executorkeep.EmailOfMany},
		"where there are no rows":              {&Engine{}, "chat:a", executorkeep.EmailNone},
		"where there are none, in an email's":  {&Engine{}, hersThread, hersThread},
	} {
		turn := &turnctx.Turn{RunID: "reading", ConversationKey: tc.conversation}
		if got := (toolEvents{tc.on}).EmailsHeld(t.Context(), turn); got != tc.want {
			t.Errorf("%s, a tool's event holds %q, want %q", name, got, tc.want)
		}
	}
}

// A RUN HOLDS WHAT THE SUMMARY OF A LOST SESSION HELD. Where the conversation's newest session was lost, its next
// run is handed the summary that was kept of it, also where the account of how its turns ended has no room left for
// that one and says nothing of it.
//
// Mutation: go by the turns that were told alone.
func TestARunHoldsWhatTheSummaryOfALostSessionHeld(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	row := k.log.endedTurn("lost", "s-lost", "lost's transcript", 1000)
	row.Object, row.Emails = objstore.Object{}, hersThread
	row.Ending.Unkept = &executorkeep.Unkept{Loss: executorkeep.LossTooLarge, LaunchSeq: 1, CaptureSeq: 2,
		Reason: "the session is past its bound"}
	k.log.rows["lost"] = row
	if got := k.read("t2"); got.lost == nil || got.lost.LostTurn != "lost" || got.holds() != hersThread {
		t.Fatalf("told of the lost turn the next one holds %q (%+v), want that turn's email", got.holds(), got.lost)
	}
	account := strings.Repeat("landed a fix. ", 4<<10/14) // about what one account may be, so that eight have no room
	for i := range 8 {
		k.log.endingOnly(fmt.Sprintf("later-%d", i), account)
	}
	read := k.read("t2")
	if read.lost == nil || read.lost.LostTurn != "lost" || slices.Contains(read.told, "lost") {
		t.Fatalf("the premise: the next turn is told of %q and that %+v was lost", read.told, read.lost)
	}
	if got := read.holds(); got != hersThread {
		t.Errorf("handed the summary of a turn that it isn't told of, a run holds %q, want %q", got, hersThread)
	}
}

// EVERY RECORD OF HOW A TURN ENDED SAYS WHAT IT HELD OF EMAILS, the ones that no phase of it publishes too: that a
// person stopped it, that it panicked, that its wake is given up. Why, in any of them, can say an email's words again.
// WHAT ITS CONVERSATION BROUGHT IT no wake says, so its frame returns that; a panic leaves the wakes' alone, and a run
// that another frame ends has it on its row. So does the record of a wake that it took on, beside what that wake
// holds, and of a person's hold of its browser, whose note and titles are words too: it holds some where the row is gone.
//
// Mutations, each red: leave the mark off any of these records, go by the wakes alone, or return without it.
func TestEveryRecordOfHowATurnEndedSaysWhatItHeldOfEmails(t *testing.T) {
	t.Parallel()
	fire := events.New(types.TaskAssigned{TaskID: "task-1", FollowUp: &types.FollowUpFire{ID: uuid.NewString(), Seat: "swe",
		Task: "call back", Emails: hersThread}}, events.NewTrace())
	chat := events.New(types.TaskAssigned{TaskID: "task-1"}, events.NewTrace())
	stop, broke := &stopError{pause: janeStops(), handle: "swe"}, errors.New("status 1")
	for name, tc := range map[string]struct {
		wake   *events.Event
		held   executorkeep.EmailHeld
		err    error
		panics bool
		kinds  []string
		want   executorkeep.EmailHeld
	}{
		"stopped, with none":                  {wake: chat, err: stop, kinds: []string{"agent_turn_stopped"}},
		"stopped, on a follow-up out of one":  {wake: fire, err: stop, kinds: []string{"agent_turn_stopped"}, want: hersThread},
		"stopped, in a chat that had read it": {wake: chat, held: hisThread, err: stop, kinds: []string{"agent_turn_stopped"}, want: hisThread},
		"broken, once it had read another":    {wake: fire, held: hisThread, err: broke, kinds: []string{"turn_trigger_skipped"}, want: executorkeep.EmailOfMany},
		"panicked":                            {wake: fire, panics: true, kinds: []string{"turn.guard_breach", "turn_trigger_skipped"}, want: hersThread},
	} {
		var kinds []string
		d := &Dispatcher{Ledgered: func(string) bool { return true }, Identify: func(string) (string, string) { return "SWE", sweAgent },
			Turn: func(context.Context, Request) (turn.Result, error) {
				if tc.panics {
					panic("boom")
				}
				return turn.Result{Acted: true, Emails: tc.held}, tc.err
			},
			Observe: func(_ context.Context, ev *events.Event) {
				if kinds = append(kinds, ev.Type); ev.Emails != tc.want {
					t.Errorf("%s: a %s says that its turn held %q, want %q", name, ev.Type, ev.Emails, tc.want)
				}
			}}
		if got := d.Dispatch(t.Context(), "swe", []*events.Event{tc.wake}); got.Outcome != queue.OutcomeAck {
			t.Errorf("%s: the delivery is settled %v", name, got.Outcome)
		}
		if !slices.Equal(kinds, tc.kinds) {
			t.Errorf("%s: %q are on the record, want %q", name, kinds, tc.kinds)
		}
	}

	e, p := starting(t, refusingModels(t))
	if res, err := e.runTurn(t.Context(), Request{RunID: "run-1", Handle: "swe", WorkKey: "wk-1", Depth: 3,
		Events: []*events.Event{fire}}); err != nil || res.Emails != hersThread {
		t.Errorf("a turn returns with %q, %v", res.Emails, err)
	}
	for _, ev := range p.published() {
		if ev.Emails != hersThread {
			t.Errorf("a %s says that its turn held %q", ev.Type, ev.Emails)
		}
	}

	e, _ = spendingEngine(t)
	rigRuns(t, e, halfwayPlay)
	parkWoken(t, e, fire)
	pause := janeStops()
	e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
	stopFinished(t, e, "run-1")
	ended := closedAsStopped(t, e.backends.Queue.(*memory.Queue), "run-1")
	if len(ended.stops) != 1 {
		t.Errorf("%d records say that the run's turn was stopped, want one", len(ended.stops))
	}
	for _, ev := range slices.Concat(ended.completions, ended.ends, ended.stops, ended.runStops) {
		if ev.Emails != hersThread {
			t.Errorf("of the run that was stopped, a %s says that its turn held %q", ev.Type, ev.Emails)
		}
	}

	p = &pub{}
	run := sandbox.PendingRun{TurnID: "t-9", AgentHandle: "swe", Role: "SWE", AgentID: sweAgent, Emails: hisThread}
	if err := (&Engine{backends: &Backends{Queue: p}}).guardResume(t.Context(), run, func() error { panic("boom") }); err == nil {
		t.Error("a resume that panicked is no error")
	}
	if breaches := p.published(); len(breaches) != 1 || breaches[0].Emails != hisThread {
		t.Errorf("of the resume that panicked %+v is on the record", breaches)
	}
	if end := runTurnEnd(run, executorkeep.Ending{}); end.Emails != hisThread {
		t.Errorf("off its row a turn ends holding %q, want %q", end.Emails, hisThread)
	}

	p = &pub{}
	if err := (&runSteers{pub: p}).publishJoined(t.Context(), identityOfRun(run), steer.Wake{ID: "w-1", Emails: hersThread},
		"job-1", types.JoinDelivered, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, found := range []bool{true, false} {
		book := browserHolds{records: traceRecords{run: run, found: found}, pub: p}
		if err := book.Published(t.Context(), control.Held{Turn: "t-9", Seat: "swe", Launch: uuid.New()}); err != nil {
			t.Fatal(err)
		}
	}
	of := []string{"a wake that it took on", "a hold of its browser", "a hold with its row gone"}
	wants := []executorkeep.EmailHeld{executorkeep.EmailOfMany, hisThread, executorkeep.EmailOfMany}
	for i, ev := range p.published() {
		if ev.Emails != wants[i] {
			t.Errorf("the record of %s says that its turn held %q, want %q", of[i], ev.Emails, wants[i])
		}
	}
	if got := len(p.published()); got != len(wants) {
		t.Errorf("%d records were written, want %d", got, len(wants))
	}
}
