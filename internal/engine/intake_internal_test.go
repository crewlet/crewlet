package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/worklet"
)

// intakeRig is [besideRigCapped]'s engine at a cap of three, swe's seat deciding
// what it takes on and its model deciding what runs says, one a decision.
func intakeRig(t *testing.T, runs ...llmtest.Run) (*routerRig, *sandbox.Coordinator, func() [][]string) {
	t.Helper()
	return intakeRigWith(t, func(*routerRig, *Dispatcher) {}, runs...)
}

// intakeRigWith is [intakeRig] whose dispatcher with has set first.
func intakeRigWith(t *testing.T, with func(*routerRig, *Dispatcher),
	runs ...llmtest.Run) (*routerRig, *sandbox.Coordinator, func() [][]string) {

	t.Helper()
	r, coordinator := besideRigCapped(t, 3)
	chartRigFor(t, r, runs...)
	setConcurrency(r, org.ConcurrencyAuto)
	return r, coordinator, subscribeBeside(t, r, with)
}

// setConcurrency sets swe's sandbox.concurrency.
func setConcurrency(r *routerRig, to org.RunConcurrency) {
	r.e.Company().Org.AgentSeatByHandle("swe").Sandbox = &org.RoleSandbox{Concurrency: to}
}

// intakeRun is one run of a scripted model deciding decision.
func intakeRun(decision intakeDecision) llmtest.Run {
	return llmtest.Run{Responses: []llmtest.Response{{Calls: []llmtest.Call{{Name: prompts.IntakeTool,
		Args: `{"decision":"` + string(decision) + `","reason":"what the seat reasoned"}`}}}}}
}

// anotherRun starts turn as a working run of swe's seat, for requester in
// conversation.
func anotherRun(t *testing.T, r *routerRig, coordinator *sandbox.Coordinator, turn, requester, conversation string) {
	t.Helper()
	ctx := t.Context()
	if _, err := r.store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: turn, AgentID: sweAgent, AgentHandle: "swe",
		Role: "SWE", Harness: "claude-code", CreatedAt: time.Now().UTC(), Requester: requester,
		ConversationKey: conversation, TaskDescription: "the work of " + turn,
		Steer: sandbox.RunSteer{Seat: r.runs.anchor(turn, sweAgent, "swe")}}, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if ok, err := r.store.MarkSuspended(ctx, turn, sandbox.Suspension{Launch: sandboxtest.JobOf(t, r.store, turn),
		State:     json.RawMessage(`{"version":4}`),
		Iteration: 1}); err != nil || !ok {
		t.Fatalf("MarkSuspended = %v, %v", ok, err)
	}
	if err := coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: turn}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
}

// answersNamed is each answer contract, an intake's, says what it comes to, in its
// order: a line each, or one line of several runs' names.
func answersNamed(contract string) []string {
	var out []string
	for line := range strings.Lines(contract) {
		what, _, says := strings.Cut(line, ":")
		if what, isLine := strings.CutPrefix(what, "- "); says && isLine {
			out = append(out, strings.Fields(strings.NewReplacer(",", " ", " or ", " ").Replace(what))...)
		}
	}
	return out
}

// answersOffered is what each decision the model was asked for offered it.
func answersOffered(r *routerRig) [][]string {
	var out [][]string
	for _, req := range r.model.Seen() {
		out = append(out, answersNamed(req.Messages[0].Content))
	}
	return out
}

// decisionsAsked is what the model was asked, the user message of each decision.
func decisionsAsked(r *routerRig) []string {
	var out []string
	for _, req := range r.model.Seen() {
		out = append(out, req.Messages[len(req.Messages)-1].Content)
	}
	return out
}

// toldOf is why the engine told ev's writer it waits, "" for nothing told.
func toldOf(r *routerRig, ev *events.Event) string {
	r.e.waitsTold.mu.Lock()
	defer r.e.waitsTold.mu.Unlock()
	return r.e.waitsTold.told["swe\x00"+ev.ID.String()]
}

// THE INTAKE'S DECISIONS ARE CLOSED, AND ITS PROMPT SAYS WHAT EACH IT OFFERS COMES
// TO: of new work, of new work that waits no longer, which nothing puts off again, and
// of a meet's call, each with no run it may be given to and with some, by their names.
// Each decision is counted apart, and each but `now` starts no run for a meet, for a
// reason the record knows.
//
// Mutation: offer an answer a prompt does not describe or the other way about, count
// two under one rule, or start a run for a meet the seat stays out of, and this goes red.
func TestTheIntakesDecisionsAreClosedAndItsPromptNamesEach(t *testing.T) {
	t.Parallel()
	puts := []string{string(intakeNow), string(intakeFinishFirst), string(intakeSaveUsage)}
	for name, c := range map[string]struct {
		in   prompts.Intake
		want []string
	}{
		"new work":                    {prompts.Intake{}, puts},
		"new work that waits no more": {prompts.Intake{Due: true}, puts[:1]},
		"a meet's call":               {prompts.Intake{Meet: &prompts.IntakeMeet{}}, puts},
	} {
		for _, taking := range [][]intakeTaker{{{}, {}}, {{}, {takes: true}}, {{takes: true}, {handedBack: true},
			{takes: true}, {takes: true}}} {
			in, want := c.in, slices.Clone(c.want)
			in.Runs = make([]prompts.IntakeRun, len(taking))
			nameTakers(&in, taking)
			for i, taker := range taking {
				if named := in.Runs[i].Name; taker.takes {
					want = append(want, named)
				} else if named != "" {
					t.Errorf("%s: a run it may not be given to is named %q", name, named)
				}
			}
			if got, named := intakeAnswers(in), answersNamed(in.Contract()); !slices.Equal(got, want) ||
				!slices.Equal(named, want) || len(slices.Compact(slices.Sorted(slices.Values(want)))) != len(want) {
				t.Errorf("%s: it takes %q and its prompt names %q, want %q", name, got, named, want)
			}
		}
	}
	rules := map[routeRule]bool{ruleIntakeFailed: true, ruleIntakeDue: true, ruleIntakeSpent: true}
	for _, d := range intakeDecisions {
		if !d.Valid() {
			t.Errorf("decision %q is not valid", d)
		}
		if why := d.declines(); (d == intakeNow) != (why == "") || why != "" && !why.Valid() {
			t.Errorf("a called seat that decides %q is declined for %q", d, why)
		}
		if rule := d.rule(); !rule.Valid() || rules[rule] {
			t.Errorf("decision %q is counted as %q, not a rule of its own", d, rule)
		} else {
			rules[rule] = true
		}
	}
	if intakeDecision("maybe").Valid() || intakeDecision("").rule() != ruleIntakeFailed {
		t.Error("a decision outside the set is valid, or none is not counted as failed")
	}
}

