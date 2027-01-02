package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/chatlet"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// THE RULE: EVERY WAKE ABOUT A RUN'S WORK IS FOR IT, WHOEVER WROTE IT (ADR-3065):
// in its conversation or one its seat gave it, about its work item or about a record it
// wrote, by exact identity, from its requester, a colleague, a credential, an outside account
// or the seat's own outcome, to a run somebody woke or nobody did. Nothing the
// ledger worked, no type whose claim is never read, no channel of its own and
// no schedule's next fire; an empty item never matches an empty item.
//
// Mutation: ask who wrote it, or match a nil item to a nil item, and a case goes
// red.
func TestEveryWakeAboutARunsWorkJoinsItWhoeverWroteIt(t *testing.T) {
	t.Parallel()
	item := &types.WorkItem{Backend: types.WorkBackend("worklet"), ID: "task-1"}
	change := gitlet.ChangeConversation("c-1")
	woken := sandbox.PendingRun{TurnID: "run-1", Requester: "lead", ConversationKey: "chat:C1", WorkItem: item}
	unwoken := woken
	unwoken.Requester = ""
	worked := map[string]runWork{"run-1": {wrote: []types.WrittenRecord{types.ConversationWritten(change)},
		served: []string{"chat:C7"}, given: []string{"chat:C8"}}}
	wake := events.New(types.ExternalNotification{Comment: &types.NotificationComment{}}, events.TraceContext{})
	for writer, o := range map[string]wakeOrigin{
		"the requester":        {requester: "lead"},
		"a colleague":          {requester: "ceo"},
		"a seat for another":   {requester: "ops", workingFor: forSeat("ceo")},
		"a seat, another pin":  {requester: "ops", workingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lead", Grants: &[]iam.Grant{}}},
		"a credential":         {login: "ops-token"},
		"an outside account":   {sender: types.CanonicalIdentity{ExternalID: "U0STRANGER", Platform: "slack"}},
		"the seat's own check": {requester: "swe", self: true},
		"the engine's record":  {engine: true},
	} {
		for about, tc := range map[string]struct {
			conversation string
			item         *types.WorkItem
			rule         routeRule
		}{
			"its conversation":              {"chat:C1", nil, ruleConversation},
			"one it read a message of":      {"chat:C7", nil, ruleRead},
			"one its seat gave it":          {"chat:C8", nil, ruleIntakeSameWork},
			"its item":                      {"chat:C2", &types.WorkItem{Backend: item.Backend, ID: item.ID}, ruleWorkItem},
			"a record it wrote":             {change, nil, ruleWrote},
			"its conversation and its item": {"chat:C1", item, ruleConversation},
			"another item":                  {"chat:C2", &types.WorkItem{Backend: item.Backend, ID: "task-2"}, ruleNone},
			"another change":                {gitlet.ChangeConversation("c-2"), nil, ruleNone},
		} {
			for _, run := range []sandbox.PendingRun{woken, unwoken} {
				o := o
				o.conversation, o.item = tc.conversation, tc.item
				to, why := routeOf([]sandbox.PendingRun{run}, wake, o, false, false, worked, noLead)
				switch {
				case tc.rule == ruleNone && (len(to) != 0 || why != stayOtherWork):
					t.Errorf("%s about %s is for %+v (%q), want none, %q", writer, about, to, why, stayOtherWork)
				case tc.rule != ruleNone && (len(to) != 1 || to[0].rule != tc.rule || why != ""):
					t.Errorf("%s about %s (requester %q) is for %+v (%q), want the run by %q", writer, about,
						run.Requester, to, why, tc.rule)
				}
			}
		}
	}

	here := wakeOrigin{requester: "lead", conversation: "chat:C1"}
	bare := sandbox.PendingRun{TurnID: "run-1", ConversationKey: "chat:C1"}
	for _, tc := range []struct {
		name   string
		run    sandbox.PendingRun
		ev     *events.Event
		o      wakeOrigin
		worked bool
		why    string
	}{
		{"a type the ledger does not key", woken, &events.Event{Type: "agent_phase_started"}, here, false, stayKind},
		{"a delegated review", woken, &events.Event{Type: types.DelegatedReviewType}, here, false, stayKind},
		{"a meet's start", woken, &events.Event{Type: types.MeetStartType}, here, false, stayKind},
		{"a schedule's fire", sandbox.PendingRun{TurnID: "run-1", ConversationKey: "schedule/nightly"},
			&events.Event{Type: types.TaskAssigned{}.EventType()}, wakeOrigin{conversation: "schedule/nightly"},
			false, stayScheduled},
		{"a wake the ledger worked", woken, wake, here, true, stayWorked},
		{"an event that is no comment", woken, events.New(types.ExternalNotification{Body: "closed"},
			events.TraceContext{}), here, false, stayUnsaid},
		{"an assignment", woken, events.New(types.TaskAssigned{TaskID: "t-1"}, events.TraceContext{}), here, false,
			stayUnsaid},
		{"no item on either side", bare, wake, wakeOrigin{conversation: "chat:C2"}, false, stayOtherWork},
		{"an empty item on either side", sandbox.PendingRun{TurnID: "run-1", WorkItem: &types.WorkItem{}}, wake,
			wakeOrigin{conversation: "chat:C2", item: &types.WorkItem{}}, false, stayOtherWork},
		{"no conversation on either side", sandbox.PendingRun{TurnID: "run-1"}, wake, wakeOrigin{}, false, stayOtherWork},
	} {
		if to, why := routeOf([]sandbox.PendingRun{tc.run}, tc.ev, tc.o, tc.worked, false, nil, noLead); len(to) != 0 ||
			why != tc.why {
			t.Errorf("%s is for %+v (%q), want none, %q", tc.name, to, why, tc.why)
		}
	}
}

// WHAT TIES A MESSAGE TO A RUN COMES BEFORE WHICH RUN ITS SEAT GAVE IT TO: the run that
// has since read or written in the conversation is the one it is for, alone.
//
// Mutation: rank a gift beside what a run read or wrote in, and the run it was given to,
// the older, is handed it.
func TestWhatTiesAMessageToARunComesBeforeAGift(t *testing.T) {
	t.Parallel()
	change := gitlet.ChangeConversation("c-1")
	runs := []sandbox.PendingRun{{TurnID: "run-1", ConversationKey: "chat:C1"}, {TurnID: "run-2",
		ConversationKey: "chat:C2"}}
	wake := events.New(types.ExternalNotification{Comment: &types.NotificationComment{}}, events.TraceContext{})
	for name, tied := range map[string]runWork{
		"read there":  {served: []string{change}},
		"wrote there": {wrote: []types.WrittenRecord{types.ConversationWritten(change)}},
	} {
		to, why := routeOf(runs, wake, wakeOrigin{requester: "ceo", conversation: change}, false, false,
			map[string]runWork{"run-1": {given: []string{change}}, "run-2": tied}, noLead)
		if len(to) != 1 || to[0].run.TurnID != "run-2" {
			t.Errorf("where run-2 %s, a message is for %+v (%q), want run-2 alone", name, to, why)
		}
	}
}

// noLead is a chart by which nobody leads the seat, and aLead one by which every
// writer does.
func noLead(sandbox.PendingRun) bool { return false }
func aLead(sandbox.PendingRun) bool  { return true }

// A LEAD'S MESSAGE TO THE SEAT JOINS WHEREVER IT WAS WRITTEN, THE RUN IT CAN ONLY
// MEAN: the one whose chat room it is in, else the only one there is. With
// several and none, or several, in its room, it is for none and runs as a turn
// of its own, never the first run listed. Only a message put to the seat, and
// only a lead's; and one about a run's work is that run's by the first rule,
// whichever room it is in.
//
// Mutation: take the first run listed, read a room off a prefix of its name, or
// join a remark or an assignment, and a case goes red.
func TestALeadsMessageJoinsTheRunItWasMeantForOrNone(t *testing.T) {
	t.Parallel()
	inRoom := func(turn, conversation string) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: turn, ConversationKey: conversation}
	}
	one, two, three := inRoom("run-1", "slack:C1:171"), inRoom("run-2", "slack:C2:172"), inRoom("run-3", "slack:C1:173")
	ended := inRoom("run-4", "slack:C4:174")
	ended.Ending = &sandbox.RecordedEnding{}
	said := func(addressed bool) *events.Event {
		return events.New(types.ExternalNotification{NotificationSource: "slack", SourceEventType: "message",
			Sender: "boss", Body: "stop, roll it back", Addressed: addressed,
			Comment: &types.NotificationComment{}}, events.TraceContext{})
	}
	assigned := events.New(types.TaskAssigned{TaskID: "t-9", Description: "the next task"}, events.TraceContext{})
	for _, tc := range []struct {
		name string
		runs []sandbox.PendingRun
		ev   *events.Event
		o    wakeOrigin
		lead func(sandbox.PendingRun) bool
		want string
		rule routeRule
	}{
		{"the only run, from elsewhere", []sandbox.PendingRun{one}, said(true),
			wakeOrigin{conversation: "slack:C9:1", room: "slack:C9"}, aLead, "run-1", ruleLead},
		{"the only run, from no room", []sandbox.PendingRun{one}, said(true),
			wakeOrigin{conversation: "gitlet:c-9"}, aLead, "run-1", ruleLead},
		{"several, one in its room", []sandbox.PendingRun{one, two}, said(true),
			wakeOrigin{conversation: "slack:C2:9", room: "slack:C2"}, aLead, "run-2", ruleLead},
		{"several, none in its room", []sandbox.PendingRun{one, two}, said(true),
			wakeOrigin{conversation: "slack:C9:1", room: "slack:C9"}, aLead, "", ruleNone},
		{"several, two in its room", []sandbox.PendingRun{one, two, three}, said(true),
			wakeOrigin{conversation: "slack:C1:9", room: "slack:C1"}, aLead, "", ruleNone},
		{"several, a room whose name one's begins with", []sandbox.PendingRun{one, two}, said(true),
			wakeOrigin{conversation: "slack:C:9", room: "slack:C"}, aLead, "", ruleNone},
		{"one at work, and one whose end is decided", []sandbox.PendingRun{ended, one}, said(true),
			wakeOrigin{conversation: "slack:C9:1", room: "slack:C9"}, aLead, "run-1", ruleLead},
		{"one at work, in the room of one whose end is decided", []sandbox.PendingRun{ended, one}, said(true),
			wakeOrigin{conversation: "slack:C4:9", room: "slack:C4"}, aLead, "run-4", ruleLead},
		{"only one whose end is decided", []sandbox.PendingRun{ended}, said(true),
			wakeOrigin{conversation: "slack:C9:1", room: "slack:C9"}, aLead, "run-4", ruleLead},
		{"about one run's work, in another's room", []sandbox.PendingRun{one, two}, said(true),
			wakeOrigin{conversation: "slack:C1:171", room: "slack:C2"}, aLead, "run-1", ruleConversation},
		{"a remark to the room", []sandbox.PendingRun{one}, said(false),
			wakeOrigin{conversation: "slack:C9:1", room: "slack:C9"}, aLead, "", ruleNone},
		{"other work assigned", []sandbox.PendingRun{one}, assigned, wakeOrigin{conversation: "worklet:t-9"}, aLead,
			"", ruleNone},
		{"a colleague's message from elsewhere", []sandbox.PendingRun{one}, said(true),
			wakeOrigin{conversation: "slack:C9:1", room: "slack:C9"}, noLead, "", ruleNone},
	} {
		stays := stayOtherWork
		if tc.ev == assigned {
			stays = stayUnsaid
		}
		to, why := routeOf(tc.runs, tc.ev, tc.o, false, false, nil, tc.lead)
		switch {
		case tc.want == "" && (len(to) != 0 || why != stays):
			t.Errorf("%s: for %+v (%q), want none, %q", tc.name, to, why, stays)
		case tc.want != "" && (len(to) != 1 || to[0].run.TurnID != tc.want || to[0].rule != tc.rule):
			t.Errorf("%s: for %+v (%q), want %s by %q", tc.name, to, why, tc.want, tc.rule)
		}
	}
}

