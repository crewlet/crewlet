package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// bob and mia each wrote an agent an email from outside the company, in a thread of
// their own.
var (
	bob = types.OutsiderOf(uuid.MustParse("7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77"))
	mia = types.OutsiderOf(uuid.MustParse("0c5a7d42-5a0e-4f0b-8f3d-2b9d6b1c4e90"))
)

// withWordsOf is work for the seat whom that the words of outsider came with.
func withWordsOf(whom string, outsider *types.WorkingFor) *types.WorkingFor {
	return types.WithWords(nil, whom, outsider.Login)
}

// emailFrom is the wake of an email that outsider, somebody outside the company, wrote
// to swe: the engine states it, for them, under their address.
func emailFrom(outsider *types.WorkingFor, words string) *events.Event {
	n := types.ExternalNotification{NotificationSource: types.EmailSource, SourceEventType: "received",
		Sender: "Bob", Subject: "An invoice", Body: words, Addressed: true,
		Metadata: map[string]string{notify.ActorField: "bob@example.com"},
		Writer:   notify.FirstPartyWriter(iam.ActorSystem, "", nil, outsider)}
	ev := events.New(n, events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: outsider.Login, notify.PartitionField: outsider.Login}
	return ev
}

// AN OUTSIDER'S WORK JOINS NO RUN BUT THEIR OWN, AND NOBODY ELSE'S JOINS THEIRS, at
// every way into a running run: a message about its work, another run's start it is
// given, new work its seat judges part of it, a call to a meet, by a colleague or by
// another run of the seat, and a later message of that meet. A colleague may carry
// either: it is whom the work is for that decides, never who wrote it. What is nobody's
// work, an outcome of the run's own or the end of its task, joins whomever it works for.
// And work that came with an outsider's words brings them into no run without them, whoever
// it is for; work that came with none joins a run that has them.
//
// Mutations, each red in its own door's case: answer yes in [mayJoinFor] whatever the
// two are, for two outsiders alike or for whosever words; and leave the rule out at any
// one of the doors, or at a meet's for a run that waits for a person.
func TestAnOutsidersWakeJoinsNoOtherRun(t *testing.T) {
	t.Parallel()
	t.Run("the rule", func(t *testing.T) {
		t.Parallel()
		whom := map[string]*types.WorkingFor{"bob": bob, "mia": mia, "a person": forSeat("lead"),
			"a credential": {Kind: types.WorkingForCredential, Login: "token:ci", Apps: []iam.Grant{iam.GrantWorklet}},
			"a stranger":   {Kind: types.WorkingForStranger}, "nobody": {Kind: types.WorkingForNobody},
			"an outsider of no thread": {Kind: types.WorkingForOutsider}, "a person, bob's words": withWordsOf("lead", bob),
			"the agent, bob's words": withWordsOf("swe", bob), "a person, mia's words": withWordsOf("lead", mia),
			"a person, nobody can tell whose": types.WithWords(nil, "lead", types.WordsUntold)}
		outsiders := []string{"bob", "mia", "an outsider of no thread"}
		words := map[string]string{"a person, bob's words": "bob", "the agent, bob's words": "bob", "a person, mia's words": "mia",
			"a person, nobody can tell whose": "untold"}
		for wake, w := range whom {
			for run, r := range whom {
				want := wake == run && w.IsOutsiders() || !slices.Contains(outsiders, wake) && !slices.Contains(outsiders, run) &&
					(words[wake] == "" || words[wake] == words[run])
				if got := mayJoinFor(*w, *r); got != want {
					t.Errorf("work for %s may join a run for %s: %v, want %v", wake, run, got, want)
				}
			}
		}
	})
	t.Run("a message about its work", func(t *testing.T) { t.Parallel(); messagesJoinTheirOwn(t) })
	t.Run("the end of its task", func(t *testing.T) { t.Parallel(); aTasksEndIsToldToAll(t) })
	t.Run("another run's start it is given", func(t *testing.T) { t.Parallel(); startsGoToTheirOwn(t) })
	t.Run("new work its seat judges part of it", func(t *testing.T) { t.Parallel(); newWorkIsGivenToTheirOwn(t) })
	t.Run("a call to a meet", func(t *testing.T) { t.Parallel(); callsJoinTheirOwn(t) })
	t.Run("a call another run of the seat makes", func(t *testing.T) { t.Parallel(); runsMeetTheirOwn(t) })
	t.Run("a call its seat would give it", func(t *testing.T) { t.Parallel(); callsAreGivenToTheirOwn(t) })
	t.Run("a later message of a meet", func(t *testing.T) { t.Parallel(); meetMessagesJoinTheirOwn(t) })
}