// A WORKING SEAT SET TO DECIDE TAKES NEW WORK ON OR LETS IT WAIT, AS IT DECIDES
// (ADR-0169). `now` starts it beside the running run; either way of waiting
// sets it aside, its writer told which, and it starts, asked about once, when
// the run stops working. A decision nobody makes starts it beside one run, and so
// does a seat left at `fixed`, which is asked nothing.
//
// Mutation: start whatever the seat decides, set it aside where the model
// decided nothing, or ask a seat at `fixed`, and this goes red.
func TestAWorkingSeatTakesNewWorkOnOrLetsItWaitAsItDecides(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		run    llmtest.Run
		at     org.RunConcurrency
		starts bool
		told   string
		asked  int
	}{
		"now, it starts beside the run":          {run: intakeRun(intakeNow), at: org.ConcurrencyAuto, starts: true, asked: 1},
		"finish first, it waits":                 {run: intakeRun(intakeFinishFirst), at: org.ConcurrencyAuto, told: finishesFirstLine, asked: 1},
		"save usage, it waits":                   {run: intakeRun(intakeSaveUsage), at: org.ConcurrencyAuto, told: savesUsageLine, asked: 1},
		"a model that decides nothing starts it": {run: llmtest.Run{Err: errors.New("the harness failed")}, at: org.ConcurrencyAuto, starts: true, asked: 1},
		"a seat at fixed is not asked":           {run: intakeRun(intakeFinishFirst), at: org.ConcurrencyFixed, starts: true},
		"a seat that names none is not asked":    {run: intakeRun(intakeFinishFirst), starts: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, coordinator, ran := intakeRig(t, tc.run)
			setConcurrency(r, tc.at)
			ev := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
			want := []string{ev.ID.String()}
			got := ran()
			if started := len(got) == 1 && slices.Equal(got[0], want); started != tc.starts || len(got) > 1 {
				t.Fatalf("turns ran on %v, want started %v", got, tc.starts)
			}
			if asked := len(r.model.Seen()); asked != tc.asked {
				t.Fatalf("the seat was asked %d times, want %d", asked, tc.asked)
			}
			if told := toldOf(r, ev); told != tc.told {
				t.Errorf("the writer was told %q, want %q", told, tc.told)
			}
			runLeaves(t, r, coordinator)
			if got := ran(); len(got) != 1 || !slices.Equal(got[0], want) {
				t.Fatalf("once the run stopped working, turns ran on %v, want the message once", got)
			}
			if asked := len(r.model.Seen()); asked != tc.asked {
				t.Errorf("a seat with nothing working was asked about it again: %d times in all", asked)
			}
		})
	}
}

// WORK NOBODY DECIDED ON GOES BY THE COUNT OF THE SEAT'S RUNS, as at `fixed`. Beside
// two at work a seat that names no number lets it wait, its writer told, and is asked
// again as one stops; one that names three starts it. So a model that is down never has
// a seat no number limits start whatever its node has room for.
//
// Mutation: start whatever nobody decided on, or hold every seat to the default, and
// this goes red.
func TestWorkNobodyDecidedOnGoesByTheCountOfTheSeatsRuns(t *testing.T) {
	t.Parallel()
	three := 3
	for name, tc := range map[string]struct {
		atOnce *int
		starts bool
	}{"no number": {nil, false}, "three": {&three, true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			failed := llmtest.Run{Err: errors.New("the harness failed")}
			r, coordinator, ran := intakeRig(t, failed, failed)
			r.e.Company().Org.AgentSeatByHandle("swe").Sandbox.MaxConcurrentRuns = tc.atOnce
			anotherRun(t, r, coordinator, "run-2", "boss", "chat:C5")
			ev := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
			want := []string{ev.ID.String()}
			if got := ran(); tc.starts && (len(got) != 1 || !slices.Equal(got[0], want)) || !tc.starts && len(got) != 0 {
				t.Fatalf("beside two runs, turns ran on %v, want started %v", got, tc.starts)
			}
			if tc.starts {
				return
			}
			if told := toldOf(r, ev); told != finishesFirstLine {
				t.Errorf("the writer was told %q, want %q", told, finishesFirstLine)
			}
			parks(t, r, coordinator, "run-2")
			if got := ran(); len(got) != 1 || !slices.Equal(got[0], want) || len(r.model.Seen()) != 2 {
				t.Fatalf("as one run stopped, turns ran on %v with the seat asked %d times, want the message, asked "+
					"again", got, len(r.model.Seen()))
			}
		})
	}
}

