package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// New work a seat that decides what it takes on gives to a run of its own
// ([intakeSameWork], [Engine.giveTo]).

// sameWorkRig is [intakeRig] with a second working run, run-2, for boss, whose engine
// hears of what its runs read and hand back, as a node's does.
func sameWorkRig(t *testing.T, decides ...intakeDecision) (*routerRig, *sandbox.Coordinator, func() [][]string) {
	t.Helper()
	var runs []llmtest.Run
	for _, d := range decides {
		runs = append(runs, intakeRun(d))
	}
	r, coordinator, ran := intakeRig(t, runs...)
	r.runs.telling(r.e.tookOver)
	anotherRun(t, r, coordinator, "run-2", "boss", "chat:C5")
	return r, coordinator, ran
}

// handed is the id of each wake turn's record holds that its seat gave it, and of each
// it holds by anything the wake names.
func handed(t *testing.T, r *routerRig, turn string) (given, named []string) {
	t.Helper()
	for _, w := range r.wakesOn(t, turn) {
		if w.Given {
			given = append(given, w.ID)
		} else {
			named = append(named, w.ID)
		}
	}
	return given, named
}

// startedOn fails unless the turns ran started are, in order, on each of want.
func startedOn(t *testing.T, when string, ran func() [][]string, want ...*events.Event) {
	t.Helper()
	var ids [][]string
	for _, ev := range want {
		ids = append(ids, []string{ev.ID.String()})
	}
	if got := ran(); !slices.EqualFunc(got, ids, slices.Equal[[]string]) {
		t.Fatalf("%s, turns ran on %v, want %v", when, got, ids)
	}
}

// NEW WORK A SEAT SAYS A RUN OF ITS IS ON IS THAT RUN'S FROM THEN ON. Its message is
// filed on the run named, said to be the seat's gift, and waits aside behind it, its
// writer told so, with no turn started. So is what follows in the conversation,
// whoever writes it, with nothing asked; another conversation's is put to the seat as
// before. As the run leaves, what it read is not worked again and what it did not is.
//
// Mutation: start a turn for it, file it on another run, put what follows to the seat,
// or give the run every conversation, and this goes red.
func TestNewWorkASeatGivesToARunIsThatRuns(t *testing.T) {
	t.Parallel()
	r, coordinator, ran := sameWorkRig(t, "run_2", intakeNow)
	first := r.post(t, "ceo", "chat:C2", "the sign-in page still breaks", 7)
	startedOn(t, "given to a run", ran)
	if told := toldOf(r, first); told != asideRunLine {
		t.Errorf("the writer was told %q, want %q", told, asideRunLine)
	}
	if read := readBy(t, r, "run-2"); !strings.Contains(read, "the sign-in page still breaks") ||
		!strings.Contains(read, "This seat judged it part of what this run is doing") {
		t.Errorf("the run was handed %q, want the message and that its seat gave it", read)
	}
	next := r.post(t, "lead", "chat:C2", "on staging too", 8)
	if given, named := handed(t, r, "run-2"); !slices.Equal(given, []string{first.ID.String()}) ||
		!slices.Equal(named, []string{next.ID.String()}) || len(r.filed(t)) != 0 {
		t.Fatalf("run-2 was given %v and holds %v by what they name, and run-1 holds %v; want the first given, the "+
			"next as a message of a conversation the run reads, and none", given, named, r.filed(t))
	}
	if asked := len(r.model.Seen()); asked != 1 {
		t.Errorf("the seat was asked %d times, want once: what follows is the run's", asked)
	}
	apart := r.post(t, "ceo", "chat:C3", "book the offsite", 9)
	startedOn(t, "with another conversation's message", ran, apart)

	parks(t, r, coordinator, "run-2")
	startedOn(t, "once the run left", ran, apart, next)
}