// A ROUTER'S OUTCOMES AND RULES ARE CLOSED SETS, the counter's attributes.
func TestTheRoutersOutcomesAndRulesAreClosed(t *testing.T) {
	t.Parallel()
	for _, o := range routeOutcomes {
		if !o.Valid() {
			t.Errorf("outcome %q is not valid", o)
		}
	}
	for _, r := range routeRules {
		if !r.Valid() {
			t.Errorf("rule %q is not valid", r)
		}
	}
	if routeOutcome("routed").Valid() || routeRule("anything").Valid() {
		t.Error("a value outside the set is valid")
	}
	if !types.DispositionJoined.Valid() {
		t.Error("the joined disposition is not valid")
	}
}

// A WAKE IS CLAIMED BY EXACTLY THE KEYS ITS DELIVERY IS DROPPED BY. Its own, and
// a chat message's in a thread, answered or only shown: a claim missing one leaves the delivery to run
// again after the run read it. The drop's read asks one more, whether an ended
// run gave the message back, which drops nothing.
//
// Mutation: drop the chat key from the router's wake, derive it apart from
// dropWorked's, or drop a delivery by the give-back's mark, and this goes red.
func TestAWakeIsClaimedByTheKeysItsDeliveryIsDroppedBy(t *testing.T) {
	t.Parallel()
	inThread := events.New(types.ExternalNotification{NotificationSource: "slack",
		SourceEventType: "message", Sender: "lead", Body: "use staging",
		Metadata: map[string]string{notify.TransportField: "slack", "channel": "C9",
			"thread_ts": "root-post", "ts": "post-2"}}, events.TraceContext{})
	plain := events.New(types.TaskAssigned{TaskID: "t-1", Description: "and the old flag"}, events.TraceContext{})
	for name, ev := range map[string]*events.Event{"chat in a thread": inThread, "an assignment": plain} {
		asked := &askedLedger{MemoryCompletions: ledgerstore.NewMemoryCompletions()}
		d := &Dispatcher{Completions: asked, Ledgered: inbox.Ledgered}
		d.dropWorked(t.Context(), "swe", []*events.Event{ev})
		var drops []string
		for _, key := range asked.first() {
			one := ledgerstore.NewMemoryCompletions()
			if err := one.Record(t.Context(), "swe", key, "run-0", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			d := &Dispatcher{Completions: one, Ledgered: inbox.Ledgered}
			if kept, _ := d.dropWorked(t.Context(), "swe", []*events.Event{ev}); len(kept) == 0 {
				drops = append(drops, key)
			} else if key != givenBackKey(ev.ID.String(), "") {
				t.Errorf("%s: the drop reads %s, which drops nothing and is not the give-back's mark", name, key)
			}
		}
		if got := deliveryKeys(ev); !slices.Equal(got, drops) {
			t.Errorf("%s: the router claims %v, the delivery is dropped by %v", name, got, drops)
		}
	}
	if len(deliveryKeys(inThread)) != 3 {
		t.Error("a chat message in a thread that asks nothing is claimed without its message's keys")
	}
}

// askedLedger records the keys each Worked read asked.
type askedLedger struct {
	*ledgerstore.MemoryCompletions
	mu    sync.Mutex
	asked [][]string
}

func (a *askedLedger) Worked(ctx context.Context, handle string, keys []string) map[string]bool {
	a.mu.Lock()
	a.asked = append(a.asked, slices.Clone(keys))
	a.mu.Unlock()
	return a.MemoryCompletions.Worked(ctx, handle, keys)
}

func (a *askedLedger) first() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.asked) == 0 {
		return nil
	}
	return a.asked[0]
}