// WAITING WORK IS WEIGHED AGAIN AS EACH RUN STOPS, AND NEVER WAITS PAST THE RUNS
// IT WAS FIRST WEIGHED BESIDE. With another run still working the seat is
// asked again, of the runs that work then. Once every run that worked when the
// message came has stopped it waits no longer, though a run that began since,
// and that it was weighed beside, still works: the seat is asked only whether it
// starts or is that run's.
//
// Mutation: hand it back only when no run works, and the first run stopping
// asks nothing; judge it due by the runs it was last weighed beside, or offer to
// put it off once more, and it waits on run-3.
func TestWaitingWorkIsWeighedAgainAsEachRunStopsAndNeverPastThoseItCameTo(t *testing.T) {
	t.Parallel()
	r, coordinator, ran := intakeRig(t, intakeRun(intakeFinishFirst), intakeRun(intakeSaveUsage), intakeRun(intakeNow))
	anotherRun(t, r, coordinator, "run-2", "boss", "chat:C5")
	ev := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	if asked := decisionsAsked(r); len(asked) != 1 || !strings.Contains(asked[0], "the work of run-2") ||
		!strings.Contains(asked[0], "2 of them work now") {
		t.Fatalf("the seat was asked %q, want once, of both its runs", asked)
	}

	anotherRun(t, r, coordinator, "run-3", "boss", "chat:C6")
	parks(t, r, coordinator, "run-2")
	if asked := decisionsAsked(r); len(asked) != 2 || strings.Contains(asked[1], "the work of run-2") ||
		!strings.Contains(asked[1], "the work of run-3") {
		t.Fatalf("after a run stopped the seat was asked %q, want again, of the runs that work now", asked)
	}
	if got, told := ran(), toldOf(r, ev); len(got) != 0 || told != savesUsageLine {
		t.Fatalf("turns ran on %v and the writer was told %q, want waiting, told the newer reason", got, told)
	}

	runLeaves(t, r, coordinator)
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{ev.ID.String()}) {
		t.Fatalf("once both runs it came to had stopped, turns ran on %v, want the message", got)
	}
	if offered := answersOffered(r); len(offered) != 3 || !slices.Equal(offered[2], []string{"now", "run_1"}) {
		t.Errorf("the seat was offered %q, want a third decision, whether it starts or is run-3's", offered)
	}
}

// WORK PUT OFF AS THE LAST RUN STOPS STARTS: a run that stops while the seat
// decides hands back what the decision then sets aside, so a message never waits
// on a run that has gone, and the seat is not asked of it again.
//
// Mutation: free no key as a run stops ([sandbox.AnyRunKey]), and the message
// waits for good.
func TestWorkPutOffAsTheLastRunStopsStarts(t *testing.T) {
	t.Parallel()
	r, coordinator, ran := intakeRig(t, intakeRun(intakeFinishFirst))
	r.model.Before = func(string) { runLeaves(t, r, coordinator) }
	ev := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{ev.ID.String()}) {
		t.Fatalf("turns ran on %v, want the message, its run gone before the seat had decided", got)
	}
	if asked := len(r.model.Seen()); asked != 1 {
		t.Errorf("the seat was asked %d times, want once", asked)
	}
}

// A CONVERSATION'S NEWER MESSAGE IS WEIGHED WITH ITS WAITING ONE, NEVER ALONE.
// The newer one alone would start a turn ahead of the older; handed back
// together they are one delivery, decided once, and run as one turn in the
// order they were written.
//
// Mutation: ask about the newer message alone, and it runs before the older.
func TestAConversationsNewerMessageIsWeighedWithItsWaitingOne(t *testing.T) {
	t.Parallel()
	r, _, ran := intakeRig(t, intakeRun(intakeFinishFirst), intakeRun(intakeNow))
	first := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v, want the first message waiting", got)
	}
	second := r.post(t, "ceo", "chat:C2", "it blocks the launch", 8)
	if asked := decisionsAsked(r); len(asked) != 2 || !strings.Contains(asked[1], "what is the build status") ||
		!strings.Contains(asked[1], "it blocks the launch") {
		t.Fatalf("the seat was asked %q, want a second decision over both messages", asked)
	}
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{first.ID.String(), second.ID.String()}) {
		t.Fatalf("turns ran on %v, want one turn on both messages in order", got)
	}
}

// WHAT IS WEIGHED APART IS WHAT RUNS APART: another writer's message in a waiting
// conversation, and tasks of no conversation, are turns of their own
// (ADR-0109), so each is put to the seat by itself, once, whatever else waits.
//
// Mutation: tell waiting mail apart by its conversation alone, and lead's
// message waits behind ceo's unasked, and the second task behind the first.
func TestWhatRunsApartIsWeighedApart(t *testing.T) {
	t.Parallel()
	r, _, ran := intakeRig(t, intakeRun(intakeFinishFirst), intakeRun(intakeNow), intakeRun(intakeFinishFirst),
		intakeRun(intakeFinishFirst))
	r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	other := r.post(t, "lead", "chat:C2", "it blocks the launch", 8)
	if asked := decisionsAsked(r); len(asked) != 2 || strings.Contains(asked[1], "what is the build status") {
		t.Fatalf("the seat was asked %q, want lead's message put to it by itself", asked)
	}
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{other.ID.String()}) {
		t.Fatalf("turns ran on %v, want lead's message alone", got)
	}
	for _, task := range []string{"post the standup", "tidy the backlog"} {
		if err := r.q.Publish(t.Context(), r.subject, events.New(types.TaskAssigned{Description: task,
			Schedule: task}, events.TraceContext{})); err != nil {
			t.Fatal(err)
		}
	}
	if asked := decisionsAsked(r); len(asked) != 4 || !strings.Contains(asked[2], "post the standup") ||
		!strings.Contains(asked[3], "tidy the backlog") {
		t.Fatalf("the seat was asked %q, want each task put to it once", asked[2:])
	}
}