// WHAT A SEAT GAVE A RUN IS THE RUN'S BEFORE IT READS A WORD OF IT, AND AFTER A
// RESTART: the conversation's next message is filed beside the first, given too, by
// this node's memory, and by the run's record where a restart or a move of the seat
// left none.
//
// Mutation: keep a gift in memory alone, or only from the run's first read, and the
// next message is put to the seat.
func TestWhatASeatGaveARunOutlivesARestart(t *testing.T) {
	t.Parallel()
	for name, restarts := range map[string]bool{"in one process": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _, ran := sameWorkRig(t, "run_2")
			first := r.post(t, "ceo", "chat:C2", "the sign-in page still breaks", 7)
			if restarts {
				r.e.wakeRouters.routes = nil
				r.e.intakes.forgetSeat("swe")
			}
			next := r.post(t, "lead", "chat:C2", "on staging too", 8)
			if given, named := handed(t, r, "run-2"); len(named) != 0 ||
				!slices.Equal(given, []string{first.ID.String(), next.ID.String()}) {
				t.Errorf("run-2 was given %v and holds %v besides, want both messages given", given, named)
			}
			startedOn(t, "with both given", ran)
			if asked := len(r.model.Seen()); asked != 1 {
				t.Errorf("the seat was asked %d times, want once", asked)
			}
		})
	}
}

// A MESSAGE ITS RUN HANDS BACK IS PUT TO THE SEAT AGAIN AT ONCE, though the run works
// on: only the seat's word had made it the run's. The run is not offered it again, and
// the seat is told it gave the conversation back; the other run may be given it, and
// what follows then goes there. A message of the run's own conversation, handed back,
// waits for that run to leave.
//
// Mutation: leave a handed-back gift waiting on its run, offer it to that run again, or
// route what follows to the run that gave it back, and this goes red.
func TestAGivenMessageItsRunHandsBackIsPutToTheSeatAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator, ran := sameWorkRig(t, "run_1", "run_1", intakeNow)
	first := r.post(t, "ceo", "chat:C2", "the sign-in page still breaks", 7)
	id := first.ID.String()
	readBy(t, r, "run-1")
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{id}); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	if offered := answersOffered(r); len(offered) != 2 ||
		!slices.Equal(offered[0], []string{"now", "finish_first", "save_usage", "run_1", "run_2"}) ||
		!slices.Equal(offered[1], []string{"now", "finish_first", "save_usage", "run_1"}) {
		t.Fatalf("the seat was offered %q, want both runs, then the one that did not hand it back", offered)
	}
	again := decisionsAsked(r)[1]
	if gave, named, _ := strings.Cut(again, "- run_1, a run "); !strings.Contains(gave,
		"which was handed a message of the new work's conversation and gave it back") ||
		!strings.Contains(named, "the work of run-2") {
		t.Errorf("the seat is not told which run gave it back, or offered that one:\n%s", again)
	}
	if given, _ := handed(t, r, "run-2"); !slices.Equal(given, []string{id}) {
		t.Fatalf("run-2 was given %v, want what run-1 handed back", given)
	}
	next := r.post(t, "ceo", "chat:C2", "on staging too", 8)
	if given, _ := handed(t, r, "run-2"); !slices.Equal(given, []string{id, next.ID.String()}) {
		t.Errorf("run-2 was given %v, want what follows too", given)
	}
	startedOn(t, "with everything given to a run", ran)

	own := r.post(t, "lead", "chat:C1", "and bump the version", 9)
	readBy(t, r, "run-1")
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{own.ID.String()}); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	startedOn(t, "once run-1 handed back a message of its own conversation", ran)
	parks(t, r, coordinator, "run-1")
	startedOn(t, "once run-1 left", ran, own)
	if asked := len(r.model.Seen()); asked != 3 {
		t.Errorf("the seat was asked %d times, want a third as run-1 left, of what had waited for it", asked)
	}
}