// routerRig is an engine holding a company of the swe seat and its lead, a
// running run of swe's that lead asked for in chat:C1, and swe's inbox on an
// in-memory broker with no consumer: the held inbox a router reads.
type routerRig struct {
	e              *Engine
	q              parkQueue
	store          *sandbox.CoordStore
	runs           *runSteers
	ledger         *ledgerstore.MemoryCompletions
	seen           *ledgerstore.SeenThrough
	job            string
	subject, group string
	handed         chan tookWakes
	model          *llmtest.Script
}

func newRouterRig(t *testing.T) *routerRig {
	t.Helper()
	return newRouterRigFor(t, "lead", "chat:C1")
}

// routerClock is the incarnation the rig's clock is named by.
const routerClock = "node-a:boot-1"

// newRouterRigFor is [newRouterRig] whose run requester asked for in
// conversation.
func newRouterRigFor(t *testing.T, requester, conversation string) *routerRig {
	t.Helper()
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	return newRouterRigOn(t, q, requester, conversation)
}

// newRouterRigOn is [newRouterRigFor] over q, which has started.
func newRouterRigOn(t *testing.T, q parkQueue, requester, conversation string) *routerRig {
	t.Helper()
	ctx := t.Context()
	fleet := coordmem.NewFleet()
	store := sandbox.NewCoordStore(fleet, unmeasuredFleet).OnIncarnation(routerClock)
	runs, _ := steersOver(t, steerRing, store)
	ledger := ledgerstore.NewMemoryCompletions()
	handed := make(chan tookWakes, 8)
	runs.claimingIn(ledger).telling(func(_ context.Context, _ string, took tookWakes) { handed <- took })
	seen := ledgerstore.NewMemorySeenThrough()
	runs.seeingThrough(seen)
	e := &Engine{backends: &Backends{Queue: q, Fleet: fleet}, runSteers: runs}
	chart := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE"}, {Name: "Lead", Kind: org.KindHuman}}}
	e.epoch.current.Store(&Company{Org: chart})
	e.notify.registry = notify.NewRegistry(chart)
	// READ, AND NEITHER STANDS: until a node has read both, a seat's mail is held.
	e.pauses.known, e.hold.known = true, true
	subject, group, err := seatHold{engine: e}.inboxOf("swe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.EnsureSubscription(ctx, subject, group); err != nil {
		t.Fatal(err)
	}
	opened, err := store.BeginLaunch(ctx, sandbox.PendingRun{
		TurnID: "run-1", AgentID: sweAgent, AgentHandle: "swe", Role: "SWE", Harness: "claude-code",
		TraceID: "tr-1", CreatedAt: time.Now().UTC(), Requester: requester, ConversationKey: conversation,
		Steer: sandbox.RunSteer{Seat: runs.anchor("run-1", sweAgent, "swe")},
	}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if ok, err := store.MarkSuspended(ctx, "run-1",
		sandbox.Suspension{Launch: sandboxtest.JobOf(t, store, "run-1"),
			State: json.RawMessage(`{"version":4}`), Iteration: 1}); err != nil || !ok {
		t.Fatalf("MarkSuspended = %v, %v", ok, err)
	}
	return &routerRig{e: e, q: q, store: store, runs: runs, ledger: ledger, seen: seen, job: opened.LaunchID,
		subject: subject, group: group, handed: handed}
}

// newChartRig is [newRouterRig] whose chart adds boss, a person who manages swe,
// and ceo, a person who does not, and whose every seat's model is r.model, which
// plays no run: a case holds that it was never asked.
func newChartRig(t *testing.T) *routerRig {
	t.Helper()
	return chartRigFor(t, newRouterRig(t))
}

// chartRigFor is [newChartRig] over r, whose model plays runs in order, over
// this process's tool host.
func chartRigFor(t *testing.T, r *routerRig, runs ...llmtest.Run) *routerRig {
	t.Helper()
	host, err := toolsession.NewHost()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	r.model = &llmtest.Script{Runs: runs}
	models, err := phase.NewRegistry([]phase.Entry{{Key: "cheap", Provider: r.model}})
	if err != nil {
		t.Fatal(err)
	}
	chart := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE"},
		{Name: "Lead", Kind: org.KindHuman}, {Name: "Boss", Kind: org.KindHuman, Manages: []string{"swe"}},
		{Name: "CEO", Kind: org.KindHuman}}}
	r.e.epoch.current.Store(&Company{Org: chart, Models: models})
	r.e.notify.registry = notify.NewRegistry(chart)
	r.e.sessions = host
	return r
}