// ANOTHER CONVERSATION'S WAITING MESSAGE IS NOT ASKED ABOUT AGAIN WHEN MAIL IS
// REGROUPED. A hand-back returns everything waiting by the seat's choice; what
// it decided beside the very runs that still work stands, silently.
//
// Mutation: ask about a message handed back beside the same runs, and the
// scripted model is asked a fourth time.
func TestADecisionStandsWhileTheSameRunsWork(t *testing.T) {
	t.Parallel()
	r, _, ran := intakeRig(t, intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst))
	r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	r.post(t, "lead", "chat:C3", "review the roadmap", 8)
	r.post(t, "ceo", "chat:C2", "no rush", 9)
	if asked := decisionsAsked(r); len(asked) != 3 || strings.Contains(asked[2], "review the roadmap") {
		t.Fatalf("the seat was asked %d times, the last %q, want three, the last over the regrouped conversation",
			len(asked), asked[len(asked)-1])
	}
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v, want every message waiting", got)
	}
}

// A MEET'S WAKE STARTS UNASKED: its caller was told the seat joins.
//
// Mutation: put a meet's wake to the seat, and it waits.
func TestAMeetsWakeIsNeverPutToTheSeat(t *testing.T) {
	t.Parallel()
	for _, ev := range []*events.Event{
		events.New(types.MeetStart{MeetID: uuid.New(), Seat: "swe", Caller: "lead"}, events.TraceContext{}),
		events.New(types.MeetMessage{MeetID: uuid.New(), Seq: 1, From: "lead", Text: "join"}, events.TraceContext{}),
	} {
		r, _, _ := intakeRig(t, intakeRun(intakeFinishFirst))
		if at := r.e.intake(t.Context(), "swe", []*events.Event{ev}); at.Key != "" {
			t.Errorf("%s waits as %+v, want started", ev.Type, at)
		}
		if asked := len(r.model.Seen()); asked != 0 {
			t.Errorf("%s was put to the seat %d times", ev.Type, asked)
		}
	}
}

// MAIL WAITING BY A SEAT'S CHOICE RUNS ONCE THE COMPANY LEAVES IT NONE TO MAKE: a
// revision moving the seat to `fixed` hands it back at once, rather than when a
// run stops working; one that leaves the seat deciding asks it nothing, though
// another run has started since.
//
// Mutation: hand nothing back at a revision, and the message waits for run-1;
// hand back every seat's, and each revision spends a decision.
func TestARevisionThatEndsTheChoiceStartsWhatWaitedByIt(t *testing.T) {
	t.Parallel()
	r, coordinator, ran := intakeRig(t, intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst))
	ev := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	anotherRun(t, r, coordinator, "run-2", "boss", "chat:C5")
	r.e.releaseIntakes(t.Context())
	if got, asked := ran(), len(r.model.Seen()); len(got) != 0 || asked != 1 {
		t.Fatalf("turns ran on %v after %d questions, at a revision that left the seat deciding", got, asked)
	}
	setConcurrency(r, org.ConcurrencyFixed)
	r.e.releaseIntakes(t.Context())
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{ev.ID.String()}) {
		t.Fatalf("turns ran on %v once the seat was fixed, want the message that waited", got)
	}
}

// A NODE PUTS NEW WORK TO THE SEAT IT RUNS, AND A PUBLISHED COMPANY ENDS THE WAIT:
// a whole engine's own dispatcher asks, its broker keeps the task the seat puts
// off, and the list every publish runs starts it once the seat is `fixed`.
//
// Mutation: leave the intake out of the dispatcher a node builds
// ([Engine.buildDispatcher]), or its release out of [Engine.followCompany], and
// this goes red.
func TestANodePutsNewWorkToItsSeatAndAPublishedCompanyEndsTheWait(t *testing.T) {
	t.Parallel()
	doc := func(concurrency string) string {
		return "name: Nimbus\nroles:\n  - name: SWE\n    handle: swe\n    sandbox: {concurrency: " + concurrency + "}\n"
	}
	r := newDrainRig(t)
	r.doc = doc("auto")
	e := r.start(t)
	r.seedRun(t, e, "t1")
	if err := e.sandbox.Load().coordinator.OnStarted(t.Context(),
		types.ExecutorLaunched{AgentHandle: "swe", TurnID: "t1"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	started := make(chan types.AgentTurnStarted, 8)
	e.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
		if start, ok := events.DataAs[*types.AgentTurnStarted](ev); ok && start != nil && !start.Resumed {
			started <- *start
		}
	})
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeFinishFirst)}}
	withModels(t, e, model)
	if err := e.backends.Queue.Publish(t.Context(), seatInbox(e, "swe"), events.New(types.TaskAssigned{
		Description: "tidy the backlog", Schedule: "tidy"}, events.TraceContext{})); err != nil {
		t.Fatal(err)
	}
	// Until the delivery has ended: a company published as the seat decides is
	// seen by the decision itself.
	eventually(t, "the seat to put the task off", func() bool {
		return len(e.intakes.waiting()) == 1 && !e.dispatch.Running("swe")
	})
	select {
	case start := <-started:
		t.Fatalf("turn %s started beside the run the seat finishes first", start.TurnID)
	default:
	}

	org, err := parseCompany(t, doc("fixed")).Organization()
	if err != nil {
		t.Fatal(err)
	}
	next := *e.Company()
	next.Org = org
	e.epoch.current.Store(&next)
	e.followCompany(t.Context(), &next)
	eventually(t, "the task to start once the seat decides nothing", func() bool { return len(started) > 0 })
	if waiting, asked := e.intakes.waiting(), len(model.Seen()); len(waiting) != 0 || asked != 1 {
		t.Fatalf("%v still wait after %d questions, want none after one", waiting, asked)
	}
}