// WORK GIVEN TO A RUN THAT HAS LEFT IS PUT TO THE SEAT AGAIN, without that run, before
// anything of it starts: the run stopped working as the seat decided. With none left
// working it starts, asked about no more.
//
// Mutation: start it as the seat's `now` does, set it aside behind a run that has gone,
// or offer that run again, and this goes red.
func TestWorkGivenToARunThatHasLeftIsPutToTheSeatAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		leave   []string
		offered [][]string
	}{
		"another works": {[]string{"run-2"}, [][]string{{"now", "finish_first", "save_usage", "run_1", "run_2"},
			{"now", "finish_first", "save_usage", "run_1"}}},
		"none works": {[]string{"run-1", "run-2"}, [][]string{{"now", "finish_first", "save_usage", "run_1",
			"run_2"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, coordinator, ran := sameWorkRig(t, "run_2", intakeNow)
			asked := 0
			r.model.Before = func(string) {
				if asked++; asked == 1 {
					for _, turn := range tc.leave {
						parks(t, r, coordinator, turn)
					}
				}
			}
			ev := r.post(t, "ceo", "chat:C2", "the sign-in page still breaks", 7)
			startedOn(t, "its run gone", ran, ev)
			if offered := answersOffered(r); !slices.EqualFunc(offered, tc.offered, slices.Equal[[]string]) {
				t.Errorf("the seat was offered %q, want %q", offered, tc.offered)
			}
		})
	}
}

