package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// startRun puts a second run of swe's on the store, turn's, working conversation
// for lead.
func (r *routerRig) startRun(t *testing.T, turn, conversation string) {
	t.Helper()
	ctx := t.Context()
	if _, err := r.store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: turn, AgentID: sweAgent, AgentHandle: "swe",
		Role: "SWE", Harness: "claude-code", TraceID: "tr-" + turn, CreatedAt: time.Now().UTC(), Requester: "lead",
		ConversationKey: conversation, Steer: sandbox.RunSteer{Seat: r.runs.anchor(turn, sweAgent, "swe")}},
		sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.store.MarkSuspended(ctx, turn,
		sandbox.Suspension{State: json.RawMessage(`{"version":4}`), Iteration: 1}); err != nil || !ok {
		t.Fatalf("MarkSuspended = %v, %v", ok, err)
	}
}

// heldBy is the wakes turn's record holds.
func (r *routerRig) heldBy(t *testing.T, turn string) int {
	t.Helper()
	held := 0
	for _, n := range wakeItems(mustRow(t, r.store, turn).Steer.Notes) {
		held += len(n.Wake.Wakes)
	}
	return held
}

// runsUnder is a run store that lists run-1 under a status of the test's.
type runsUnder struct {
	sandbox.PendingStore
	status string
}

func (s runsUnder) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	runs, err := s.PendingStore.ListActiveForSeat(ctx, handle)
	for i := range runs {
		if runs[i].TurnID == "run-1" {
			runs[i].Status = s.status
		}
	}
	return runs, err
}

// A COMMENT ON THE WORK OF A RUN THAT TAKES NOTHING NOW IS STILL ABOUT THAT RUN. As
// a run is collected, waits on a person or finishes, a comment in its
// conversation is filed on no other run and decided for none, and reaches the
// run once it takes messages again. Nor is a lead's message, which two runs
// could mean, filed on the one that takes messages because the other does not.
//
// Mutation: ask only the runs that take messages, or decide the comment for its
// run while it takes none, and a case goes red.
func TestACommentOnARunThatTakesNothingNowIsKeptForIt(t *testing.T) {
	t.Parallel()
	for _, status := range []string{sandbox.StatusResumed, sandbox.StatusAwaiting, sandbox.StatusFinishing} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newChartRig(t)
			r.startRun(t, "run-2", "chat:C2")
			r.runs.store = runsUnder{PendingStore: r.store, status: status}
			memo := newRouteMemo()
			r.post(t, "ceo", "chat:C1", "and mind the EU region", 7)
			r.post(t, "boss", "chat:C9", "stop, roll it back", 8)
			r.e.routeSeat(ctx, "swe", r.subject, r.group, memo)
			if one, two := r.heldBy(t, "run-1"), r.heldBy(t, "run-2"); one != 0 || two != 0 {
				t.Fatalf("the runs were filed %d and %d messages, want none", one, two)
			}
			r.runs.store = r.store
			r.e.routeSeat(ctx, "swe", r.subject, r.group, memo)
			if one, two := r.heldBy(t, "run-1"), r.heldBy(t, "run-2"); one != 1 || two != 0 {
				t.Errorf("once it takes messages again the runs hold %d and %d, want the comment on the first", one, two)
			}
		})
	}
}