// A SEAT'S INTAKE IS SPENT BY THE SEAT, ON NO TURN: the work has none yet, so its
// record is the background stage's under its own purpose, with what it cost
// (ADR-0022), and its call runs in the seat's own harness home.
//
// Mutation: spend it on another purpose or stage, or call with no seat bound,
// and this goes red.
func TestASeatsIntakeIsSpentByTheSeatOnNoTurn(t *testing.T) {
	t.Parallel()
	r, _, _ := intakeRig(t, intakeRun(intakeNow))
	pub := &capturedEvents{}
	r.e.auxSpend = auxspend.NewLedger(pub, nil)
	r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	r.e.auxSpend.Flush(t.Context())
	recs := pub.records(t)
	if len(recs) != 1 {
		t.Fatalf("the intake left %d records, want one", len(recs))
	}
	if got := recs[0]; got.Stage != types.AuxStageBackground || got.Purpose != types.AuxIntake ||
		got.TurnID != "" || got.AgentHandle != "swe" || got.TotalTokens == 0 {
		t.Errorf("the intake was recorded as %+v, want swe's own, of no turn, with what it cost", got)
	}

	home := &seatRecorder{}
	withModels(t, r.e, home)
	r.post(t, "ceo", "chat:C3", "and the release", 8)
	if got := home.seen(); !slices.Equal(got, []string{"swe"}) {
		t.Errorf("the intake's calls ran in the homes of %q, want one in swe's", got)
	}
}

// AN INTAKE IS TOLD WHO WROTE THE NEW WORK, HOW THEY STAND TO THE SEAT, AND WHAT
// EACH CAPPED WINDOW HAS LEFT. The writer's standing is the chart's: a person
// who leads the seat is said to, one who does not is a colleague; a budget the
// seat or the company caps is read from the fleet's counters.
//
// It is the seat the question was put to, though a revision removed it since.
//
// Mutation: read the writer's standing off the message, leave a scope's caps out,
// or read the seat again from the company, and this goes red.
func TestAnIntakeIsToldWhoWroteTheWorkAndWhatIsLeftOfEachBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, _ := intakeRig(t)
	company := r.e.Company()
	seat, atOnce := company.Org.AgentSeatByHandle("swe"), 3
	seat.Sandbox.MaxConcurrentRuns = &atOnce
	seat.TokenBudget = org.TokenCeilings{period.Day: 1000}
	company.Org.TokenBudget = org.TokenCeilings{period.Month: 9000}
	runs, err := r.e.workingRuns(ctx, "swe")
	if err != nil || len(runs) != 1 || runs[0].TurnID != "run-1" {
		t.Fatalf("workingRuns = %v, %v, want run-1", runs, err)
	}
	from := func(who string) *events.Event {
		return events.New(types.ExternalNotification{NotificationSource: "chatlet", SourceEventType: "post",
			Sender: who, Body: "please look", Addressed: true, Comment: &types.NotificationComment{},
			Writer: &types.NotificationWriter{Kind: iam.ActorHuman, Seat: who}}, events.TraceContext{})
	}
	in := r.e.workIntake(ctx, company, "swe", []*events.Event{from("boss"), from("ceo"),
		events.New(types.TaskAssigned{Description: "post the standup", Schedule: "standup"}, events.TraceContext{})}, runs)
	if len(in.New) != 3 || in.New[0].Message == nil || in.New[1].Message == nil {
		t.Fatalf("the intake was handed %+v, want two messages and a task", in.New)
	}
	if boss, ceo := in.New[0].Message, in.New[1].Message; boss.Relation != steer.RelationLead ||
		ceo.Relation != steer.RelationColleague || boss.ByKind != iam.ActorHuman || !boss.OwesAnswer {
		t.Errorf("boss stands as %q (%s, owed %v) and ceo as %q, want a person leading the seat who is owed an "+
			"answer, and a colleague", boss.Relation, boss.ByKind, boss.OwesAnswer, ceo.Relation)
	}
	if task := in.New[2]; task.Message != nil || !strings.Contains(task.Lead+task.Text, "post the standup") {
		t.Errorf("a schedule's task is handed as %+v, want its words", task)
	}
	if len(in.Runs) != 1 || in.Runs[0].For != "lead" || in.AtOnce != 3 {
		t.Errorf("the running work is %+v of %d at once, want lead's run of three", in.Runs, in.AtOnce)
	}
	if len(in.Budgets) != 2 || in.Budgets[0].Company || in.Budgets[0].Limit != 1000 || in.Budgets[0].Period != "day" ||
		!in.Budgets[1].Company || in.Budgets[1].Limit != 9000 || in.Budgets[1].Period != "month" ||
		in.Budgets[0].Left == "" || in.BudgetsUnread {
		t.Errorf("the budgets are %+v (unread %v), want the seat's day and the company's month", in.Budgets,
			in.BudgetsUnread)
	}

	burst := make([]*events.Event, maxIntakeWork+3)
	for i := range burst {
		burst[i] = from("ceo")
	}
	if in := r.e.workIntake(ctx, company, "swe", burst, runs); len(in.New) != maxIntakeWork || in.Earlier != 3 {
		t.Errorf("a burst is shown as %d messages with %d before them, want the newest %d and 3", len(in.New),
			in.Earlier, maxIntakeWork)
	}

	_, company.catalogue = artifactBoxManager(t)
	r.e.epoch.current.Store(&Company{Org: &org.Organization{Name: "Acme"}})
	if in := r.e.workIntake(ctx, company, "swe", burst[:1], runs); len(in.Budgets) != 2 {
		t.Errorf("a seat a revision removed as it was asked is told of the budgets %+v, want those it had", in.Budgets)
	}
}

