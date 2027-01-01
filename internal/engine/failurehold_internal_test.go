package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
)

var (
	imageRefused = sandbox.Because(sandbox.WhyConfiguration, errors.New("the runtime refused the image"))
	vendorDown   = sandbox.Because(sandbox.WhyProviderUnavailable, errors.New("the sandbox provider is down"))
)

// EVERY FAILURE KIND IS CLASSIFIED: each sandbox reason either names a failure
// that pauses its seat or is left to the retry, and every failure that pauses
// a seat says why in the table, so a new reason is a decision, not a default.
func TestEveryFailureKindIsClassified(t *testing.T) {
	t.Parallel()
	for _, why := range sandbox.Whys {
		kind, classified := whyFailures[why]
		if !classified {
			t.Errorf("sandbox reason %q is neither a failure that pauses its seat nor one left to the retry", why)
			continue
		}
		if kind != "" && failureRules[kind] == "" {
			t.Errorf("sandbox reason %q pauses its seat as %q, which the table does not word", why, kind)
		}
	}
	reached := map[failureKind]bool{failureModelsRefused: true, failurePodGetsOut: true}
	for _, kind := range whyFailures {
		reached[kind] = true
	}
	for kind := range failureRules {
		if !reached[kind] {
			t.Errorf("failure %q is in the table and nothing classifies an error as it", kind)
		}
	}
}

// A CHAIN EVERY MEMBER OF WHICH REFUSED ITS CREDENTIAL WILL REFUSE AGAIN; one
// member limited or failing otherwise is a chain a retry may get through.
func TestAChainThatRefusedEveryCredentialIsAFailureThatWillRepeat(t *testing.T) {
	t.Parallel()
	auth := &llm.Error{Kind: llm.KindAuth}
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"every member refused", &chain.Error{Failures: []error{auth, auth}}, true},
		{"one member limited", &chain.Error{Failures: []error{auth, &llm.Error{Kind: llm.KindRateLimit}}}, false},
		{"no member tried", &chain.Error{}, false},
		{"not a chain", auth, false},
	} {
		kind, repeats := repeatingFailure(c.err)
		if repeats != c.want || (repeats && kind != failureModelsRefused) {
			t.Errorf("%s: classified as (%q, %v), want a repeating failure %v", c.name, kind, repeats, c.want)
		}
	}
}

// THE SECOND IDENTICAL FAILURE IN A ROW PAUSES THE SEAT, through the real
// dispatcher: two turns run, the second pause the seat as the engine, the
// delivery waits on its inbox, and no third turn runs.
func TestTheSecondIdenticalFailurePausesTheSeat(t *testing.T) {
	t.Parallel()
	e, q, fleet := pausingEngine(t)
	var turns atomic.Int32
	d := &Dispatcher{
		Conditions: func(h string) inbox.Conditions {
			paused, known := e.pauseOfHandle(h)
			return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true,
				Paused: paused, PauseUnknown: !known}
		},
		Ledgered: inbox.Ledgered,
		Park:     e.park,
		Pause:    e.holdInbox,
		Failure:  e.failureHold,
		Turn: func(context.Context, Request) (turn.Result, error) {
			turns.Add(1)
			return turn.Result{}, imageRefused
		},
	}
	takeInbox(t, e, q, ceoSeat)
	if err := q.SubscribeBatch(t.Context(), topics.AgentInbox(ceoSeat), topics.AgentInboxGroup(ceoSeat),
		func(ctx context.Context, evs []*events.Event) queue.Result { return d.Dispatch(ctx, "ceo", evs) },
		func(*events.Event) string { return "one-conversation" }, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	sendTask(t, q, "ceo", "t-1")
	waitFor(t, "the seat to be paused for its failure", func() bool {
		p, paused, _ := e.pauseOf(ceoSeat)
		return paused && p.Failure != nil
	})
	p, _, err := fleet.SeatPause(t.Context(), ceoSeat)
	if err != nil || p.Failure == nil || p.Failure.Kind != string(failureSandboxSettings) ||
		p.ByKind != iam.ActorSystem || p.By != engineActor {
		t.Fatalf("the pause is %+v (%v), want the engine's, for the sandbox's configuration", p, err)
	}
	waitFor(t, "the inbox to be held", func() bool { return pauseHeld(q, ceoSeat) })
	if got := turns.Load(); got != 2 {
		t.Errorf("%d turns ran, want 2: the failure and its one repeat", got)
	}
}