// messagesJoinTheirOwn holds the router to the rule, for a message about each part of a
// run's work, and for a lead's to the seat about none of it.
func messagesJoinTheirOwn(t *testing.T) {
	item := &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1"}
	change := gitlet.ChangeConversation("c-1")
	said := events.New(types.ExternalNotification{Addressed: true, Comment: &types.NotificationComment{},
		Writer: notify.FirstPartyWriter(iam.ActorSystem, "", nil, nil)}, events.TraceContext{})
	runs := map[string]sandbox.PendingRun{}
	for name, whom := range map[string]*types.WorkingFor{"bob's": bob, "lead's": nil} {
		runs[name] = sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe", ConversationKey: "chat:C1", WorkItem: item,
			WorkingFor: whom}
	}
	lead := runs["lead's"]
	lead.Requester = "lead"
	runs["lead's"] = lead
	work := map[string]runWork{"run-1": {wrote: []types.WrittenRecord{types.ConversationWritten(change)},
		served: []string{"chat:C7"}, given: []string{"chat:C8"}, made: []string{"c0ffee"}}}
	for writer, tc := range map[string]struct {
		o     wakeOrigin
		joins []string
	}{
		"a colleague writing for bob":                    {wakeOrigin{requester: "ops", workingFor: bob}, []string{"bob's"}},
		"bob himself":                                    {wakeOrigin{sender: types.CanonicalIdentity{Platform: types.EmailSource, ExternalID: "bob@example.com"}, workingFor: bob}, []string{"bob's"}},
		"a colleague writing for mia":                    {wakeOrigin{requester: "ops", workingFor: mia}, nil},
		"a person":                                       {wakeOrigin{requester: "lead"}, []string{"lead's"}},
		"a colleague for the lead":                       {wakeOrigin{requester: "ops", workingFor: forSeat("lead")}, []string{"lead's"}},
		"a colleague for nobody":                         {wakeOrigin{requester: "ops"}, []string{"lead's"}},
		"a credential":                                   {wakeOrigin{login: "token:ci"}, []string{"lead's"}},
		"an account nobody holds":                        {wakeOrigin{sender: types.CanonicalIdentity{Platform: "slack", ExternalID: "U0X"}}, []string{"lead's"}},
		"the engine for the lead":                        {wakeOrigin{engine: true, workingFor: forSeat("lead")}, []string{"lead's"}},
		"the engine for bob":                             {wakeOrigin{engine: true, workingFor: bob}, []string{"bob's"}},
		"the engine's own record":                        {wakeOrigin{engine: true}, []string{"bob's", "lead's"}},
		"the seat's own check":                           {wakeOrigin{requester: "swe", self: true}, []string{"bob's", "lead's"}},
		"a colleague for the lead, with bob's words":     {wakeOrigin{requester: "ops", workingFor: withWordsOf("lead", bob)}, nil},
		"the seat's own act in a run with bob's words":   {wakeOrigin{requester: "swe", self: true, workingFor: withWordsOf("swe", bob)}, nil},
		"the engine for the lead's item with bob's word": {wakeOrigin{engine: true, workingFor: withWordsOf("lead", bob)}, nil},
	} {
		// WHAT THE RUN WORKS ON waits for it where it may not join; what it only wrote in,
		// or its seat gave it, is other work, beside which it starts a turn.
		for about, on := range map[string]struct {
			set   func(*wakeOrigin)
			stays string
		}{
			"its conversation":         {func(o *wakeOrigin) { o.conversation = "chat:C1" }, stayOtherWhom},
			"its item":                 {func(o *wakeOrigin) { o.conversation, o.item = "chat:C2", item }, stayOtherWhom},
			"a commit of its box":      {func(o *wakeOrigin) { o.conversation, o.commit = "chat:C2", "c0ffee" }, stayOtherWhom},
			"one it read a message of": {func(o *wakeOrigin) { o.conversation = "chat:C7" }, stayOtherWhom},
			"one its seat gave it":     {func(o *wakeOrigin) { o.conversation = "chat:C8" }, stayOtherWork},
			"what it wrote":            {func(o *wakeOrigin) { o.conversation = change }, stayOtherWork},
			"the seat, as a lead":      {func(o *wakeOrigin) { o.conversation = "chat:C9" }, stayOtherWork},
		} {
			for name, run := range runs {
				o, stays := tc.o, on.stays
				on.set(&o)
				to, why := routeOf([]sandbox.PendingRun{run}, said, o, false, false, work, aLead)
				switch want := slices.Contains(tc.joins, name); {
				case want && len(to) != 1:
					t.Errorf("%s about %s joins no run (%q), want %s run", writer, about, why, name)
				case !want && (len(to) != 0 || why != stays):
					t.Errorf("%s about %s joins %s run (%q), want none, %q", writer, about, name, why, stays)
				}
			}
		}
	}

	// WHAT BECAME OF THE SEAT'S OWN ACT AT A VENDOR'S joins the run it is about, whosever words the seat's runs
	// have as it is told; what a colleague wrote there at such work does not.
	vendors := events.New(types.ExternalNotification{Addressed: true, Comment: &types.NotificationComment{}},
		events.TraceContext{})
	for name, run := range runs {
		own := wakeOrigin{requester: "swe", self: true, workingFor: withWordsOf("swe", bob), conversation: "chat:C1"}
		if to, why := routeOf([]sandbox.PendingRun{run}, vendors, own, false, false, work, aLead); len(to) != 1 {
			t.Errorf("the seat's own check at a vendor's about %s run joins none (%q), want it", name, why)
		}
		ops := wakeOrigin{requester: "ops", workingFor: withWordsOf("ops", bob), conversation: "chat:C1"}
		if to, why := routeOf([]sandbox.PendingRun{run}, vendors, ops, false, false, work, aLead); len(to) != 0 || why != stayOtherWhom {
			t.Errorf("a colleague's comment at a vendor's with bob's words joins %s run (%q), want none", name, why)
		}
	}

	// OF TWO RUNS ON ONE ITEM, THE ONE IT MAY JOIN, though the other is closer to it.
	theirs, leads := runs["bob's"], runs["lead's"]
	theirs.TurnID, theirs.ConversationKey, leads.ConversationKey = "theirs", "chat:C3", "chat:C4"
	to, why := routeOf([]sandbox.PendingRun{theirs, leads}, said, wakeOrigin{requester: "lead", conversation: "chat:C3",
		item: item}, false, false, nil, noLead)
	if len(to) != 1 || to[0].run.TurnID != "run-1" {
		t.Errorf("a person's comment on an item two runs work joins %+v (%q), want the run that is not bob's", to, why)
	}

	// IT WAITS FOR THE RUN IT MAY NOT JOIN and then runs as a turn of its own: a second
	// one on that work meanwhile would collide with it. Its writer is told so, never that
	// the run takes it in, and the counter names why. A lead's word about no run's work
	// waits for none, and neither does a person's where the run only wrote.
	r, coordinator := besideRigCapped(t, 4)
	chartRigFor(t, r)
	r.startRunOn(t, "theirs", "t-1", func(run *sandbox.PendingRun) {
		run.Requester, run.WorkingFor, run.ConversationKey = "", bob, "chat:C5"
	})
	r.wroteIn(t, "theirs", "chat:C6")
	r.recount(t, "theirs")
	counts := r.routedCounts(t)
	ran := subscribeBeside(t, r)
	comment := r.post(t, "ceo", "chat:C5", "and mind the EU region", 7)
	if got := ran(); len(got) != 0 || r.heldBy(t, "theirs") != 0 {
		t.Fatalf("a person's comment on bob's work ran %v and was filed %d times, want it to wait", got,
			r.heldBy(t, "theirs"))
	}
	if told := toldOf(r, comment); told != asideApartLine {
		t.Errorf("its writer is told %q, want %q", told, asideApartLine)
	}
	if got := counts(); got["left_queued/other_whom"] != 1 || got["waited/other_whom"] != 1 {
		t.Errorf("the counter says %v, want the message left, and waiting, under other_whom", got)
	}
	news := r.post(t, "ceo", "chat:C6", "thanks, and don't pay it", 10)
	if got := slices.Concat(ran()...); !slices.Equal(got, []string{news.ID.String()}) || r.heldBy(t, "theirs") != 0 {
		t.Fatalf("where bob's run only told a person something, their message ran %v, want it at once in a turn of "+
			"its own", got)
	}
	ours := r.postFor(t, "ops", bob, "chat:C5", "the invoice is attached", 8)
	if got := r.idsOn(t, "theirs"); !slices.Equal(got, []string{ours.ID.String()}) {
		t.Fatalf("bob's run holds %v, want the colleague's message for him alone", got)
	}
	parks(t, r, coordinator, "theirs")
	if got := slices.Concat(ran()...); !slices.Contains(got, comment.ID.String()) {
		t.Errorf("once bob's run left, turns ran on %v, want the person's comment", got)
	}
	word := messageIn("boss", "chat:C9", "stop, roll it back", 9, true)
	only := []sandbox.PendingRun{mustRow(t, r.store, "theirs")}
	if about := r.e.relatedRuns(t.Context(), "swe", only, word, nil); len(about) != 0 {
		t.Errorf("a lead's word about no run's work waits for %+v, want none", about)
	}

	// WHAT BECAME OF THE SEAT'S EMAIL TO BOB names nobody who caused it, as a vendor's notice can, and is still his
	// work: the engine says so. Mutation: take any notice that names nobody for nobody's work ([namesNobody]).
	thread, _ := bob.Outsider()
	asked, err := emailwake.Encode(emailwake.Request{Agent: "swe", Email: uuid.New(), Thread: thread, State: email.StateUndelivered,
		Answer: true, At: time.Now().UTC(), Who: email.WhoOutsider, Address: "bob@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	delivery := events.New(asked, events.NewTrace())
	delivery.Source = emailwake.Source
	chart := r.e.Company().Org
	ended := deliveredWith(t, chart, r.e.Registry(), "swe", emailwake.Parser{}, emailwake.Prompt{}, delivery)
	for name, run := range runs {
		if got, want := joins(ended, r.e.originOf("swe", ended), run), name == "bob's"; got != want {
			t.Errorf("what became of an email to bob may join %s run: %v, want %v", name, got, want)
		}
	}
}

// aTasksEndIsToldToAll holds that whoever a run works for, on the task or in its
// conversation, it hears that its task is over: the notice asks for nothing and starts no
// turn.
func aTasksEndIsToldToAll(t *testing.T) {
	const onTask = "work:task:t-1"
	r := newChartRig(t)
	r.startRunOn(t, "theirs", "t-1", func(run *sandbox.PendingRun) { run.Requester, run.WorkingFor = "", bob })
	r.startRunOn(t, "beside", "", func(run *sandbox.PendingRun) {
		run.WorkItem, run.Requester, run.WorkingFor, run.ConversationKey = nil, "", bob, onTask
	})
	r.startRunOn(t, "ours", "t-1")
	notice, tasks := endedItem(endings["cancelled"])
	r.e.wakeTasks = tasks
	if got := notify.ConversationIdentityOf(r.tracked(t, "op", "ceo", notice, 40)); got != onTask {
		t.Fatalf("the task's conversation is %q, want %q", got, onTask)
	}
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
	for _, turn := range []string{"theirs", "beside", "ours"} {
		if got := r.heldBy(t, turn); got != 1 {
			t.Errorf("%s holds %d notices that its task is over, want one", turn, got)
		}
	}
}

// startsGoToTheirOwn holds a run that gives its work away to the rule, both ways, and
// what the run that takes it is told.
func startsGoToTheirOwn(t *testing.T) {
	const apart = "one of the two works for somebody outside the company who wrote an email"
	for name, tc := range map[string]struct {
		giver *types.WorkingFor
		takes string
	}{
		"bob's":        {bob, "theirs"},
		"mia's":        {mia, ""},
		"a person's":   {forSeat("ceo"), "run-1"},
		"its own":      {nil, "run-1"},
		"a stranger's": {&types.WorkingFor{Kind: types.WorkingForStranger}, "run-1"},
	} {
		g := newGaveRig(t, 4)
		g.startRunOn(t, "theirs", "t-1", func(run *sandbox.PendingRun) { run.Requester, run.WorkingFor = "", bob })
		g.recount(t, "theirs")
		start := emailFrom(bob, "please pay it by Friday")
		g.startRunOn(t, "giver", "", func(run *sandbox.PendingRun) {
			run.WorkItem, run.Requester, run.WorkingFor = nil, "", tc.giver
			run.ConversationKey, run.WakeIDs = start.Payload[notify.ConversationField].(string), wakeIDsOf([]*events.Event{start})
		})
		req := Request{Handle: "swe", RunID: "giver", Events: []*events.Event{start}}
		g.e.keepRunStart(t.Context(), req)
		g.dispatcher().recordWorked(t.Context(), "swe", req, turn.Result{Suspended: true})
		g.recount(t, "giver")
		for _, to := range []string{"theirs", "run-1"} {
			err := g.e.takeOverCheck("swe", "giver")(t.Context(), to)
			switch {
			case to == tc.takes && err != nil:
				t.Errorf("%s work is refused by %s: %v", name, to, err)
			case to != tc.takes && (err == nil || !strings.Contains(err.Error(), apart)):
				t.Errorf("%s work given to %s is answered %v, want it told %q", name, to, err, apart)
			case to != tc.takes && tc.takes != "" && !strings.Contains(err.Error(), "that can: "+tc.takes):
				t.Errorf("%s work refused by %s names %v, want it told that %s can", name, to, err, tc.takes)
			}
		}
		if name != "bob's" {
			continue
		}
		g.ends(t, "giver", gaveTo("theirs"))
		held := g.wakesOn(t, "theirs")
		if len(held) != 1 || held[0].Relation != steer.RelationRequester || held[0].Account != "bob@example.com" ||
			held[0].WritesFor.Kind != types.ActsAsOutsider || held[0].RunsFor.Kind != types.ActsAsOutsider {
			t.Errorf("bob's run was handed %+v, want his email, as from whom it works for", held)
		}
	}
}

// newWorkIsGivenToTheirOwn holds what a seat that decides its own intake may give a run
// to the rule: the runs offered it for a message are those the message may join.
func newWorkIsGivenToTheirOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		posts func(*testing.T, *routerRig) *events.Event
		to    string
	}{
		"a colleague's for bob": {func(t *testing.T, r *routerRig) *events.Event {
			return r.postFor(t, "ops", bob, "chat:C6", "the invoice is attached", 7)
		}, "theirs"},
		"a person's": {func(t *testing.T, r *routerRig) *events.Event {
			return r.post(t, "ceo", "chat:C6", "and the logo", 7)
		}, "run-1"},
	} {
		// ONE NAME IS OFFERED, so `run_1` is whichever run may take it.
		r, _, _ := intakeRig(t, llmtest.Run{Responses: []llmtest.Response{{Calls: []llmtest.Call{{
			Name: prompts.IntakeTool, Args: `{"decision":"run_1","reason":"the same work"}`}}}}})
		r.startRunOn(t, "theirs", "t-1", func(run *sandbox.PendingRun) { run.Requester, run.WorkingFor = "", bob })
		r.recount(t, "theirs")
		ev := tc.posts(t, r)
		offered := answersOffered(r)
		if len(offered) != 1 || !slices.Contains(offered[0], "run_1") || slices.Contains(offered[0], "run_2") {
			t.Errorf("%s message is offered to %v, want one run alone", name, offered)
			continue
		}
		if got := r.idsOn(t, tc.to); !slices.Equal(got, []string{ev.ID.String()}) {
			t.Errorf("%s message is held by %v on %s, want it there", name, got, tc.to)
		}
	}
}