// A SEAT IS TOLD WHOM EACH OF ITS RUNS WORKS FOR, never whoever handed the run its work: a
// seat or a credential by name, an outsider and somebody the company does not know as such,
// whether they woke the run or a colleague handed it on for them, and nobody for its own.
//
// Mutation: name the requester on the run's row, or read a run that names nobody as the
// seat's own whoever woke it, and this goes red.
func TestAnIntakeIsToldWhomEachRunWorksFor(t *testing.T) {
	t.Parallel()
	r, _, _ := intakeRig(t)
	stranger, apps := &types.WorkingFor{Kind: types.WorkingForStranger}, []iam.Grant{iam.GrantWorklet}
	var runs []sandbox.PendingRun
	var want []string
	for _, tc := range []struct {
		run  sandbox.PendingRun
		said string
	}{
		{sandbox.PendingRun{}, ""},
		{sandbox.PendingRun{Requester: "ceo"}, "ceo"},
		{sandbox.PendingRun{RequesterLogin: "token:ci", RequesterApps: apps}, "token:ci"},
		{sandbox.PendingRun{CeilingKind: authz.CeilingStranger}, "somebody the company does not know"},
		{sandbox.PendingRun{Requester: "lead", WorkingFor: stranger}, "somebody the company does not know"},
		{sandbox.PendingRun{Requester: "lead", WorkingFor: forSeat("ceo")}, "ceo"},
		{sandbox.PendingRun{Requester: "lead", WorkingFor: forSeat("swe")}, ""},
		{sandbox.PendingRun{Requester: "lead", WorkingFor: bob}, types.OutsiderSaid},
	} {
		tc.run.AgentHandle = "swe"
		runs, want = append(runs, tc.run), append(want, tc.said)
	}
	var got []string
	for _, run := range r.e.intakeOf(t.Context(), r.e.Company(), "swe", runs).Runs {
		got = append(got, run.For)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the seat is told that its runs work for %q, want %q", got, want)
	}
}

// A SEAT DECIDES ABOUT AN EVENT KNOWING WHAT HAPPENED: what its source says
// happened and what it names, the work item it is about, as each run's is named, who
// did it, and the words it carries where there are any, cut as a message's are.
//
// Mutation: hand the intake the event's writer and words alone, or leave out its item,
// and this goes red.
func TestAnIntakeOnAnEventSaysWhatHappened(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, _ := intakeRig(t)
	runs, err := r.e.workingRuns(ctx, "swe")
	if err != nil {
		t.Fatal(err)
	}
	const did = "An issue you are assigned to was CLOSED."
	for name, body := range map[string]string{"with no words": "", "with words": "the old description"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ev := events.New(types.ExternalNotification{NotificationSource: worklet.Source, SourceEventType: "status",
				Sender: "boss", Body: body, Addressed: true,
				Happened: notify.Happening(did, types.NotificationFact{Label: "Issue", Value: "ENG-7"}),
				Metadata: map[string]string{worklet.MetaTaskID: "t-7", worklet.MetaTaskKey: "ENG-7"},
				Writer:   &types.NotificationWriter{Kind: iam.ActorHuman, Seat: "boss"}}, events.TraceContext{})
			in := r.e.workIntake(ctx, r.e.Company(), "swe", []*events.Event{ev}, runs)
			token := provenance.NewBoundary()
			msg := prompts.BuildIntake(token, in)
			for _, want := range []string{did + "\n- Issue: \"ENG-7\"\n", "Done by ", "a person who leads the seat.",
				"It is about work item ENG-7."} {
				if !strings.Contains(msg, want) {
					t.Errorf("the intake is not told %q:\n%s", want, msg)
				}
			}
			newWork, _, _ := strings.Cut(msg, "\n## What the seat is working on")
			fences := provenance.Fences(newWork, token)
			if body == "" && len(fences) != 0 ||
				body != "" && (len(fences) != 1 || !strings.Contains(fences[0], body)) {
				t.Errorf("the words %q are shown in the fences %q", body, fences)
			}
		})
	}
}