// writtenPauses is a fleet store whose watch reports nothing by itself, and
// which runs written between a pause's write and the writer's hearing of it.
type writtenPauses struct {
	fleetBase
	written func(p coord.SeatPause)
}

func (f *writtenPauses) CreateSeatPause(ctx context.Context, p coord.SeatPause) (coord.SeatPause, bool, error) {
	stored, created, err := f.fleetBase.CreateSeatPause(ctx, p)
	if created && f.written != nil {
		f.written(stored)
	}
	return stored, created, err
}

// THE NODE THAT PAUSES A SEAT FOR A FAILURE KNOWS IT AT ONCE, before the
// store's watch reports it: a further copy of the job's completion was let
// through until then, and asked the model that refuses once more. Whatever the
// watch reports around the write, the later change wins: a person's lift is
// never undone by the pause it ended, nor the pause by an older lift.
//
// Mutation: leave the record to the watch; keep it whatever the watch has
// folded, or read whole, since the write began; or fold every report whatever
// its version. Each fails a case.
func TestAFailurePauseIsKnownBeforeTheWatchReportsIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		// written happens between the write and the writer's own fold of it,
		// after once the writer has the seat paused.
		written, after func(ctx context.Context, e *Engine, p coord.SeatPause)
		paused         bool
	}{
		"the watch is behind": {paused: true},
		"the watch reports the pause after the write": {
			after: func(ctx context.Context, e *Engine, p coord.SeatPause) {
				e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: p.Seat, Pause: &p, Version: p.Version})
			},
			paused: true,
		},
		"a person lifts it before the writer hears of its write": {
			written: func(ctx context.Context, e *Engine, p coord.SeatPause) {
				e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: p.Seat, Pause: &p, Version: p.Version})
				e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: p.Seat, Version: p.Version + 1})
			},
		},
		"a person lifts it, and a watch begun again no longer lists it": {
			written: func(ctx context.Context, e *Engine, _ coord.SeatPause) {
				e.adoptSeatPauses(ctx, map[uuid.UUID]coord.SeatPause{})
			},
		},
		"a person lifts it after the write": {
			after: func(ctx context.Context, e *Engine, p coord.SeatPause) {
				e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: p.Seat, Version: p.Version + 1})
			},
		},
		"the lift of an earlier pause is reported late": {
			after: func(ctx context.Context, e *Engine, p coord.SeatPause) {
				e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: p.Seat, Version: p.Version - 1})
			},
			paused: true,
		},
		"an earlier pause is reported late": {
			after: func(ctx context.Context, e *Engine, p coord.SeatPause) {
				old := coord.SeatPause{Seat: p.Seat, By: "jane", ByKind: iam.ActorHuman, Version: p.Version - 1}
				e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: p.Seat, Pause: &old, Version: old.Version})
			},
			paused: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			e, q := engineOn(t)
			fleet := &writtenPauses{fleetBase: coordmem.NewFleet()}
			e.backends.Fleet = fleet
			e.adoptSeatPauses(ctx, map[uuid.UUID]coord.SeatPause{})
			if c.written != nil {
				fleet.written = func(p coord.SeatPause) { c.written(ctx, e, p) }
			}
			// AN EARLIER PAUSE AND ITS LIFT, so the store's versions have
			// something before the engine's pause.
			before := pauseSeat(t, fleet.fleetBase, ceoSeat, false)
			if lifted, err := fleet.DeleteSeatPause(ctx, ceoSeat, before.Version); err != nil || !lifted {
				t.Fatalf("DeleteSeatPause = (%v, %v)", lifted, err)
			}
			for i, want := range []bool{false, true} {
				if _, paused, err := e.failureHold(ctx, "ceo", imageRefused); err != nil || paused != want {
					t.Fatalf("failure %d = (%v, %v), want paused %v", i+1, paused, err, want)
				}
			}
			p, found, err := fleet.SeatPause(ctx, ceoSeat)
			if err != nil || !found {
				t.Fatalf("SeatPause = (%v, %v), want the engine's pause", found, err)
			}
			if c.after != nil {
				c.after(ctx, e, p)
			}
			refusal, refused := e.failurePauseRefusal("ceo")
			if refused != c.paused || (refused && refusal.Condition != waitPause) {
				t.Errorf("the job's next attempt is refused = %v (%+v), want %v", refused, refusal, c.paused)
			}
			if held := pauseHeld(q.(*memory.Queue), ceoSeat); held != c.paused {
				t.Errorf("the seat's inbox is held = %v, want %v", held, c.paused)
			}
		})
	}
}