// park parks turn on ask, put to asked where a person answers it.
func (r *routerRig) park(t *testing.T, turn string, ask sandbox.Ask, asked ...string) {
	t.Helper()
	ctx := t.Context()
	job := mustRow(t, r.store, turn).LaunchID
	if got, err := r.store.RecordAsk(ctx, turn, job, ask); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
	if err := r.store.MarkAwaiting(ctx, turn, sandbox.Clarification{Answerers: sandbox.Audience{Handles: asked},
		AskedAt: time.Now().UTC().Add(-time.Minute)}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
}

// WHAT A PARKED RUN WAITS FOR IS HANDED TO NO OTHER RUN, though one still working
// is about the same conversation, listed before the parked one or after it: taken
// there, the question would never be answered. A colleague the question was not
// put to answers nothing, so their word joins the run still working.
//
// Mutation: ask the runs in their order, ask only the first one parked, take any
// message in the conversation as the answer, or leave out a run the engine
// carries on, and a case goes red.
func TestWhatAParkedRunWaitsForIsHandedToNoOther(t *testing.T) {
	t.Parallel()
	question := sandboxtest.Question("staging or production?", sandbox.AskToRequester)
	wait := sandbox.Ask{Question: "waits for another run", Wait: &sandbox.RunWait{Turn: "run-9", Seat: "ops",
		Reason: "it holds the branch"}}
	for name, c := range map[string]struct {
		park      func(t *testing.T, r *routerRig)
		by        string
		want      string // the run it is filed on, if any
		untouched []string
	}{
		"the answer, the asking run newer": {func(t *testing.T, r *routerRig) {
			r.startRun(t, "run-2", "chat:C1")
			r.park(t, "run-2", question, "lead")
		}, "lead", "", []string{"run-1", "run-2"}},
		"the answer, the asking run older": {func(t *testing.T, r *routerRig) {
			r.startRun(t, "run-2", "chat:C1")
			r.park(t, "run-1", question, "lead")
		}, "lead", "", []string{"run-1", "run-2"}},
		"the answer to the second of two that ask": {func(t *testing.T, r *routerRig) {
			r.startRun(t, "run-2", "chat:C2")
			r.startRun(t, "run-3", "chat:C1")
			r.park(t, "run-2", question, "lead")
			r.park(t, "run-3", question, "lead")
		}, "lead", "", []string{"run-1", "run-2", "run-3"}},
		"a colleague's word, the asking run newer": {func(t *testing.T, r *routerRig) {
			r.startRun(t, "run-2", "chat:C1")
			r.park(t, "run-2", question, "lead")
		}, "ceo", "run-1", []string{"run-2"}},
		"a colleague's word, the asking run older": {func(t *testing.T, r *routerRig) {
			r.startRun(t, "run-2", "chat:C1")
			r.park(t, "run-1", question, "lead")
		}, "ceo", "run-2", []string{"run-1"}},
		"mail for a run waiting on another": {func(t *testing.T, r *routerRig) {
			r.startRun(t, "run-2", "chat:C1")
			r.park(t, "run-2", wait)
		}, "ceo", "", []string{"run-1", "run-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newChartRig(t)
			c.park(t, r)
			memo := newRouteMemo()
			ev := r.post(t, c.by, "chat:C1", "staging", 7)
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, memo)
			for _, turn := range c.untouched {
				if got := r.heldBy(t, turn); got != 0 {
					t.Errorf("%s holds %d messages, want none", turn, got)
				}
				if c.want == "" && memo.done(mustRow(t, r.store, turn).LaunchID, ev.ID.String()) {
					t.Errorf("the message is decided for %s, want it asked about again once nothing waits for it", turn)
				}
			}
			if c.want != "" && r.heldBy(t, c.want) != 1 {
				t.Errorf("%s holds %d messages, want the colleague's", c.want, r.heldBy(t, c.want))
			}
		})
	}
}

// A MESSAGE A RUN READ IS HANDED TO NO OTHER, WHATEVER THE READER FORGOT. The run
// being collected still holds what it read, so a router started afresh, which
// remembers nothing, files it on no second run about the same work.
//
// Mutation: ask this process's memory alone, or only the runs that take messages,
// and this goes red.
func TestAMessageARunReadIsHandedToNoOther(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newChartRig(t)
	r.post(t, "ceo", "chat:C1", "and mind the EU region", 7)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	if got := r.heldBy(t, "run-1"); got != 1 {
		t.Fatalf("the run holds %d messages, want the comment", got)
	}
	r.startRun(t, "run-2", "chat:C1")
	r.runs.store = runsUnder{PendingStore: r.store, status: sandbox.StatusResumed}
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	if got := r.heldBy(t, "run-2"); got != 0 {
		t.Errorf("the second run holds %d messages, want none of what the first read", got)
	}
}

// silentOnce is a run store whose first filing gets no answer.
type silentOnce struct {
	sandbox.PendingStore
	asked *atomic.Bool
}

func (s silentOnce) FileWake(ctx context.Context, turn string, w sandbox.WakeFiling) (sandbox.RunNote, error) {
	if s.asked.CompareAndSwap(false, true) {
		return sandbox.RunNote{}, errors.New("the store did not answer")
	}
	return s.PendingStore.FileWake(ctx, turn, w)
}

// BELOW THE CAP, A COMMENT ITS RUN'S RECORD DID NOT ANSWER FOR IS OFFERED AGAIN,
// never set aside: nothing reads what waits aside until the run leaves. Offered
// again it is filed, and then waits on the run.
//
// Mutation: set it aside whatever the record answered, and this goes red.
func TestACommentTheRecordDidNotAnswerForIsOfferedAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := besideRig(t)
	chartRigFor(t, r)
	r.runs.store = silentOnce{PendingStore: r.store, asked: &atomic.Bool{}}
	ev := r.post(t, "ceo", "chat:C1", "and mind the EU region", 7)
	if at, err := r.e.beside(ctx, "swe", []*events.Event{ev}); err == nil {
		t.Fatalf("the comment waits on %+v, want it offered again", at)
	}
	at, err := r.e.beside(ctx, "swe", []*events.Event{ev})
	if err != nil || at.Key == "" {
		t.Fatalf("offered again it waits on %+v, %v, want the run", at, err)
	}
	if got := r.filed(t); !slices.Equal(got, []string{ev.ID.String()}) {
		t.Errorf("the record holds %v, want the comment", got)
	}
}