// callsJoinTheirOwn holds a colleague's call to the rule, in the seat's run on the
// caller's work, at work or waiting for a person, where a run that may not join keeps the
// seat busy on it: a second run of the seat there would collide with the first.
func callsJoinTheirOwn(t *testing.T) {
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	for i, tc := range []struct {
		name        string
		caller, run *types.WorkingFor
		joins       bool
	}{
		{"for bob, a run for bob", bob, bob, true},
		{"for bob, a run for mia", bob, mia, false},
		{"for bob, a person's run", bob, forSeat("boss"), false},
		{"for a person, bob's run", forSeat("boss"), bob, false},
		{"for the caller itself, bob's run", nil, bob, false},
		{"for a person, a run with bob's words", forSeat("boss"), withWordsOf("boss", bob), false},
		{"with bob's words, a run with none", withWordsOf("boss", bob), forSeat("boss"), false},
		{"with bob's words, a run with them", withWordsOf("boss", bob), withWordsOf("swe", bob), true},
	} {
		for _, waits := range []bool{false, true} {
			n := fmt.Sprintf("%d-%v", i, waits)
			for seat, by := range map[string]*types.WorkingFor{"lead": tc.caller, "swe": tc.run} {
				run := sandbox.PendingRun{TurnID: seat + "-" + n, AgentHandle: seat, Role: seat, Harness: "claude-code",
					ConversationKey: "chatlet:p" + n, WorkingFor: by, CreatedAt: time.Now().UTC()}
				if _, err := r.rt.pending.BeginLaunch(t.Context(), run, sandbox.Fence{}); err != nil {
					t.Fatalf("%s: BeginLaunch %s: %v", tc.name, run.TurnID, err)
				}
			}
			if waits {
				r.waitsForPerson(t, "swe-"+n)
			}
			got, err := r.e.callMeet(t.Context(), meetCalling{Turn: "lead-" + n, Summary: "the release plan",
				Message: "Can we ship on Friday?", AsksAnswer: true, Seats: []meetInvite{{Seat: "swe", Needed: true}}})
			if err != nil || len(got.Seats) != 1 {
				t.Fatalf("%s, waiting for a person %v: the call answers %+v, %v", tc.name, waits, got, err)
			}
			answer := got.Seats[0]
			switch {
			case tc.joins && (got.Meet == nil || answer.State != meet.StateJoined || answer.TurnID != "swe-"+n):
				t.Errorf("%s, waiting for a person %v: swe answers %+v, want joined in its run", tc.name, waits, answer)
			case !tc.joins && answer != declined("swe", meet.ReasonBusyOnWork):
				t.Errorf("%s, waiting for a person %v: swe answers %+v, want declined, busy on the work", tc.name, waits, answer)
			}
		}
	}

	// A RUN THAT ONLY WROTE THERE keeps the seat from nobody's call: one line of news is
	// no work a second run could collide with.
	r = newMeetRig(t)
	waitHeld(t, r.e, "swe")
	for seat, run := range map[string]sandbox.PendingRun{
		"lead": {ConversationKey: "chatlet:news", WorkingFor: forSeat("boss")},
		"swe":  {ConversationKey: "chatlet:else", WorkingFor: bob}} {
		run.TurnID, run.AgentHandle, run.Role, run.Harness, run.CreatedAt = seat+"-n", seat, seat, "claude-code", time.Now().UTC()
		if _, err := r.rt.pending.BeginLaunch(t.Context(), run, sandbox.Fence{}); err != nil {
			t.Fatalf("BeginLaunch %s: %v", run.TurnID, err)
		}
	}
	wroteOn(t, r.rt.pending, "swe-n", "chatlet:news")
	got, err := r.e.callMeet(t.Context(), meetCalling{Turn: "lead-n", Summary: "the release plan",
		Message: "Can we ship on Friday?", AsksAnswer: true, Seats: []meetInvite{{Seat: "swe", Needed: true}}})
	if err != nil || len(got.Seats) != 1 || got.Seats[0].State != meet.StateCalled {
		t.Errorf("called where bob's run only wrote: swe answers %+v, %v, want a run of its own starting", got.Seats, err)
	}
}