// ONLY A RUN OF ONE FAILURE PAUSES: a turn that worked, a failure a retry may
// cure or another failure in between starts the count again.
func TestOnlyARunOfOneFailurePausesTheSeat(t *testing.T) {
	t.Parallel()
	e, _, fleet := pausingEngine(t)
	ctx := t.Context()
	models := &chain.Error{Failures: []error{&llm.Error{Kind: llm.KindAuth}}}
	for _, between := range []error{nil, vendorDown, errors.New("a plain failure"), models} {
		if _, parked, err := e.failureHold(ctx, "ceo", imageRefused); parked || err != nil {
			t.Fatalf("the first failure paused (%v, %v)", parked, err)
		}
		if between == nil {
			e.failureCleared("ceo")
		} else if _, parked, err := e.failureHold(ctx, "ceo", between); parked || err != nil {
			t.Fatalf("%v between paused (%v, %v)", between, parked, err)
		}
		if _, parked, err := e.failureHold(ctx, "ceo", imageRefused); parked || err != nil {
			t.Fatalf("the failure after %v paused (%v, %v), want a new run", between, parked, err)
		}
		e.failures.forget(ceoSeat)
	}
	if all, err := fleet.ListSeatPauses(ctx); err != nil || len(all) != 0 {
		t.Errorf("broken runs left pauses %+v (%v)", all, err)
	}
	for range 2 {
		if _, _, err := e.failureHold(ctx, "ceo", vendorDown); err != nil {
			t.Fatal(err)
		}
	}
	if all, _ := fleet.ListSeatPauses(ctx); len(all) != 0 {
		t.Errorf("a failure a retry may cure paused the seat: %+v", all)
	}
}

// AN APPLY THAT CHANGES WHAT THE FAILURE DEPENDED ON LIFTS ITS PAUSE, as the
// engine; one that changes something else, or a person's pause, stays.
func TestAChangedSettingLiftsTheFailurePause(t *testing.T) {
	t.Parallel()
	e, _, fleet := pausingEngine(t)
	ctx := t.Context()
	for range 2 {
		if _, _, err := e.failureHold(ctx, "ceo", imageRefused); err != nil {
			t.Fatal(err)
		}
	}
	pauseSeat(t, fleet, seatOf("cto"), false)
	waitFor(t, "the copy to see both pauses", func() bool {
		_, a, _ := e.pauseOf(ceoSeat)
		_, b, _ := e.pauseOf(seatOf("cto"))
		return a && b
	})
	origin := coord.RevisionOrigin{Author: "maya", AuthorKind: iam.ActorHuman, Source: "api", CreatedAt: time.Now()}
	activated, err := fleet.Activate(ctx, coord.ActivationRequest{RevisionID: "rev-1", Payload: []byte("{}"),
		At: time.Now(), Origin: origin})
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	same := companyFor(t, `
name: Acme
roles:
  - name: CEO
    handle: ceo
  - name: CTO
    handle: cto
    sandbox:
      max_turns: 5
`)
	same.ActivatedAt = activated.At
	e.liftChangedFailurePauses(ctx, e.clearing(same))
	if all, _ := fleet.ListSeatPauses(ctx); len(all) != 2 {
		t.Fatalf("an apply that left the failing seat's sandbox alone lifted a pause: %+v", all)
	}
	changed := companyFor(t, `
name: Acme
roles:
  - name: CEO
    handle: ceo
    sandbox:
      max_turns: 5
  - name: CTO
    handle: cto
`)
	changed.ActivatedAt = activated.At
	e.liftChangedFailurePauses(ctx, e.clearing(changed))
	all, err := fleet.ListSeatPauses(ctx)
	if err != nil || len(all) != 1 || all[0].Seat != seatOf("cto") {
		t.Errorf("after the failing seat's sandbox changed the pauses are %+v (%v), want the person's alone", all, err)
	}
}