// post publishes to swe's inbox a Chatlet message seat wrote as a person in
// conversation, addressed to swe, from the record at position seq on the chat
// log, and answers it.
func (r *routerRig) post(t *testing.T, seat, conversation, words string, seq uint64) *events.Event {
	t.Helper()
	return r.publish(t, seat, conversation, words, seq, true)
}

// publish is [routerRig.post], addressed to swe or not.
func (r *routerRig) publish(t *testing.T, seat, conversation, words string, seq uint64,
	addressed bool) *events.Event {
	t.Helper()
	ev := messageIn(seat, conversation, words, seq, addressed)
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

// messageIn is the message [routerRig.publish] publishes.
func messageIn(seat, conversation, words string, seq uint64, addressed bool) *events.Event {
	ev := events.New(types.ExternalNotification{NotificationSource: "chatlet", SourceEventType: "post",
		Sender: seat, Body: words, Addressed: addressed, Comment: &types.NotificationComment{},
		Writer: &types.NotificationWriter{Kind: iam.ActorHuman, Seat: seat}}, events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: conversation, notify.PartitionField: conversation,
		notify.TriggerField: statelog.Position{Stream: "chat", Generation: 1, Seq: seq}.String()}
	return ev
}

// filed is the id of every wake the run's record holds, in its order.
func (r *routerRig) filed(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, n := range wakeItems(mustRow(t, r.store, "run-1").Steer.Notes) {
		for _, w := range n.Wake.Wakes {
			out = append(out, w.ID)
		}
	}
	return out
}

// A REQUESTER'S FOLLOW-UP JOINS THE RUNNING RUN ONCE, AND ITS DELIVERY IS SKIPPED
// AS JOINED, NAMING THE TURN. Read off the held inbox, filed once however often
// it is read again (a nudge, a backstop, a new router after a restart), read by
// a hook, claimed: its delivery is then dropped `joined` naming the run's turn,
// and a person's queued line for it is taken down. A message about other work
// stays, and so does a filed wake the run never read: both run as turns of their
// own.
//
// Mutation: file without the store's dedupe and a fresh router's read (decided
// lost) files it twice; drop the claim, and the delivery runs again.
func TestARequestersFollowUpJoinsTheRunOnceAndItsDeliveryIsSkippedNamingTheTurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "use staging, not production", 7)
	other := r.post(t, "ceo", "chat:C2", "and fix the logo", 8)
	route := newSeatRoute()
	r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
	if got := r.filed(t); !slices.Equal(got, []string{followUp.ID.String()}) {
		t.Fatalf("the run's record holds wakes %v, want the requester's follow-up once", got)
	}
	if mail, err := r.q.Backlog(ctx, r.subject, r.group, 8); err != nil || len(mail) != 2 {
		t.Fatalf("the held inbox holds %d messages (%v), want both still there", len(mail), err)
	}

	box := boundInbox(t, r.runs, r.store, "run-1", r.job)
	viewHolds(t, box, 1)
	read := box.Take(ctx, mcpbridge.SteerEventToolBatch, hookCall())
	if !strings.Contains(read, "use staging, not production") {
		t.Fatalf("the hook was not handed the follow-up: %s", read)
	}
	settled, err := r.store.SettleHook(ctx, "run-1", sandbox.HookSettle{Launch: r.job, Held: []string{takeOf(t, read)}})
	if err != nil {
		t.Fatal(err)
	}
	r.runs.confirmed(ctx, mustRow(t, r.store, "run-1"), settled)
	select {
	case got := <-r.handed:
		if len(got.wakes) != 1 || !slices.Equal(got.wakes[0].Triggers, []string{followUp.ID.String()}) ||
			got.as != chatlet.TakenJoined || got.turn != "run-1" {
			t.Errorf("the queued line handed over is %+v, want the follow-up's, joined to run-1", got)
		}
	case <-ctx.Done():
		t.Fatal("no queued line was taken down for the claimed wake")
	}

	var observed []*events.Event
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered,
		Observe: func(_ context.Context, ev *events.Event) { observed = append(observed, ev) }}
	all := []*events.Event{followUp, other}
	surviving, skipped := d.dropWorked(ctx, "swe", all)
	if len(surviving) != 1 || surviving[0].ID != other.ID {
		t.Fatalf("after the run, %d deliveries run, want the message about other work alone", len(surviving))
	}
	d.noteSkipped(ctx, "swe", all, surviving, skipped)
	if len(observed) != 1 {
		t.Fatalf("recorded %d skips, want the follow-up's", len(observed))
	}
	skip, ok := events.DataAs[*types.TurnTriggerSkipped](observed[0])
	if !ok || skip.Disposition != types.DispositionJoined || !strings.Contains(skip.Reason, "run-1") {
		t.Errorf("the follow-up's skip is %+v, want disposition joined naming turn run-1", skip)
	}
}

