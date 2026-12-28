package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// routedCounts counts what r's router decides from here on, by outcome and
// rule, as the operator's counter does.
func (r *routerRig) routedCounts(t *testing.T) func() map[string]uint64 {
	t.Helper()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	r.e.metrics = rec
	return func() map[string]uint64 {
		out := map[string]uint64{}
		for _, s := range rec.Read() {
			if s.Name == metrics.SeatWakesRouted {
				out[s.Attrs["outcome"]+"/"+s.Attrs["rule"]] += s.Total
			}
		}
		return out
	}
}

// foldHold and liftHold are the company's hold as this node learns of it.
func foldHold(ctx context.Context, e *Engine) {
	e.adoptCompanyHold(ctx, &coord.OperatorHold{Reason: coord.NoticeMaintenance, Since: time.Now()})
}

func liftHold(ctx context.Context, e *Engine) { e.adoptCompanyHold(ctx, nil) }

// A HELD SEAT'S RUN IS HANDED NOTHING UNTIL THE LIFT, THEN ALL OF IT IN ORDER.
// While a person has the seat paused, while the company is held, and while this
// node has not read which stands, what everybody writes about the run's work
// stays on the inbox, counted `paused` once each however often it is read; the
// lift nudges the seat's router, which hands the run every message, the oldest
// first.
//
// Mutation: hand a held seat's run its mail, mark a held message decided, or
// leave a lift to the backstop, and a case goes red.
func TestAHeldSeatsRunIsHandedNothingUntilTheLift(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		hold, lift func(context.Context, *Engine)
	}{
		"a paused seat":  {func(ctx context.Context, e *Engine) { foldPause(ctx, e, false) }, foldResume},
		"a held company": {foldHold, liftHold},
		"pauses unread": {func(_ context.Context, e *Engine) { e.pauses.known = false },
			func(ctx context.Context, e *Engine) { e.adoptSeatPauses(ctx, map[uuid.UUID]coord.SeatPause{}) }},
		"the company's hold unread": {func(_ context.Context, e *Engine) { e.hold.known = false }, liftHold},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newChartRig(t)
			counts := r.routedCounts(t)
			tc.hold(ctx, r.e)
			var want []string
			for i, writer := range []string{"ceo", "lead", "boss"} {
				want = append(want, r.post(t, writer, "chat:C1", "and mind the EU region", uint64(7+i)).ID.String())
			}
			route := newSeatRoute()
			r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
			r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
			if got := r.filed(t); len(got) != 0 {
				t.Fatalf("a held seat's run was handed %v, want nothing until the lift", got)
			}
			if got, want := counts(), (map[string]uint64{"left_queued/paused": 3}); !maps.Equal(got, want) {
				t.Errorf("counted %v while it was held, want each message once, %v", got, want)
			}
			tc.lift(ctx, r.e)
			r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
			if got := r.filed(t); !slices.Equal(got, want) {
				t.Errorf("after the lift the run's record holds %v, want %v in that order", got, want)
			}
		})
	}
}

// A LIFT HANDS THE RUN ITS MAIL AT ONCE, not at the router's next backstop: a
// router that has read the held inbox and waits is woken by the resume.
//
// Mutation: drop nudgeRouters from the resume, and the message waits out the
// backstop, past the test's own deadline.
func TestAResumeWakesTheRouterThatWaits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newChartRig(t)
	counts := r.routedCounts(t)
	foldPause(ctx, r.e, false)
	said := r.post(t, "ceo", "chat:C1", "and mind the EU region", 7)
	r.e.followSeat("swe", true)
	t.Cleanup(r.e.stopRouters)
	waitFor(t, "the router's read of the held inbox", func() bool { return counts()["left_queued/paused"] == 1 })
	foldResume(ctx, r.e)
	waitFor(t, "the message on the run's record", func() bool {
		return slices.Equal(r.filed(t), []string{said.ID.String()})
	})
}

// NOTHING IS LOST WHEN A RUN ENDS WHILE ITS SEAT IS PAUSED. What was written
// about its work waits on the inbox: the run's end starts no turn on the paused
// seat, and after the resume every message runs as a turn of its own.
//
// Mutation: file a held message on the run, or drop it as the run's, and it
// never runs.
func TestAMessageHeldPastItsRunsEndRunsAfterTheResume(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := besideRig(t)
	chartRigFor(t, r)
	foldPause(ctx, r.e, false)
	ran := subscribeBeside(t, r, screensHolds(t))
	said := []string{r.post(t, "ceo", "chat:C1", "and fix the logo", 7).ID.String(),
		r.post(t, "lead", "chat:C1", "and ping me after", 8).ID.String()}
	runLeaves(t, r, coordinator)
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v while the seat was paused", got)
	}
	foldResume(ctx, r.e)
	var after []string
	for _, turnRan := range ran() {
		after = append(after, turnRan...)
	}
	slices.Sort(after)
	slices.Sort(said)
	if !slices.Equal(after, said) {
		t.Errorf("after the resume turns ran on %v, want both messages, %v", after, said)
	}
}