// A SIGN-IN'S ADDRESS HAS TWO WAYS OUT, AND EITHER LIFTS ITS PAUSE: the address set at the
// model's entry, or a setup step that puts another file in the box. An apply that changes
// neither leaves the seat paused, and a sandbox that would not start is no model's.
//
// Mutations, each red: judge the failure by the sandbox alone; by the models alone.
func TestEitherWayOutOfASignInsAddressLiftsItsPause(t *testing.T) {
	t.Parallel()
	company := func(model, setup, mission string) *Company {
		return companyFor(t, `
name: Acme
mission: `+mission+`
providers:
  llm:
    zulu:
      model: `+model+`
  sandbox:
    local: {}
    default_run_in: direct
    setup:
      - name: settings
        commands: ["`+setup+`"]
roles:
  - name: CEO
    handle: ceo
`)
	}
	if kind, repeats := repeatingFailure(sandbox.Because(sandbox.WhySignInAddress, errors.New("a linked file"))); !repeats ||
		kind != failureSignInAddress {
		t.Fatalf("the failure is %q (%v), want one that pauses its seat as %q", kind, repeats, failureSignInAddress)
	}
	before := company("claude-sonnet-5", "true", "sell")
	for kind := range failureRules {
		if _, known := failureBasis(before, "ceo", kind); !known {
			t.Errorf("no setting is what a pause for %s waits on", kind)
		}
	}
	for _, kind := range conversationFailures {
		if _, known := failureBasis(before, "ceo", kind); !known {
			t.Errorf("no setting is what a hold for %s waits on", kind)
		}
	}
	for name, tc := range map[string]struct {
		next         *Company
		lifts, image bool // the address's pause, and one of a sandbox that would not start
	}{
		"the entry":      {company("claude-opus-5-5", "true", "sell"), true, false},
		"the setup step": {company("claude-sonnet-5", "false", "sell"), true, true},
		"neither":        {company("claude-sonnet-5", "true", "buy"), false, false},
	} {
		for kind, want := range map[failureKind]bool{failureSignInAddress: tc.lifts, failureSandboxSettings: tc.image} {
			was, known := failureBasis(before, "ceo", kind)
			is, still := failureBasis(tc.next, "ceo", kind)
			if !known || !still || (was != is) != want {
				t.Errorf("a change of %s lifts a pause for %s: %v, want %v", name, kind, was != is, want)
			}
		}
	}
}

// WHAT A NEWER NODE HOLDS FOR A FAILURE THIS BUILD DOES NOT KNOW IS NOT ITS TO LIFT: a
// seat's pause on an apply, and a conversation's hold on its next delivery, both stay
// whatever changed, since only a build that knows the failure knows what it waits on.
//
// Mutation: give a kind nobody listed the settings of the sandbox.
func TestAFailureThisBuildDoesNotKnowIsNotLifted(t *testing.T) {
	t.Parallel()
	e, _, fleet := pausingEngine(t)
	ctx := t.Context()
	later := coord.SeatFailure{Kind: "a_later_kind", Basis: "what that node judged"}
	if _, created, err := fleet.CreateSeatPause(ctx, coord.SeatPause{Seat: ceoSeat, By: engineActor,
		ByKind: iam.ActorSystem, Reason: "A later reason.", At: time.Now().UTC(), Failure: &later}); err != nil || !created {
		t.Fatalf("CreateSeatPause: %v (%v)", created, err)
	}
	if ok, err := fleet.CreateConversationHold(ctx, coord.ConversationHold{Seat: ceoSeat, Conversation: longRoom,
		Kind: later.Kind, Basis: later.Basis, At: time.Now()}); err != nil || !ok {
		t.Fatalf("CreateConversationHold: %v (%v)", ok, err)
	}
	waitFor(t, "the copy to see the newer node's pause", func() bool {
		p, paused, _ := e.pauseOf(ceoSeat)
		return paused && p.Failure != nil && *p.Failure == later
	})
	activated, err := fleet.Activate(ctx, coord.ActivationRequest{RevisionID: "rev-1", Payload: []byte("{}"),
		At: time.Now(), Origin: coord.RevisionOrigin{Author: "maya", AuthorKind: iam.ActorHuman, Source: "api", CreatedAt: time.Now()}})
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	changed := companyFor(t, `
name: Acme
roles:
  - name: CEO
    handle: ceo
    sandbox:
      max_turns: 5
`)
	changed.ActivatedAt = activated.At
	e.liftChangedFailurePauses(ctx, e.clearing(changed))
	if all, err := fleet.ListSeatPauses(ctx); err != nil || len(all) != 1 {
		t.Errorf("after an apply the pauses are %+v (%v), want the newer node's kept", all, err)
	}
	if !e.conversationHeld(ctx, "ceo", longRoom, []*events.Event{message(longRoom, iam.ActorAgent)}) {
		t.Error("the newer node's hold on a conversation was lifted")
	}
}