// A WAKE THE RUN READ BINDS ITS TURN AS ITS OWN TRIGGER WOULD, AND SPEAKS FOR NO
// OTHER. The resumed turn owes the answer the read wake owes (its delivery check
// and review hold it to it); the seat's seen-through mark for the conversation
// stays a completed turn's to move (ADR-0120), so an earlier message there that
// asks nothing, and that the run was never handed, runs as a turn of its own. A
// wake the run never read owes the turn nothing.
//
// Mutation: drop the read wakes' obligations from turnReply (what the resume
// asks), or move the mark at the claim, and this goes red.
func TestAWakeTheRunReadBindsItsTurnAndSpeaksForNoOther(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "use staging, not production", 7)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
	if got := parkedReply(t, r.runs, mustRow(t, r.store, "run-1")); !got.Equal(turn.NoReply()) {
		t.Fatalf("a wake no step read binds the turn to %v, want nothing", got)
	}
	box := boundInbox(t, r.runs, r.store, "run-1", r.job)
	viewHolds(t, box, 1)
	read := box.Take(ctx, mcpbridge.SteerEventToolBatch, hookCall())
	settled, err := r.store.SettleHook(ctx, "run-1", sandbox.HookSettle{Launch: r.job, Held: []string{takeOf(t, read)}})
	if err != nil {
		t.Fatal(err)
	}
	r.runs.confirmed(ctx, mustRow(t, r.store, "run-1"), settled)
	if got, want := parkedReply(t, r.runs, mustRow(t, r.store, "run-1")),
		ReplyFor([]*events.Event{followUp}); !got.Equal(want) || !got.Awaited() {
		t.Errorf("the turn whose run read the follow-up owes %v, want the follow-up's own %v", got, want)
	}
	if mark, _ := r.seen.Mark(ctx, "swe", "chat:C1", "chat"); !mark.IsZero() {
		t.Errorf("the run's read of the record at 7 moved the conversation's mark to %v", mark)
	}
	older := r.stateMoveAt(t, 6)
	d := &Dispatcher{Completions: r.ledger, SeenThrough: r.seen, Ledgered: inbox.Ledgered}
	if surviving, skipped := d.dropWorked(ctx, "swe", []*events.Event{older}); len(surviving) != 1 {
		t.Errorf("a change the run was never handed is dropped (%v) for a message it read after it", skipped[older.ID])
	}
}