// runsMeetTheirOwn holds a call that names a run of the caller's own seat to the rule.
func runsMeetTheirOwn(t *testing.T) {
	r := newMeetRig(t)
	for turnID, whom := range map[string]*types.WorkingFor{"bobs": bob, "bobs-too": bob, "mias": mia,
		"ours": forSeat("boss"), "ours-with-words": withWordsOf("boss", bob), "waits-with-words": withWordsOf("boss", bob)} {
		if _, err := r.rt.pending.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: turnID, AgentHandle: "lead",
			Role: "Lead", Harness: "claude-code", ConversationKey: "chatlet:" + turnID, WorkingFor: whom,
			CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
			t.Fatalf("BeginLaunch %s: %v", turnID, err)
		}
	}
	r.waitsForPerson(t, "waits-with-words")
	for _, tc := range []struct {
		caller, run string
		joins       bool
	}{{"bobs", "bobs-too", true}, {"bobs", "mias", false}, {"bobs", "ours", false}, {"ours", "bobs", false},
		{"ours", "ours-with-words", false}, {"ours-with-words", "ours", false}, {"ours", "waits-with-words", false}} {
		got, err := r.e.callMeet(t.Context(), meetCalling{Turn: tc.caller, Summary: "the branch",
			Message: "Which of us pushes?", Seats: []meetInvite{{Seat: "lead", Run: tc.run}}})
		var refused *meetRunRefused
		switch {
		case tc.joins && (err != nil || got.Meet == nil || got.Seats[0].State != meet.StateJoined):
			t.Errorf("%s calls %s: %+v, %v, want joined", tc.caller, tc.run, got.Seats, err)
		case !tc.joins && (!errors.As(err, &refused) || !strings.Contains(refused.said, apartLine)):
			t.Errorf("%s calls %s: %+v, %v, want it refused, told why", tc.caller, tc.run, got.Seats, err)
		}
	}
}