// A BUDGET THAT COULD NOT BE READ IS SAID SO, NEVER TAKEN AS NONE.
//
// Mutation: drop the scope whose counter failed, and the seat is told nothing
// caps it.
func TestABudgetThatCouldNotBeReadIsSaidSo(t *testing.T) {
	t.Parallel()
	r, _, _ := intakeRig(t)
	company := r.e.Company()
	company.Org.AgentSeatByHandle("swe").TokenBudget = org.TokenCeilings{period.Day: 1000}
	r.e.backends.Fleet = unreachableFleet{r.e.backends.Fleet}
	if out, unread := r.e.intakeBudgets(t.Context(), company, "swe", time.Now()); len(out) != 0 || !unread {
		t.Errorf("a counter that could not be read gave %+v (unread %v), want none and unread", out, unread)
	}
}

// A PLAN'S LIMITS ARE TOLD AS THEY STAND NOW: a window past its reset has turned
// over and its use is unknown, one the sign-in sits out is reached whatever its
// last reading said, and one nobody ever read is told by the sit-out alone.
//
// Mutation: hand a reading on as it was read, leave the sit-outs out, or tell
// which window one is by the model it holds alone, and this goes red.
func TestAPlansLimitsAreToldAsTheyStandNow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	used := 0.5
	state := harness.PlanState{
		Limits: []harness.Limit{
			{LimitReading: llm.LimitReading{Window: llm.LimitSession, Hours: 5, State: llm.LimitReached, Used: &used,
				ResetsAt: now.Add(-time.Minute)}, Seen: now.Add(-time.Hour)},
			{LimitReading: llm.LimitReading{Window: llm.LimitWeekly, State: llm.LimitOK, Used: &used,
				ResetsAt: now.Add(26 * time.Hour)}, Seen: now.Add(-3 * time.Minute)},
			{LimitReading: llm.LimitReading{Window: llm.LimitModel, Model: "overage included", State: llm.LimitOK},
				Seen: now.Add(-2 * time.Minute)},
		},
		SittingOut: []harness.SitOut{
			{Window: llm.LimitWeekly, Until: now.Add(time.Hour)},
			{Window: llm.LimitModel, Model: "opus", Until: now.Add(90 * time.Minute), Since: now.Add(-time.Minute)},
			{Window: llm.LimitModel, Model: "claude-fable-5-2", Of: "overage included", Until: now.Add(time.Hour)},
		},
	}
	got := intakeLimits(state, now)
	if len(got) != 4 {
		t.Fatalf("the plan's limits are %+v, want its three readings and the one sit-out none of them names", got)
	}
	if f := got[2]; !f.Reached || f.Model != "overage included" || f.Seen != "2m" {
		t.Errorf("the window a sit-out's report named reads %+v, want that reading, reached", f)
	}
	if s := got[0]; s.Reached || s.Used != nil || s.Left != "" || s.Hours != 5 || s.Seen != "1h" {
		t.Errorf("a window past its reset reads %+v, want not reached, its use unknown", s)
	}
	if w := got[1]; !w.Reached || w.Left != "1d 2h" || w.Seen != "3m" {
		t.Errorf("a window the sign-in sits out reads %+v, want reached, turning over in 1d 2h", w)
	}
	if m := got[3]; !m.Reached || m.Model != "opus" || m.Left != "1h 30m" || m.Seen != "1m" {
		t.Errorf("a sit-out no reading names reads %+v, want opus's, reached, for 1h 30m", m)
	}
}

// A SEAT IS ASKED AT MOST [maxIntakeAsks] TIMES BESIDE THE SAME RUNS, and the
// rest wait unasked until the runs change, when it is asked again.
//
// Mutation: drop the bound, or leave the count standing when the runs change,
// and this goes red.
func TestASeatIsAskedABoundedNumberOfTimesBesideTheSameRuns(t *testing.T) {
	t.Parallel()
	var m intakeMemo
	working := []string{"run-1"}
	for i := range maxIntakeAsks {
		id := "w" + strconv.Itoa(i)
		if step := m.next("swe", []string{id}, "chat:"+id, working); step != intakeAsk {
			t.Fatalf("message %d met step %d, want asked", i, step)
		}
		m.wait("swe", []string{id}, "chat:"+id, working)
	}
	if step := m.next("swe", []string{"late"}, "chat:late", working); step != intakeSpent {
		t.Fatalf("the message past the bound met step %d, want waiting unasked", step)
	}
	if step := m.next("swe", []string{"late"}, "chat:late", working); step != intakeUnchanged {
		t.Errorf("handed back beside the same runs it met step %d, want waiting as it did", step)
	}
	if step := m.next("other", []string{"o"}, "chat:o", working); step != intakeAsk {
		t.Errorf("another seat's message met step %d, want asked", step)
	}
	if step := m.next("swe", []string{"late"}, "chat:late", []string{"run-1", "run-2"}); step != intakeAsk {
		t.Errorf("once the runs changed it met step %d, want asked", step)
	}
	if step := m.next("swe", []string{"late"}, "chat:late", []string{"run-2"}); step != intakeDue {
		t.Errorf("once the run it came to stopped it met step %d, want due", step)
	}
	for i := range maxIntakeAsks {
		if !m.asks("swe", []string{"run-2"}) {
			t.Fatalf("due work and a meet's calls were asked about %d times beside one run, want %d", i, maxIntakeAsks)
		}
	}
	if m.asks("swe", []string{"run-2"}) {
		t.Error("the seat may be asked past the bound of work that waits no longer, or of a meet's call")
	}
}