// A FILED WAKE THE RUN NEVER READS, AND ONE THE RECORD REFUSES, RUN AS TURNS OF
// THEIR OWN. Neither is claimed; a refusal is decided for its job and never
// filed again within it.
//
// Mutation: claim a wake at its filing, or retry a refused filing on every read,
// and this goes red.
func TestAnUnreadOrRefusedWakeRunsAsATurnOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	unread := r.post(t, "lead", "chat:C1", "and ping me after", 9)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
	if got := r.filed(t); !slices.Equal(got, []string{unread.ID.String()}) {
		t.Fatalf("the record holds wakes %v, want the follow-up", got)
	}
	refused := r.post(t, "lead", "chat:C1", "one more thing", 10)
	gone := mustRow(t, r.store, "run-1")
	gone.LaunchID = "job-replaced"
	memo := newRouteMemo()
	r.e.routeWake(ctx, "swe", []sandbox.PendingRun{gone}, refused, nil, true, memo, nil)
	if !memo.done("job-replaced", refused.ID.String()) {
		t.Error("a refused filing is not decided for its job, so every read files it again")
	}
	if got := r.filed(t); slices.Contains(got, refused.ID.String()) {
		t.Errorf("a wake for a job the record no longer names was filed: %v", got)
	}
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{unread, refused})
	if len(surviving) != 2 {
		t.Fatalf("%d of the unread and the refused wake run, want both", len(surviving))
	}
}