// refusingWakes is a run store whose record takes no wake, for refusal.
type refusingWakes struct {
	sandbox.PendingStore
	refusal error
}

func (s refusingWakes) FileWake(context.Context, string, sandbox.WakeFiling) (sandbox.RunNote, error) {
	return sandbox.RunNote{}, s.refusal
}

// refusingRun is a run store on which turn's record is closed to every wake.
type refusingRun struct {
	sandbox.PendingStore
	turn string
}

func (s refusingRun) FileWake(ctx context.Context, turn string, w sandbox.WakeFiling) (sandbox.RunNote, error) {
	if turn == s.turn {
		return sandbox.RunNote{}, fmt.Errorf("filing: %w", sandbox.ErrWakeClosed)
	}
	return s.PendingStore.FileWake(ctx, turn, w)
}

// ONLY A CAP OR A HOLD KEEPS A WAKE ABOUT ITS WORK FROM A RUN, AND THE COUNTER
// SAYS WHICH: a record that closed, one holding every message it may, a message
// past what one item holds, or a hold. A message the record refused is decided
// for its job, so its delivery runs as a turn of its own; one about other work
// matched no rule.
//
// Mutation: count two reasons under one rule, or ask the record again of what
// it refused, and a case goes red.
func TestOnlyACapOrAHoldKeepsAWakeAboutItsWorkFromARun(t *testing.T) {
	t.Parallel()
	refuses := func(refusal error) func(*testing.T, *routerRig) {
		return func(_ *testing.T, r *routerRig) {
			r.runs.store = refusingWakes{PendingStore: r.store, refusal: fmt.Errorf("filing: %w", refusal)}
		}
	}
	for name, tc := range map[string]struct {
		keeps        func(*testing.T, *routerRig)
		conversation string
		want         string
		decided      bool
	}{
		"nothing":                    {func(*testing.T, *routerRig) {}, "chat:C1", "joined/conversation", true},
		"a record that closed":       {refuses(sandbox.ErrWakeClosed), "chat:C1", "refused/record_closed", true},
		"every item held":            {refuses(sandbox.ErrWakesSpent), "chat:C1", "refused/wakes_spent", true},
		"a message past one item":    {refuses(sandbox.ErrWakeTooLarge), "chat:C1", "refused/wake_too_large", true},
		"a hold":                     {func(t *testing.T, r *routerRig) { foldPause(t.Context(), r.e, false) }, "chat:C1", "left_queued/paused", false},
		"a message about other work": {func(*testing.T, *routerRig) {}, "chat:C2", "left_queued/none", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newChartRig(t)
			counts := r.routedCounts(t)
			tc.keeps(t, r)
			ev := r.post(t, "ceo", tc.conversation, "and mind the EU region", 7)
			route := newSeatRoute()
			for range 2 {
				r.e.routeSeat(t.Context(), "swe", r.subject, r.group, route)
			}
			if got, want := counts(), (map[string]uint64{tc.want: 1}); !maps.Equal(got, want) {
				t.Errorf("counted %v, want %v", got, want)
			}
			if got := route.memo.done(r.job, ev.ID.String()); got != tc.decided {
				t.Errorf("decided for the job %v, want %v", got, tc.decided)
			}
		})
	}
}