// BELOW THE CAP, AN EVENT ABOUT A RUN'S WORK THAT IS NO COMMENT WAITS ON THE RUN AND
// IS NOT HANDED TO IT: a turn of its own beside the run would be a second one on
// the same work.
//
// Mutation: hand the run what is no comment, or start its turn beside the run, and
// this goes red.
func TestAnEventAboutARunsWorkThatIsNoCommentWaitsOnIt(t *testing.T) {
	t.Parallel()
	r, _ := besideRig(t)
	ev := events.New(types.ExternalNotification{NotificationSource: gitlet.Source, SourceEventType: "review",
		Sender: "ceo", Body: "rename the flag", Addressed: true}, events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: "chat:C1", notify.PartitionField: "chat:C1"}
	at, err := r.e.beside(t.Context(), "swe", []*events.Event{ev})
	if err != nil || at.Key == "" {
		t.Errorf("the review waits on %+v, %v, want the run whose work it is about", at, err)
	}
	if got := r.filed(t); len(got) != 0 {
		t.Errorf("the run was handed %v, want the review left to its own turn", got)
	}
}

// A CONVERSATION A RUN READ A MESSAGE OF IS ONE IT WORKS: a lead's message from
// elsewhere joined the run and was read, so a colleague's next message there
// joins it too, though another run is running.
//
// Mutation: match a run's own conversation alone, and this goes red.
func TestACommentInAConversationARunAlreadyReadJoinsIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newChartRig(t)
	r.post(t, "boss", "chat:C9", "stop, wrong region", 7)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	readByRun(t, r)
	r.startRun(t, "run-2", "chat:C2")
	r.post(t, "ceo", "chat:C9", "the EU one, please", 8)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	if one, two := r.heldBy(t, "run-1"), r.heldBy(t, "run-2"); one != 2 || two != 0 {
		t.Errorf("the runs hold %d and %d messages, want both on the run that read the first", one, two)
	}
}

// A PERSON WHOSE COMMENT DOES NOT REACH ITS RUN IS TOLD WHY ONCE: that the run
// takes no more, or that the seat is paused, however often the inbox is read.
//
// Mutation: say nothing on a refusal or a pause, or say it at every read, and a
// case goes red.
func TestAPersonWhoseCommentDoesNotReachItsRunIsToldWhyOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		keeps func(context.Context, *routerRig)
		line  string
	}{
		"a refusal": {func(_ context.Context, r *routerRig) {
			r.runs.store = refusingWakes{PendingStore: r.store, refusal: sandbox.ErrWakesSpent}
		}, takesNoMoreLine},
		"a pause": {func(ctx context.Context, r *routerRig) { foldPause(ctx, r.e, false) }, heldLine},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newChartRig(t)
			hub := newRecordingHub()
			r.e.SetChatLive(ctx, hub)
			r.e.applyChatStatus(ctx, chatletCompany(""))
			t.Cleanup(func() { r.e.stopNotifications(context.Background()) })
			tc.keeps(ctx, r)
			ask := r.postChatlet(t, "ceo", "chat:C1", "and the logo", 7)
			for range 2 {
				r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
			}
			if raised := hub.awaitLine(t, "swe in room-1: "+tc.line); len(raised) != 1 {
				t.Errorf("the person was shown %q, want %q once", raised, tc.line)
			}
			if r.e.waitsTold.tell("swe", ask.ID.String(), tc.line) {
				t.Error("the engine forgot it told the person why")
			}
		})
	}
}

// A COMMENT WRITTEN ON A PART OF ITS ITEM REACHES THE RUN WITH THAT PART, inside
// the fence with its words, since the source names both.
//
// Mutation: hand the run the words alone, or the place outside the fence, and this
// goes red.
func TestACommentOnAPartOfItsItemNamesThePart(t *testing.T) {
	t.Parallel()
	r := newChartRig(t)
	ev := events.New(types.ExternalNotification{NotificationSource: "github", SourceEventType: "pull_request_review_comment",
		Sender: "9001", Body: "this can be nil", Addressed: true,
		Comment: &types.NotificationComment{On: "internal/auth/token.go:42"}}, events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: "chat:C1", notify.PartitionField: "chat:C1"}
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newRouteMemo())
	filed := r.wakesFiled(t)
	if len(filed) != 1 {
		t.Fatalf("the record holds %+v, want the comment", filed)
	}
	b := provenance.NewBoundary()
	fences := provenance.Fences(prompts.WakeMessage(filed[0], b, "chat:C1"), b)
	if len(fences) != 1 || !strings.Contains(fences[0], "On internal/auth/token.go:42:\n\nthis can be nil") {
		t.Errorf("the run reads %q, want the comment under the line it is on", fences)
	}
}