// WHAT A SEAT DECIDED IS FORGOTTEN AS THE MAIL IS GONE AND AS THE SEAT IS LET GO,
// so mail back at another node is weighed anew, and none dealt with keeps its
// conversation's next message back. Waiting mail is held behind an older one of its
// writer's alone, or two would hold each other. Mail let start, or taken by a run,
// holds nothing back: the first is not weighed again, and the second, once handed
// back, waits again at once, past no run it was not first weighed beside.
//
// Mutation: keep mail that is gone or a released seat's, hold the next message
// behind one let start or taken or behind any other of its conversation, or let it
// past one handed back.
func TestWhatASeatDecidedIsForgottenAsItsMailIsGone(t *testing.T) {
	t.Parallel()
	var m intakeMemo
	working := []string{"run-1"}
	m.next("swe", []string{"w1"}, "chat:C1", working)
	m.wait("swe", []string{"w1"}, "chat:C1", working)
	if step := m.next("swe", []string{"w2"}, "chat:C1", working); step != intakeRegroup {
		t.Fatalf("the conversation's next message met step %d, want regrouped with the waiting one", step)
	}
	if step := m.next("swe", []string{"w2"}, "chat:C1", working); step != intakeUnchanged {
		t.Fatalf("handed back without the waiting one it met step %d, want waiting behind it, never asked about "+
			"alone nor regrouped again", step)
	}
	if step := m.next("swe", []string{"w1", "w2"}, "chat:C1", working); step != intakeAsk {
		t.Fatalf("handed back together they met step %d, want asked", step)
	}
	if step := m.next("swe", []string{"w1"}, "chat:C1", []string{"run-1", "run-2"}); step != intakeAsk {
		t.Fatalf("the older one handed back alone met step %d, want asked, not held behind the newer", step)
	}
	if got := m.waiting(); !slices.Equal(got, []string{"swe"}) {
		t.Errorf("the seats with waiting mail are %v, want swe", got)
	}
	m.forget("swe", []string{"w1", "w2"})
	if got := m.waiting(); len(got) != 0 {
		t.Errorf("the seats with waiting mail are %v once it settled, want none", got)
	}
	if step := m.next("swe", []string{"w3"}, "chat:C1", working); step != intakeAsk {
		t.Errorf("the conversation's next message met step %d, want asked alone", step)
	}
	m.wait("swe", []string{"w3"}, "chat:C1", working)
	m.start("swe", []string{"w3"})
	if got := m.waiting(); len(got) != 0 {
		t.Errorf("the seats with waiting mail are %v once it was let start, want none", got)
	}
	if step := m.next("swe", []string{"w4"}, "chat:C1", working); step != intakeAsk {
		t.Errorf("behind a message let start the next one met step %d, want asked", step)
	}
	if step := m.next("swe", []string{"w3"}, "chat:C1", working); step != intakeStarted {
		t.Errorf("a message let start that came back met step %d, want started unasked", step)
	}
	m.wait("swe", []string{"w4"}, "chat:C1", working)
	m.take("swe", []string{"w4"}, "run-1")
	if step := m.next("swe", []string{"w5"}, "chat:C1", working); step != intakeAsk {
		t.Errorf("behind a message a run took the next one met step %d, want asked", step)
	}
	m.handBack("swe", []string{"w4"})
	if step := m.next("swe", []string{"w5"}, "chat:C1", working); step != intakeUnchanged {
		t.Errorf("behind a message its run just handed back the next one met step %d, want waiting behind it", step)
	}
	m.take("swe", []string{"w4"}, "run-1")
	if step := m.next("swe", []string{"w4"}, "chat:C1", working); step != intakeAsk {
		t.Errorf("back beside the run it was weighed beside it met step %d, want asked again", step)
	}
	if step := m.next("swe", []string{"w5"}, "chat:C1", working); step != intakeUnchanged {
		t.Errorf("behind a message a run gave up unsaid the next one met step %d, want waiting behind it", step)
	}
	m.take("swe", []string{"w4"}, "run-1")
	if step := m.next("swe", []string{"w4"}, "chat:C1", []string{"run-2"}); step != intakeDue {
		t.Errorf("back past the run it was weighed beside it met step %d, want waiting no longer", step)
	}
	m.forgetSeat("swe")
	if step := m.next("swe", []string{"w3"}, "chat:C1", working); step != intakeAsk {
		t.Errorf("a seat taken again met step %d, want its mail weighed anew", step)
	}

	r, _, _ := intakeRig(t, intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst))
	for i, end := range []struct {
		how string
		of  func(ev *events.Event)
	}{
		{"it is gone", func(ev *events.Event) { r.e.deliveryGone(t.Context(), "swe", []*events.Event{ev}) }},
		{"a run took it", func(ev *events.Event) {
			r.e.tookOver(t.Context(), "swe", tookWakes{turn: "run-1", as: chatlet.TakenJoined,
				wakes: []steer.Wake{{ID: ev.ID.String(), Triggers: []string{ev.ID.String()}}}})
		}},
		{"the node let swe go", func(*events.Event) { r.e.releaseSeat(t.Context(), placement.Seat{Handle: "swe"}) }},
	} {
		ev := r.post(t, "ceo", "chat:C"+strconv.Itoa(i+2), "what is the build status", uint64(i+7))
		if got := r.e.intakes.waiting(); !slices.Equal(got, []string{"swe"}) {
			t.Fatalf("the seats with waiting mail are %v, want swe", got)
		}
		end.of(ev)
		if got := r.e.intakes.waiting(); len(got) != 0 {
			t.Errorf("the seats with waiting mail are %v once %s, want none", got, end.how)
		}
	}
}