// callsAreGivenToTheirOwn holds a called seat that decides its own intake to the rule:
// the runs it is offered to join a call in are those the call may join.
func callsAreGivenToTheirOwn(t *testing.T) {
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun("run_1")}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "ours", "boss")
	for turnID, whom := range map[string]*types.WorkingFor{"theirs": bob, "with-words": withWordsOf("boss", bob)} {
		if _, err := r.rt.pending.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: turnID, AgentHandle: "swe",
			Role: "swe", Harness: "claude-code", ConversationKey: types.EmailConversation(uuid.New()), WorkingFor: whom,
			TaskDescription: "an email", CreatedAt: time.Now().UTC().Add(time.Second)}, sandbox.Fence{}); err != nil {
			t.Fatalf("BeginLaunch %s: %v", turnID, err)
		}
	}
	got := r.answers(t, nil, "swe")["swe"]
	asked := intakesAsked(model)
	if len(asked) != 1 {
		t.Fatalf("the seat was asked %d times, want once", len(asked))
	}
	if offered := answersNamed(asked[0].Messages[0].Content); !slices.Contains(offered, "run_1") ||
		slices.Contains(offered, "run_2") {
		t.Errorf("the seat may join in %v, want its person's run alone", offered)
	}
	if got.State != meet.StateJoined || got.TurnID != "ours" {
		t.Errorf("swe answers %+v, want joined in its person's run", got)
	}
	if put := asked[0].Messages[len(asked[0].Messages)-1].Content; !strings.Contains(put, "for "+types.OutsiderSaid) ||
		strings.Contains(put, bob.Login) {
		t.Errorf("the seat is not told that its other run works for an outsider:\n%s", put)
	}
}