// A ROUTER LIVES WHILE ITS SEAT IS BUSY. It stops when the run's hold lifts or
// the seat is let go, and every router ends with the engine's stop, after which
// none starts: each a goroutine with a way to stop, waited on its own signal.
//
// Mutation: drop the cancel on a free seat, or stopRouters' wait, and this goes
// red (or hangs to the test's deadline).
func TestARouterLivesWhileItsSeatIsBusyAndEndsWithTheEngine(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	e := r.e
	running := func(handle string) *seatRouter {
		e.wakeRouters.mu.Lock()
		defer e.wakeRouters.mu.Unlock()
		return e.wakeRouters.running[handle]
	}
	ended := func(t *testing.T, router *seatRouter, what string) {
		t.Helper()
		select {
		case <-router.done:
		case <-t.Context().Done():
			t.Fatalf("the router did not end %s", what)
		}
	}
	e.followSeat("swe", true)
	first := running("swe")
	if first == nil {
		t.Fatal("a busy seat has no router")
	}
	e.followSeat("swe", true)
	if running("swe") != first {
		t.Fatal("a second busy signal started a second router")
	}
	e.followSeat("swe", false)
	ended(t, first, "when its seat's run let the seat go")
	if running("swe") != nil {
		t.Fatal("a free seat keeps its router")
	}
	e.followSeat("swe", true)
	e.followSeat("lead", true)
	held := []*seatRouter{running("swe"), running("lead")}
	e.stopRouters()
	for _, router := range held {
		ended(t, router, "at the engine's stop")
	}
	e.followSeat("swe", true)
	if running("swe") != nil {
		t.Fatal("a router started after the engine stopped")
	}
}

// A LETTER WAKES THE ROUTER THAT WAITS, rather than lying on the inbox until its
// backstop: one that has read what was there is woken by what is stored next.
//
// Mutation: hear of another topic than the inbox, and the second message waits out
// the backstop, past the test's own deadline.
func TestALetterWakesTheRouterThatWaits(t *testing.T) {
	t.Parallel()
	r := newChartRig(t)
	// BEFORE THE ROUTER, which its first read finds without a word.
	first := r.post(t, "lead", "chat:C1", "and fix the logo", 7)
	r.e.followSeat("swe", true)
	t.Cleanup(r.e.stopRouters)
	waitFor(t, "the router's first read", func() bool {
		return slices.Equal(r.filed(t), []string{first.ID.String()})
	})
	second := r.post(t, "lead", "chat:C1", "and mind the EU region", 8)
	waitFor(t, "the message stored while the router waits", func() bool {
		return slices.Equal(r.filed(t), []string{first.ID.String(), second.ID.String()})
	})
}

// parkedReply is what run's turn answers when it resumes ([runSteers.turnReply]),
// had it parked owing nothing of its own.
func parkedReply(t *testing.T, runs *runSteers, run sandbox.PendingRun) turn.Reply {
	t.Helper()
	run.Reply = turn.NoReply().String()
	reply, err := runs.turnReply(run)
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

// putHeldQuestion has run-1 ask its requester a question and put it while held,
// over a coordinator reading and recording through pending.
func (r *routerRig) putHeldQuestion(t *testing.T, pending sandbox.PendingStore) {
	t.Helper()
	ctx := t.Context()
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: sandbox.NewFakeProvider()},
		Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet:   unmeasuredFleet,
		Answers: testAnswers(), Queue: r.q, Pending: pending, Manager: manager,
		Resume: nilResumer{}, Audience: nobodyAudience{}, Node: "n1", Pushes: noPushes{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Stop)
	r.e.sandbox.Store(&sandboxRuntime{pending: pending, coordinator: coordinator})
	ask := sandboxtest.Question("staging or production?", sandbox.AskToRequester)
	if got, err := r.store.RecordAsk(ctx, "run-1", r.job, ask); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
	if got, err := r.store.ClaimPut(ctx, "run-1", r.job); err != nil || got != sandbox.HeldPutClaimed {
		t.Fatalf("ClaimPut = %q, %v", got, err)
	}
	if ok, err := r.store.MarkPut(ctx, "run-1", r.job, sandbox.Audience{Handles: []string{"lead"}},
		time.Now().UTC().Add(-time.Minute)); err != nil || !ok {
		t.Fatalf("MarkPut = %v, %v", ok, err)
	}
}

// A REPLY ANSWERING THE QUESTION A HELD RUN PUT IS THE RUN'S ANSWER, NOT A WAKE:
// read off the busy seat's held inbox, it is recorded on the running job and its
// delivery recorded worked under the run's turn, so it neither joins the run as
// a message, leaving the question open, nor runs as a turn of its own once the
// seat is free. Another writer's message in the conversation joins as a message
// (ADR-0213).
//
// Mutation: route before offering the held answer, or record the answer without
// its delivery worked.
func TestAReplyToAHeldRunsPutQuestionIsItsAnswerNotAWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	r.putHeldQuestion(t, r.store)
	answer := r.post(t, "lead", "chat:C1", "staging", 7)
	other := r.post(t, "ceo", "chat:C1", "and fix the logo", 8)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())

	row := mustRow(t, r.store, "run-1")
	if row.Status != sandbox.StatusRunning || !row.JobHold().Answered || row.Answer == nil ||
		!slices.Equal(row.Answer.EventIDs, []string{answer.ID.String()}) {
		t.Fatalf("the run is %q, answered %v with %+v; want it running with the lead's reply its answer",
			row.Status, row.JobHold().Answered, row.Answer)
	}
	if got := r.filed(t); !slices.Equal(got, []string{other.ID.String()}) {
		t.Errorf("the run's record holds wakes %v, want the other writer's alone: the answer is no message", got)
	}
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{answer, other}); len(surviving) != 1 ||
		surviving[0].ID != other.ID {
		t.Errorf("after the run, %d deliveries run, want the other writer's, which it never read, alone", len(surviving))
	}
}