// A RUN'S CAP LEAVES THE REST TO TURNS OF THEIR OWN, AND ITS KEPT ROOM TO WHOM IT
// WORKS FOR: of one colleague's message more than a job's record holds for them,
// the record holds every one it may, the oldest first, and the one left is
// counted as the cap's; the requester's and a lead's after it still join, and what
// another run of the seat gave this one, whoever wrote it.
//
// Mutation: drop the newest item for the next message, count the one left as
// matching no rule, or file every writer's into the kept room or none, an
// event's as its writer's, given work by its writer or a meet's among them, and
// this goes red.
func TestAMessagePastARunsCapIsLeftToATurnOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newChartRig(t)
	counts := r.routedCounts(t)
	const holds = (sandbox.MaxJobWakes - sandbox.KeptJobWakes) * sandbox.MaxItemWakes
	var said []*events.Event
	for i := range holds + 1 {
		said = append(said, r.post(t, "ceo", "chat:C1", "ok", uint64(7+i)))
	}
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
	var want []string
	for _, ev := range said[:holds] {
		want = append(want, ev.ID.String())
	}
	if got := r.filed(t); !slices.Equal(got, want) {
		t.Fatalf("the record holds %d messages, want the oldest %d", len(got), holds)
	}
	if got, want := counts(), (map[string]uint64{"joined/conversation": holds, "refused/wakes_spent": 1}); !maps.Equal(got, want) {
		t.Errorf("counted %v, want %v", got, want)
	}
	for i, writer := range []string{"lead", "boss"} {
		ev := r.post(t, writer, "chat:C1", "stop, wrong region", uint64(100+i))
		r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
		if got := r.filed(t); !slices.Contains(got, ev.ID.String()) {
			t.Errorf("%s's message found no room on the run's record behind the colleague's %d", writer, holds)
		}
	}
	// AN EVENT IS NOBODY'S WORDS, whoever caused it: one push can fail ten checks,
	// and the room kept is for what the requester says next.
	// It stays queued, for a turn of its own.
	closed := events.New(types.ExternalNotification{NotificationSource: "worklet", SourceEventType: "status",
		Sender: "lead", Addressed: true, Happened: notify.Happening("An issue you are assigned to was CLOSED."),
		Writer: &types.NotificationWriter{Kind: iam.ActorHuman, Seat: "lead"}}, events.TraceContext{})
	closed.Payload = map[string]any{notify.ConversationField: "chat:C1", notify.PartitionField: "chat:C1"}
	if err := r.q.Publish(t.Context(), r.subject, closed); err != nil {
		t.Fatal(err)
	}
	refused := counts()["refused/wakes_spent"]
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
	if got := r.filed(t); slices.Contains(got, closed.ID.String()) {
		t.Error("the requester's event took room kept for what they say")
	}
	if got := counts()["refused/wakes_spent"]; got <= refused {
		t.Errorf("counted %d refusals after %d, want the event counted as the cap's", got, refused)
	}
	// NOR DOES A MEET'S MESSAGE TAKE THE KEPT ROOM: it is filed in room of its own.
	run := mustRow(t, r.store, "run-1")
	spoken := steer.Wake{ID: "mw-1", By: "ceo", Relation: steer.RelationColleague, Text: "ready"}
	if err := r.runs.fileWake(t.Context(), "run-1", run.LaunchID, spoken); !errors.Is(err, sandbox.ErrWakesSpent) {
		t.Fatalf("a colleague's message past their room = %v, want ErrWakesSpent", err)
	}
	given := steer.Wake{ID: "gw-1", By: "ceo", Relation: steer.RelationColleague, Text: "fix the export", HandedOver: true}
	if err := r.runs.fileWake(t.Context(), "run-1", run.LaunchID, given); err != nil {
		t.Errorf("a colleague's message another run gave this one = %v, want it filed in the kept room", err)
	}
	spoken.Meet = "meet-1"
	if err := r.runs.fileWake(t.Context(), "run-1", run.LaunchID, spoken); err != nil {
		t.Fatalf("a meet's message where the others' room is full = %v, want it filed", err)
	}
	for _, n := range wakeItems(mustRow(t, r.store, "run-1").Steer.Notes) {
		held := slices.ContainsFunc(n.Wake.Wakes, func(w sandbox.SealedWake) bool { return w.ID == spoken.ID })
		if held != n.Wake.Meet {
			t.Errorf("an item of %d wakes holds the meet's message %v and is a meet's %v, want the one it is in to be",
				len(n.Wake.Wakes), held, n.Wake.Meet)
		}
	}
}

// A MESSAGE ABOUT TWO RUNS' WORK JOINS ONE OF THEM, or each would act on it and
// answer it: the first, however often the inbox is read, and the second only
// where the first's record refuses it.
//
// Mutation: file it for every run it is about, one a read, or ask only what this
// process filed, and this goes red.
func TestAMessageAboutTwoRunsWorkJoinsOneOfThem(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]bool{"the first takes it": false, "the first refuses it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newChartRig(t)
			_, err := r.store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "run-2", AgentID: sweAgent,
				AgentHandle: "swe", Role: "SWE", Harness: "claude-code", TraceID: "tr-2",
				CreatedAt: time.Now().UTC(), Requester: "lead", ConversationKey: "chat:C1",
				Steer: sandbox.RunSteer{Seat: r.runs.anchor("run-2", sweAgent, "swe")}}, sandbox.Fence{})
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := r.store.MarkSuspended(ctx, "run-2",
				sandbox.Suspension{Launch: sandboxtest.JobOf(t, r.store, "run-2"),
					State: json.RawMessage(`{"version":4}`), Iteration: 1}); err != nil || !ok {
				t.Fatalf("MarkSuspended = %v, %v", ok, err)
			}
			listed, err := r.store.ListActiveForSeat(ctx, "swe")
			if err != nil || len(listed) != 2 {
				t.Fatalf("the seat lists %d runs (%v), want both", len(listed), err)
			}
			first, second := listed[0].TurnID, listed[1].TurnID
			want := map[string]int{first: 1, second: 0}
			r.post(t, "ceo", "chat:C1", "and mind the EU region", 7)
			if refused {
				r.runs.store = refusingRun{PendingStore: r.store, turn: first}
				want = map[string]int{first: 0, second: 1}
			}
			// A FRESH MEMO EACH READ, as after a restart: the records say who took it.
			for range 3 {
				r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
			}
			for turn, holds := range want {
				if got := len(wakeItems(mustRow(t, r.store, turn).Steer.Notes)); got != holds {
					t.Errorf("%s's record holds %d messages, want %d", turn, got, holds)
				}
			}
		})
	}
}