// meetMessagesJoinTheirOwn holds a later message of a meet to the rule, where it finds a
// run of the seat on the meet's work that no call joined, at work or waiting for a person.
func meetMessagesJoinTheirOwn(t *testing.T) {
	onWork := sandbox.PendingRun{TurnID: "talk", AgentHandle: "swe", Status: sandbox.StatusRunning,
		ConversationKey: "chatlet:c1"}
	for name, tc := range map[string]struct {
		meet, run *types.WorkingFor
		want      meetVerdict
	}{
		"a meet for bob, a run for bob":     {bob, bob, meetVerdict{act: meetNote, joins: true}},
		"a meet for bob, a run for mia":     {bob, mia, meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}},
		"a meet for bob, a person's run":    {bob, forSeat("boss"), meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}},
		"a meet for a person, bob's run":    {forSeat("boss"), bob, meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}},
		"a meet for nobody, bob's run":      {nil, bob, meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}},
		"a meet for nobody, a person's run": {nil, forSeat("boss"), meetVerdict{act: meetNote, joins: true}},
		"a meet for a person, a run with bob's words": {forSeat("boss"), withWordsOf("boss", bob),
			meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}},
		"a meet with bob's words, a run with none": {withWordsOf("boss", bob), forSeat("boss"),
			meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}},
		"a meet with bob's words, a run with them": {withWordsOf("boss", bob), withWordsOf("swe", bob),
			meetVerdict{act: meetNote, joins: true}},
	} {
		m := meet.Meet{ID: uuid.New(), Conversation: "chatlet:c1", Budget: meet.MessageBudget, WorkingFor: tc.meet,
			Participants: []meet.Participant{{Seat: "lead", State: meet.StateJoined}, {Seat: "swe", State: meet.StateJoined}}}
		for _, waits := range []bool{false, true} {
			run, want := onWork, tc.want
			run.WorkingFor = tc.run
			if waits {
				run.Status, run.Question = sandbox.StatusAwaiting, besideAsked
				if want.act == meetNote {
					want.act = meetBeside
				}
			}
			s := meetSeat{handle: "swe", key: "swe", conversation: m.Conversation, runs: []sandbox.PendingRun{run},
				c:          inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true},
				takes:      func(run sandbox.PendingRun) bool { return run.Status == sandbox.StatusRunning },
				mayCarryOn: func(sandbox.PendingRun) meet.Reason { return "" }}
			got := decideMeet(m, s, "lead", func() meetVerdict { return meetVerdict{act: meetStart} })
			if got.act != want.act || got.joins != want.joins || got.why != want.why {
				t.Errorf("%s, waiting for a person %v: decided %+v, want %+v", name, waits, got, want)
			}
		}
	}
}