// WORK THAT WAITS NO LONGER STARTS OR IS A RUN'S. Every run it came to has stopped, and
// one that began since works: the seat is offered that run beside starting it, and no
// way to put it off. It starts unasked where no run takes it: the one at work has its
// ending decided, or the seat was asked as often as it may be beside it. It starts too
// where nobody decides, however many runs work.
//
// Mutation: start it unasked though a run may have it, offer to put it off, or put it
// off past the bound or undecided, and this goes red.
func TestWorkThatWaitsNoLongerStartsOrIsARuns(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		decides intakeDecision
		meets   func(*testing.T, *routerRig)
		beside  bool
		offered []string
		given   bool
	}{
		"the seat gives it to the run":   {decides: "run_1", offered: []string{"now", "run_1"}, given: true},
		"the seat starts it":             {decides: intakeNow, offered: []string{"now", "run_1"}},
		"nobody decides beside two runs": {beside: true, offered: []string{"now", "run_1", "run_2"}},
		"the run's ending is decided": {decides: "run_1", meets: func(t *testing.T, r *routerRig) {
			if _, decided, err := r.store.DecideEnding(t.Context(), "run-2", sandbox.Decision{License: sandbox.License{
				WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !decided {
				t.Fatalf("decide run-2's ending: %v, %v", decided, err)
			}
		}},
		"the seat was asked as often as it may be": {decides: "run_1", meets: func(_ *testing.T, r *routerRig) {
			for r.e.intakes.asks("swe", []string{"run-2"}) {
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			second := llmtest.Run{Err: errors.New("the harness failed")}
			if tc.decides != "" {
				second = intakeRun(tc.decides)
			}
			r, coordinator, ran := intakeRig(t, intakeRun(intakeFinishFirst), second)
			r.runs.telling(r.e.tookOver)
			ev := r.post(t, "ceo", "chat:C2", "the sign-in page still breaks", 7)
			anotherRun(t, r, coordinator, "run-2", "boss", "chat:C5")
			if tc.beside {
				anotherRun(t, r, coordinator, "run-3", "boss", "chat:C6")
			}
			if tc.meets != nil {
				tc.meets(t, r)
			}
			runLeaves(t, r, coordinator)
			if offered := answersOffered(r); tc.offered == nil && len(offered) != 1 ||
				tc.offered != nil && (len(offered) != 2 || !slices.Equal(offered[1], tc.offered)) {
				t.Errorf("the seat was offered %q, want %q once it waits no longer", offered, tc.offered)
			}
			given, _ := handed(t, r, "run-2")
			if tc.given {
				startedOn(t, "given to the run at work", ran)
			} else {
				startedOn(t, "waiting no longer", ran, ev)
			}
			if tc.given != slices.Equal(given, []string{ev.ID.String()}) {
				t.Errorf("run-2 was given %v, want the message: %v", given, tc.given)
			}
		})
	}
}

// A RUN IS OFFERED ONLY WORK IT WOULD TAKE: none once its ending is decided, none of a
// conversation its record says it handed a message of back, which no restart forgets,
// and none its seat gave it before, so asking again comes to an end.
//
// Mutation: drop any one of the three, and the run is offered it.
func TestARunIsOfferedOnlyWorkItWouldTake(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		meets func(*testing.T, *routerRig)
		want  intakeTaker
	}{
		"it works": {func(*testing.T, *routerRig) {}, intakeTaker{takes: true}},
		"its ending is decided": {func(t *testing.T, r *routerRig) {
			if _, decided, err := r.store.DecideEnding(t.Context(), "run-1", sandbox.Decision{License: sandbox.License{
				WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !decided {
				t.Fatalf("decide run-1's ending: %v, %v", decided, err)
			}
		}, intakeTaker{}},
		"it handed a message of it back": {func(t *testing.T, r *routerRig) {
			wake := steer.Wake{ID: "w1", Triggers: []string{"w1"}, Conversation: "chat:C2", Text: "words"}
			if err := r.runs.fileWake(t.Context(), "run-1", r.job, wake); err != nil {
				t.Fatalf("fileWake: %v", err)
			}
			readBy(t, r, "run-1")
			if err := r.runs.handBack(t.Context(), "run-1", r.job, []string{"w1"}); err != nil {
				t.Fatalf("handBack: %v", err)
			}
		}, intakeTaker{handedBack: true}},
		"its seat gave it that before": {func(_ *testing.T, r *routerRig) {
			r.e.giveTo("swe", "run-1", []string{"chat:C2"})
		}, intakeTaker{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRouterRig(t)
			tc.meets(t, r)
			runs := []sandbox.PendingRun{mustRow(t, r.store, "run-1")}
			evs := []*events.Event{messageIn("ceo", "chat:C2", "and the logo", 7, true)}
			if got := r.e.takersOf("swe", runs, []string{"chat:C2"}, evs); !slices.Equal(got, []intakeTaker{tc.want}) {
				t.Errorf("of chat:C2 run-1 is offered as %+v, want %+v", got, tc.want)
			}
			if got := r.e.takersOf("swe", runs, nil, evs); !slices.Equal(got, []intakeTaker{{}}) {
				t.Errorf("of work no run can be handed run-1 is offered as %+v, want not at all", got)
			}
		})
	}
}

// ONLY WHAT A RUN CAN BE HANDED IS OFFERED TO ONE: never a schedule's task, nor an event
// its source does not state, which a run would not learn what happened from; nor a
// message a run parked on a person keeps, unread, on its record, which no other run is
// handed, nor what came with it. The seat decides each as before.
//
// Mutation: offer every new work to the runs, and the seat gives one work that nothing
// hands it, which then waits for a run that never hears of it.
func TestOnlyWhatARunCanBeHandedIsOfferedToOne(t *testing.T) {
	t.Parallel()
	alone := []string{"now", "finish_first", "save_usage"}
	for name, ev := range map[string]*events.Event{
		"a schedule's task": events.New(types.TaskAssigned{Description: "post the standup", Schedule: "standup"},
			events.TraceContext{}),
		"an event its source does not state": func() *events.Event {
			ev := events.New(types.ExternalNotification{NotificationSource: "other", SourceEventType: "status",
				Body: "it moved", Addressed: true}, events.TraceContext{})
			ev.Payload = map[string]any{notify.ConversationField: "chat:C2", notify.PartitionField: "chat:C2"}
			return ev
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _, ran := sameWorkRig(t, intakeNow)
			if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
				t.Fatal(err)
			}
			if offered := answersOffered(r); len(offered) != 1 || !slices.Equal(offered[0], alone) {
				t.Errorf("the seat was offered %q, want %q", offered, alone)
			}
			startedOn(t, "started by the seat", ran, ev)
		})
	}
	t.Run("a message a parked run keeps", func(t *testing.T) {
		t.Parallel()
		r, coordinator, ran := sameWorkRig(t, "run_1", intakeNow)
		ev := r.post(t, "ceo", "chat:C2", "the sign-in page still breaks", 7)
		parks(t, r, coordinator, "run-1")
		if offered := answersOffered(r); len(offered) != 2 || !slices.Equal(offered[1], alone) {
			t.Errorf("the seat was offered %q, want %q of what run-1 parked with", offered, alone)
		}
		listed, err := r.e.listedRuns(t.Context(), "swe")
		if with := r.e.givable("swe", listed, []*events.Event{ev, personsMessage("chat:C3")}); err != nil || len(with) != 0 {
			t.Errorf("beside a message run-1 parked with, %v may be given to a run (%v), want nothing", with, err)
		}
		startedOn(t, "its run parked", ran, ev)
	})
}

// A GIFT REACHES ITS RUN THOUGH THE ROUTER FOUND IT TO BE ABOUT NO RUN: it reads the
// same inbox beside the dispatcher, and decides a message once per job.
//
// Mutation: skip a run for every message once decided for its job, and the message waits
// aside behind a run that is never handed it.
func TestAGiftReachesItsRunThoughTheRouterLeftItQueued(t *testing.T) {
	t.Parallel()
	r, _, ran := sameWorkRig(t, "run_2")
	ev := personsMessage("chat:C2")
	// AS THE ROUTER LEAVES IT, having read the inbox while the seat decides.
	r.model.Before = func(string) {
		route := r.e.seatRoute("swe")
		route.mu.Lock()
		defer route.mu.Unlock()
		for _, turn := range []string{"run-1", "run-2"} {
			route.memo.mark(mustRow(t, r.store, turn).LaunchID, ev.ID.String())
		}
	}
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	if given, _ := handed(t, r, "run-2"); !slices.Equal(given, []string{ev.ID.String()}) {
		t.Errorf("run-2 was given %v, want the message the router had left to the dispatcher", given)
	}
	startedOn(t, "given to a run", ran)
}

// A GIFT REACHES ITS RUN THOUGH THE SEAT FILLED UP AS IT DECIDED, where the router hands
// a run its mail and no dispatcher does: the message is filed as the seat's gift, before
// any record says the conversation is the run's.
//
// Mutation: have the router read a run's gifts off its record alone, and the message
// is said to be about none of the seat's work.
func TestTheRouterHandsARunWhatItsSeatGaveIt(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	r.e.giveTo("swe", "run-1", []string{"chat:C2"})
	ev := r.post(t, "ceo", "chat:C2", "the sign-in page still breaks", 7)
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, r.e.seatRoute("swe"))
	if given, named := handed(t, r, "run-1"); !slices.Equal(given, []string{ev.ID.String()}) || len(named) != 0 {
		t.Errorf("run-1 was given %v and holds %v besides, want the message given", given, named)
	}
}

// WHAT A SEAT GAVE ITS RUNS IS FORGOTTEN AS EACH LEAVES, and is only ever one run's: the
// last it was given to has it, less what that run handed a message of back, and one a
// run was given before says so for as long as that run is listed.
//
// Mutation: keep a gift past its run, hand a conversation to every run it was given to,
// or to one that gave it back, and this goes red.
func TestAGiftIsOneRunsAndForgottenAsItLeaves(t *testing.T) {
	t.Parallel()
	memo := newRouteMemo()
	one, two := sandbox.PendingRun{TurnID: "run-1"}, sandbox.PendingRun{TurnID: "run-2"}
	given := func(gaveBack ...string) (string, string) {
		work := map[string]runWork{"run-1": {}, "run-2": {gaveBack: gaveBack}}
		memo.addGiven(work)
		return strings.Join(work["run-1"].given, " "), strings.Join(work["run-2"].given, " ")
	}
	memo.give("chat:C2", "run-1")
	if a, b := given(); a != "chat:C2" || b != "" {
		t.Errorf("run-1 has %q and run-2 %q, want run-1 its gift", a, b)
	}
	memo.give("chat:C2", "run-2")
	memo.give("chat:C3", "run-2")
	if a, b := given(); a != "" || !slices.Equal(slices.Sorted(strings.FieldsSeq(b)), []string{"chat:C2", "chat:C3"}) {
		t.Errorf("run-1 has %q and run-2 %q, want both run-2's", a, b)
	}
	if a, b := given("chat:C2"); a != "" || b != "chat:C3" {
		t.Errorf("run-1 has %q and run-2, which handed one back, %q, want the other alone", a, b)
	}
	if !memo.gave("run-1", []string{"chat:C9", "chat:C2"}) || memo.gave("run-1", []string{"chat:C3"}) {
		t.Error("run-1 was given chat:C2 alone, and the memory says otherwise")
	}
	memo.prune([]sandbox.PendingRun{one, two})
	if len(memo.given["chat:C2"]) != 2 {
		t.Errorf("chat:C2 was given to %v, want both while both are listed", memo.given["chat:C2"])
	}
	memo.prune([]sandbox.PendingRun{one})
	if a, b := given(); a != "chat:C2" || b != "" || len(memo.given) != 1 {
		t.Errorf("once run-2 left, run-1 has %q and run-2 %q of %v, want nothing kept of run-2", a, b, memo.given)
	}
}

// A SEAT AT `fixed` IS ASKED NOTHING, SO IT GIVES NOTHING: what names nothing of its
// runs starts beside them.
//
// Mutation: offer the runs of a seat that does not decide.
func TestASeatThatDoesNotDecideGivesNothing(t *testing.T) {
	t.Parallel()
	r, _, ran := sameWorkRig(t, "run_1")
	setConcurrency(r, org.ConcurrencyFixed)
	ev := r.post(t, "ceo", "chat:C2", "the sign-in page still breaks", 7)
	startedOn(t, "at fixed", ran, ev)
	if asked := len(r.model.Seen()); asked != 0 {
		t.Errorf("the seat was asked %d times", asked)
	}
}

// A GIFT ON A RECORD IS WHAT WAITS FOR THE JOB THE RUN WORKS AS: once read it is a
// conversation the run serves. What the run handed back is said apart, whichever way it
// came.
//
// Mutation: count a message once read, or filed for a job before, as a gift still
// waiting, or read no hand-back.
func TestAGiftOnARecordIsWhatWaitsForTheRunningJob(t *testing.T) {
	t.Parallel()
	ctx := context.WithoutCancel(t.Context())
	r := newRouterRig(t)
	file := func(id, conversation string, given bool) {
		t.Helper()
		if err := r.runs.fileWake(ctx, "run-1", r.job, steer.Wake{ID: id, Triggers: []string{id},
			Conversation: conversation, Text: "words", Given: given}); err != nil {
			t.Fatalf("fileWake: %v", err)
		}
	}
	file("w1", "chat:C2", true)
	file("w2", "chat:C1", false)
	run := mustRow(t, r.store, "run-1")
	if given, back := r.runs.given(run); !slices.Equal(given, []string{"chat:C2"}) || len(back) != 0 {
		t.Errorf("the record says %v were given and %v handed back, want chat:C2 and none", given, back)
	}
	other := run
	other.LaunchID = "job-2"
	if given, _ := r.runs.given(other); len(given) != 0 {
		t.Errorf("the record of a run on its next job says %v were given, want none left waiting", given)
	}
	readBy(t, r, "run-1")
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{"w2"}); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	run = mustRow(t, r.store, "run-1")
	if given, back := r.runs.given(run); len(given) != 0 || !slices.Equal(back, []string{"chat:C1"}) {
		t.Errorf("both read and the second handed back, the record says %v were given and %v handed back, want none "+
			"and chat:C1", given, back)
	}
}