// answerLostOnce is a run store whose first recording of an answer fails.
type answerLostOnce struct {
	sandbox.PendingStore
	lost *atomic.Bool
}

func (s answerLostOnce) RecordAnswer(ctx context.Context, turnID, launch string, answer sandbox.RecordedAnswer,
	fence sandbox.Fence) (sandbox.PendingRun, bool, error) {

	if s.lost.CompareAndSwap(false, true) {
		return sandbox.PendingRun{}, false, errors.New("the store did not answer")
	}
	return s.PendingStore.RecordAnswer(ctx, turnID, launch, answer, fence)
}

// AN ANSWER ITS RUN'S RECORD DID NOT TAKE IS FILED ON NO RUN: it is the question's
// still, so the next read offers it again and it is recorded, never read as a
// message while the question stays open.
//
// Mutation: route what could not be recorded, and this goes red.
func TestAHeldRunsAnswerThatWasNotRecordedIsOfferedAgain(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	r.putHeldQuestion(t, answerLostOnce{PendingStore: r.store, lost: &atomic.Bool{}})
	answer := r.post(t, "lead", "chat:C1", "staging", 7)
	route := newSeatRoute()
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, route)
	if got := r.filed(t); len(got) != 0 || mustRow(t, r.store, "run-1").Answer != nil {
		t.Fatalf("with the record silent the run holds wakes %v, want none and no answer", got)
	}
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, route)
	row := mustRow(t, r.store, "run-1")
	if row.Answer == nil || !slices.Equal(row.Answer.EventIDs, []string{answer.ID.String()}) || len(r.filed(t)) != 0 {
		t.Errorf("offered again the run holds %v and answer %+v, want the reply its answer alone", r.filed(t), row.Answer)
	}
}

// A BUSY SEAT'S ROUTER READS AGAIN WITHIN SECONDS WHILE ONE OF ITS RUNS IS IN
// A MEET, a parked one included: a joined run between its own steps is
// carried by the next read, never by a nudge alone. With none in a meet, or
// only one whose end is decided, it keeps the two-minute backstop, and a pass that read nothing says nothing,
// so the router keeps what it decided last.
//
// Mutation: read the meets off the routable runs alone, or answer the long
// backstop whatever the rows say, and the parked run's meet goes unread; or
// count the meets of a run whose end is decided.
func TestTheRouterReadsAgainWithinSecondsWhileARunIsInAMeet(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	if got := r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute()).next; got != routeBackstop {
		t.Fatalf("no run in a meet: the next read in %v, want %v", got, routeBackstop)
	}

	parked := sandbox.PendingRun{TurnID: "run-2", AgentID: sweAgent, AgentHandle: "swe", Role: "SWE",
		Harness: "claude-code", Meets: []uuid.UUID{uuid.New()},
		Steer: sandbox.RunSteer{Seat: r.runs.anchor("run-2", sweAgent, "swe")}}
	opened, err := r.store.BeginLaunch(ctx, parked, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	ask := sandbox.Ask{Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: parked.Meets[0]}}
	if got, err := r.store.RecordAsk(ctx, "run-2", opened.LaunchID, ask); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %v, %v", got, err)
	}
	if err := r.store.MarkAwaiting(ctx, "run-2", sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	if got := r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute()).next; got != routeMeetBackstop {
		t.Fatalf("a parked run in a meet: the next read in %v, want %v", got, routeMeetBackstop)
	}

	r.e.runSteers.store = unlistedRuns{r.store}
	if got := r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute()).next; got != 0 {
		t.Fatalf("a listing that failed answers %v, want 0 (the router keeps its last)", got)
	}
	r.e.runSteers.store = r.store
	r.e.dispatch = &Dispatcher{}
	r.e.dispatch.enter("swe") // a turn of the seat dispatching: nothing is read
	if got := r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute()).next; got != 0 {
		t.Fatalf("an unread listing answers %v, want 0 (the router keeps its last)", got)
	}
	r.e.dispatch.leave("swe")
	if _, ok, err := r.store.DecideEnding(ctx, "run-2", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	if got := r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute()).next; got != routeBackstop {
		t.Errorf("only an ended run in a meet: the next read in %v, want %v", got, routeBackstop)
	}
}

// unlistedRuns is a run store whose listing of a seat's runs fails.
type unlistedRuns struct{ sandbox.PendingStore }

func (unlistedRuns) ListActiveForSeat(context.Context, string) ([]sandbox.PendingRun, error) {
	return nil, errors.New("the fleet's store is unreachable")
}