// A WAIT IN A MEET IS ENDED ONLY BY MAIL THE RUN IS HANDED: a person's message in the
// conversation of an outsider's run waits for that run, one where it only wrote starts a
// turn of its own, and the meet the run waits in goes on either way. So does the outsider's
// next email, which says nothing of what happened and is a turn after this one. A message
// for the same outsider carries the run on.
//
// Mutations, each red: end the wait for whatever is written there; or for whatever the run
// may share, and the email starts it again with nothing to read.
func TestAWaitInAMeetIsNotEndedByMailTheRunMayNotJoin(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		posts func(*testing.T, *routerRig, string) *events.Event
		waits map[string]bool
		ends  bool
	}{
		"a person's": {func(t *testing.T, r *routerRig, in string) *events.Event {
			return r.post(t, "ceo", in, "and mind the EU region", 7)
		}, map[string]bool{"its conversation": true}, false},
		"a colleague's for bob": {func(t *testing.T, r *routerRig, in string) *events.Event {
			return r.postFor(t, "ops", bob, in, "the invoice is attached", 7)
		}, map[string]bool{"its conversation": true, "what it wrote": true}, true},
		"bob's own next": {func(t *testing.T, _ *routerRig, _ string) *events.Event {
			return emailFrom(bob, "and?")
		}, map[string]bool{"its conversation": true, "what it wrote": true}, false},
	} {
		for about, conversation := range map[string]string{"its conversation": bob.Login, "what it wrote": "chat:C6"} {
			r, _ := besideRigCapped(t, 4)
			chartRigFor(t, r)
			r.startRunOn(t, "theirs", "t-1", func(run *sandbox.PendingRun) {
				run.Requester, run.WorkingFor, run.ConversationKey = "", bob, bob.Login
			})
			r.wroteIn(t, "theirs", "chat:C6")
			r.putIn(t, "theirs", runWaitsInMeet, "")
			r.recount(t, "theirs")
			ev := tc.posts(t, r, conversation)
			at, err := r.e.beside(t.Context(), "swe", []*events.Event{ev})
			if err != nil || (at.Key != "") != tc.waits[about] {
				t.Errorf("%s message about %s waits on %+v, %v, want it to wait for the run: %v", name, about, at, err,
					tc.waits[about])
			}
			if over := mustRow(t, r.store, "theirs").MeetWait.Over(); over != tc.ends {
				t.Errorf("%s message about %s ended the wait in the meet: %v, want %v", name, about, over, tc.ends)
			}
		}
	}
}
