package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// heldStart is a broker that has whileCalled run before a meet's start goes out, so the
// seat called is still to join in it. Only the caller's own goroutine publishes a start.
type heldStart struct {
	*jetstream.Queue
	whileCalled func(types.MeetStart)
}

func (q *heldStart) Publish(ctx context.Context, topic string, ev *events.Event) error {
	if start, ok := events.DataAs[*types.MeetStart](ev); ok && q.whileCalled != nil {
		q.whileCalled(*start)
	}
	return q.Queue.Publish(ctx, topic, ev)
}

// A MESSAGE SAID WHILE A SEAT IS STILL TO JOIN IS LOST ON NOBODY: it is sent to the joined
// alone, so its speaker is told the seat is still to join, never that it is out of the
// meet, and the seat's run is told in its prompt how far the meet had got, outside the
// caller's words, and where the rest is, and whether an outcome put by then waits for its
// word. A run nothing was said before is told nothing.
//
// Mutations, each red: name the called seat with those out of the meet; hand the start's
// turn the start as it was published; or leave off it what the meet waits for.
func TestAStartedRunIsToldWhatItsMeetSaidBeforeItJoined(t *testing.T) {
	t.Parallel()
	speaks := func(t *testing.T, r *meetRig, id uuid.UUID) {
		lead, job := r.deskTurn(t, "lead-turn")
		got, err := newMeetDesk(r.e).Speak(t.Context(), lead, job, id,
			builtin.MeetSaid{Text: "And the canary?", AsksAnswer: true})
		if err != nil || got.Seq != 2 || len(got.To)+len(got.Absent) != 0 || !slices.Equal(got.Called, []string{"swe"}) {
			t.Errorf("a message to a seat still to join answered %+v (%v), want message 2 and swe called", got, err)
		}
	}
	puts := func(t *testing.T, r *meetRig, id uuid.UUID) {
		lead, job := r.deskTurn(t, "lead-turn")
		got, err := newMeetDesk(r.e).PutOutcome(t.Context(), lead, job, id, "ship on Friday")
		want := []builtin.MeetOther{{Seat: "swe", Owes: true, Doing: builtin.MeetDoingStart}}
		if err != nil || got.Seq != 2 || !slices.Equal(got.Heard.Others, want) {
			t.Errorf("an outcome put to a seat still to join came to %+v (%v), want message 2, waiting for %+v", got,
				err, want)
		}
	}
	for name, c := range map[string]struct {
		before  func(*testing.T, *meetRig, uuid.UUID)
		awaited types.MeetAwaits
	}{
		"a message was said": {before: speaks},
		"an outcome was put": {before: puts, awaited: types.MeetAwaits{Seq: 2}},
		"nothing was said":   {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			on, held := newDrainRig(t), &heldStart{}
			on.bridge = bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
				Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com"})
			_ = on.bridge.Handler()
			on.entry = harnessProvider(t, chainMember{key: "default", agent: executor.ClaudeCodeName,
				model: "claude-golden", runIn: config.PlacementDirect})
			on.broker = func(under *jetstream.Queue) queue.EventQueue {
				held.Queue = under
				return held
			}
			r := meetRigOn(t, on, meetCompanyDoc+"providers: {sandbox: {fake: true}}\n", func(*Engine) int { return 0 })
			if c.before != nil {
				held.whileCalled = func(start types.MeetStart) { c.before(t, r, start.MeetID) }
			}
			called := r.call(t, meetInvite{Seat: "swe", Needed: true})
			if called.Meet == nil {
				t.Fatalf("the call opened nothing: %+v", called.Seats)
			}
			eventually(t, "swe's run to be launched", func() bool { return len(on.runner.Started()) == 1 })
			brief := on.runner.Started()[0].Brief
			if !strings.Contains(brief, "Can we ship on Friday?") {
				t.Fatalf("the premise: swe's run is told the call:\n%s", brief)
			}
			lead, _, _ := strings.Cut(brief, "[untrusted:")
			if told := strings.Contains(lead, types.MeetSinceSaid(1, 2)); told != (c.before != nil) {
				t.Errorf("a run that %s before it joined is told so: %v:\n%s", name, told, brief)
			}
			if c.before == nil && strings.Contains(brief, "had reached message") {
				t.Errorf("a run its meet said nothing before is told of more to read:\n%s", brief)
			}
			if waits := strings.Contains(lead, "waits for you"); waits != (c.awaited.Seq > 0) ||
				!strings.Contains(lead, c.awaited.Said()) {
				t.Errorf("a run that %s before it joined is told that the meet waits for it: %v:\n%s", name, waits, brief)
			}
		})
	}
}

// A RUN A START JOINS IN PLACE OF A TURN IS TOLD THE SAME, on the first message it is
// handed, whether the start's first delivery hands it over or one given back does: how
// far the meet had got, and the outcome put meanwhile that waits for its word.
//
// Mutations, each red: leave either off the message a start hands over, off the note
// made of it, or off that note's seal.
func TestARunItsStartJoinsIsToldWhatItsMeetSaidBefore(t *testing.T) {
	t.Parallel()
	for name, givenBack := range map[string]bool{"at once": false, "once given back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, q := newSwelessRig(t, false)
			m, deliver := r.startOnWork(t)
			if _, err := r.e.meets.Update(t.Context(), m.ID, func(m meet.Meet) (meet.Meet, error) {
				next, _, err := m.Send("lead", nil, false, types.MeetKindOutcome, time.Now())
				return next, err
			}); err != nil {
				t.Fatalf("lead's outcome: %v", err)
			}
			if givenBack {
				if res := deliver(3); res.Outcome != queue.OutcomeNak {
					t.Fatalf("the start whose message did not go out was answered %+v, want given back", res)
				}
			}
			q.refuse(false)
			if res := deliver(2); res.Outcome != queue.OutcomeAck {
				t.Fatalf("the start was answered %+v, want acked", res)
			}
			eventually(t, "the first message to reach swe-work", func() bool {
				return len(r.wakesOf(t, "swe-work")) == 1
			})
			wake := r.wakesOf(t, "swe-work")[0]
			awaited := types.MeetAwaits{Seq: 2}
			if wake.Seq != 1 || wake.MeetSince != 2 || wake.MeetAwaits != awaited {
				t.Errorf("swe-work holds message %d of a meet at %d as it joined, waiting %+v; want 1 of 2, waiting %+v",
					wake.Seq, wake.MeetSince, wake.MeetAwaits, awaited)
			}
			note := prompts.WakeMessage(wake, provenance.NewBoundary(), "")
			if lead, _, _ := strings.Cut(note, "[untrusted:"); !strings.Contains(lead, types.MeetSinceSaid(1, 2)+" "+
				awaited.Said()) {
				t.Errorf("the run's note does not say what it was never sent, and that the meet waits for it:\n%s", note)
			}
		})
	}
}
