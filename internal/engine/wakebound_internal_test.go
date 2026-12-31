package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// wakeSaying is the wake of swe that a module's event saying text makes.
func wakeSaying(t *testing.T, text string) *events.Event {
	t.Helper()
	o := firstPartyChart(t)
	return wakeSurfaces()[moduleSource].wake(t, o, partyRegistry(o), text)
}

// wakeSays is the text of ev, and ev as JSON.
func wakeSays(t *testing.T, ev *events.Event) (string, []byte) {
	t.Helper()
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	if !ok || n.SalientBody == nil {
		t.Fatalf("the wake carries %T with no text of its own", ev.Data)
	}
	wire, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("encode the wake: %v", err)
	}
	return *n.SalientBody, wire
}

// uncut is ev as it would carry text whole.
func uncut(t *testing.T, ev *events.Event, text string) *events.Event {
	t.Helper()
	n, _ := events.DataAs[*types.ExternalNotification](ev)
	whole, b := *n, provenance.Boundary(n.FenceBoundary)
	whole.Body, whole.SalientBody = provenance.Label{}.Fence(b, text), &text
	return events.New(whole, events.NewTrace())
}

// stateOf is what a turn that wake started holds of itself as it parks behind its
// first run, and false where its park was refused.
func stateOf(t *testing.T, wake *events.Event) (int, bool) {
	t.Helper()
	const turnID = "run-code"
	e, _ := starting(t, refusingModels(t))
	rigRuns(t, e, nil)
	pending := e.sandbox.Load().pending
	opened, err := pending.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: turnID, AgentHandle: "swe",
		Role: "SWE"}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	company := e.Company()
	tel, err := e.describeTurn(t.Context(), company, Request{Handle: "swe", RunID: turnID, WorkKey: "wk-1",
		Events: []*events.Event{wake}})
	if err != nil {
		t.Fatalf("describeTurn: %v", err)
	}
	r, err := company.RunnerFor(t.Context(), "swe", nil, RunnerInput{Task: tel.task,
		Fleet: fleettime.New(nil, nil), Reply: turn.NoReply(), Launcher: launcherStub{job: opened.LaunchID},
		Sessions: e.sessions, Turn: runner.Turn{RunID: turnID, Context: &turnctx.Turn{RunID: turnID,
			Seat: company.Org.AgentSeatByHandle("swe"), Org: company.Org}},
	})
	if err != nil {
		t.Fatalf("RunnerFor: %v", err)
	}
	res, err := turn.Run(t.Context(), r, company.TurnSettings(fleettime.Deadline{}, fleettime.New(nil, nil)),
		turn.Input{RunID: turnID, Reply: turn.NoReply()})
	if err != nil || !res.Suspended {
		t.Fatalf("turn.Run = %+v, %v; the turn did not park", res, err)
	}
	parked, err := e.persistSuspension(t.Context(), r, turnID, tel, segmentCharge{})
	if err != nil {
		t.Fatalf("persistSuspension: %v", err)
	}
	row, _, err := pending.Get(t.Context(), turnID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	return len(row.ExecuteState), parked
}

// A TURN HOLDS EVERY TEXT ITS WAKE CARRIES, and every text it could hold is carried
// whole. Its state takes the text three times in the share it has of its run's record,
// and past that its park is refused and its run ended. So a text that no turn could hold
// is cut, and to a size that leaves half a MiB for the rest of the turn's context; and
// no text is cut that a turn could hold: the longest one carried whole all but fills the
// share by itself.
//
// Mutations: cut nothing, or cut to the bound, and the turn of the cut text is refused;
// raise notify's bound, and so is a text that is cut nowhere; lower it, or keep the text
// fewer times on the state, and one that a turn could hold is cut.
func TestATurnHoldsEveryTextItsWakeCarries(t *testing.T) {
	t.Parallel()
	if notify.MaxWakeText != sandbox.ExecuteStateBytes {
		t.Errorf("a wake's text may weigh %d in the turn it starts, whose state has %d", notify.MaxWakeText,
			sandbox.ExecuteStateBytes)
	}
	for sign, takes := range map[string]int{"a": 1, "<": 6} {
		t.Run(sign, func(t *testing.T) {
			t.Parallel()
			long := strings.Repeat(sign, 1<<20/takes)
			// The longest carried whole and one that is cut, to within a KiB: where exactly
			// the bound lies is notify's own test.
			short, over := 0, len(long)
			for over-short > 1<<10/takes {
				n := (short + over) / 2
				if text, _ := wakeSays(t, wakeSaying(t, long[:n])); text == long[:n] {
					short = n
				} else {
					over = n
				}
			}
			wake := wakeSaying(t, long[:short])
			if _, held := stateOf(t, uncut(t, wake, long[:over])); held {
				t.Errorf("a text of %d characters is cut, and a turn held all of it", over)
			}
			// 4 KiB less, for what else there is on the state of a turn that has no more.
			full, held := stateOf(t, wakeSaying(t, long[:short-4<<10/takes]))
			if room := sandbox.ExecuteStateBytes - full; !held || room > 16<<10 {
				t.Errorf("the turn of the longest text carried whole parked %v with %d bytes to spare", held, room)
			}
			cut := wakeSaying(t, long[:over])
			state, held := stateOf(t, cut)
			if room := sandbox.ExecuteStateBytes - state; !held || room < 1<<19-8<<10 {
				t.Errorf("the turn of a cut text parked %v with %d bytes to spare, want half a MiB", held, room)
			}
			_, whole := wakeSays(t, wake)
			_, less := wakeSays(t, cut)
			if err := queue.EventFits(topics.AgentInbox(uuid.New()), whole); err != nil || len(less) >= len(whole) {
				t.Errorf("the letters take %d bytes whole and %d cut, want both to fit the mailbox: %v", len(whole),
					len(less), err)
			}
			t.Logf("whole up to %d characters, its letter %d bytes and its turn's state %d; cut, %d and %d", short,
				len(whole), full, len(less), state)
		})
	}
}

// A WAKE PUT BACK IS THE LETTER IT WAS, so the bound it was made within holds for it: a
// park, and an unreadable merge, publish the seat's mail onto its inbox again, and add no
// more to it than the mark of its lane.
//
// Mutation: put the merged wake back in place of the letters it was made of, and what the
// inbox gets is larger than any of them.
func TestAWakePutBackIsNoLongerThanItWas(t *testing.T) {
	t.Parallel()
	e, q := engineOn(t)
	id, err := e.seatID("ceo")
	if err != nil {
		t.Fatalf("seatID: %v", err)
	}
	var back []*events.Event
	if err := q.Subscribe(t.Context(), topics.AgentInbox(id), "probe",
		func(_ context.Context, ev *events.Event) queue.Result {
			back = append(back, ev)
			return queue.Ack()
		}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	long := wakeSaying(t, strings.Repeat("<", 1<<20))
	queue.Prioritize(long)
	mail := []*events.Event{long, wakeSaying(t, "And did you see it?")}
	if err := e.park(t.Context(), "ceo", mail); err != nil {
		t.Fatalf("park: %v", err)
	}
	if len(back) != len(mail) {
		t.Fatalf("%d letters came back, want %d", len(back), len(mail))
	}
	for i, ev := range back {
		sent, before := wakeSays(t, mail[i])
		got, after := wakeSays(t, ev)
		if got != sent || len(after) > len(before)+1<<10 {
			t.Errorf("letter %d went back with %d bytes of %d, its text the same: %v", i, len(after), len(before),
				got == sent)
		}
	}
}
