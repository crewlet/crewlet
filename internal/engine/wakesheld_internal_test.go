package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// turnsMadeOf is mail as the turns that swe's inbox makes of it, each drain given what the one
// before put off.
func turnsMadeOf(t *testing.T, e *Engine, mail []*events.Event) [][]*events.Event {
	t.Helper()
	bag := queue.Mail[*events.Event]{
		EventOf:    func(ev *events.Event) *events.Event { return ev },
		Attempt:    func(*events.Event) queue.Attempt { return queue.Attempt{Nth: 1, Budget: 25} },
		Size:       func(ev *events.Event) int { return encoded(ev) },
		FailedWith: func(*events.Event) string { return "" },
	}
	var turns [][]*events.Event
	for len(mail) > 0 {
		left := queue.NewDispatch(mail, notify.KeyOf, bag, e.wakesHeldBy("swe"), &queue.TriedAlone{})
		_, later := left.Gather(nil, 20)
		part, ok := left.Next()
		if !ok || len(turns) > len(mail)+20 {
			t.Fatalf("%d letters are left and no turn takes one", len(mail))
		}
		turns, mail = append(turns, part.Items), later
	}
	return turns
}

// EVERY TURN THAT LONG MESSAGES MAKE CAN BE PARKED, none is left out, and none is cut
// short: a text that comes again takes the room of one, so a ticket sent with each of its
// twenty changes is one turn, and twenty texts of their own are as many as fit.
//
// Mutations, each red: hold whatever a drain brings, and a turn of the twenty texts is
// refused; keep a text sent again as often as it came, and the ticket's turn is; weigh the
// letters on the wire, and the ticket takes many turns.
func TestEveryTurnThatLongMessagesMakeCanBeParked(t *testing.T) {
	t.Parallel()
	ticket := strings.Repeat("a line of a ticket, sent again\n", 102<<10/31)
	for name, tc := range map[string]struct {
		text  func(n int) string
		turns int
	}{
		"one text sent again twenty times": {func(int) string { return ticket }, 1},
		"twenty texts":                     {func(n int) string { return fmt.Sprint("text ", n, "\n") + ticket }, 4},
		"twenty of signs that take six bytes": {func(n int) string {
			return fmt.Sprint("text ", n, " ") + strings.Repeat("<", 40<<10)
		}, 10},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := spendingEngine(t)
			var mail []*events.Event
			for n := range 20 {
				wake := wakeSaying(t, tc.text(n))
				wake.Payload = map[string]any{notify.PartitionField: "one"}
				mail = append(mail, wake)
			}
			turns := turnsMadeOf(t, e, mail)
			if len(turns) != tc.turns {
				t.Errorf("the twenty make %d turns, want %d", len(turns), tc.turns)
			}
			if got := slices.Concat(turns...); !slices.Equal(got, mail) {
				t.Errorf("%d letters had a turn, want each of the twenty in its order", len(got))
			}
			for i, letters := range turns {
				wake := letters[0]
				if len(letters) > 1 {
					wake, _ = mergePartition(e.notifyPrompts(), letters)
				}
				state, held := wholeTurn(t, wake, config.Placements[0])
				if room := sandbox.ExecuteStateBytes - state; !held || room < 500<<10 {
					t.Errorf("turn %d of %d letters parked %v with %d bytes to spare, want 500 KiB at least", i, len(letters), held, room)
				}
				// WHAT WAS WEIGHED IS WHAT IS THERE, but for the turn's own few fields.
				if own := state - e.wakeWeight("swe", wake); own < 0 || own > 8<<10 {
					t.Errorf("turn %d: the state takes %d bytes beside what its wake was weighed at, want 0 to 8 KiB", i, own)
				}
			}
		})
	}
}

// A TEXT SAID AGAIN KEEPS WHO SAID IT, and gives way only where it is longer than the
// sentence in its place.
//
// Mutations, each red: leave the message out; keep the first and not the last; replace
// whatever comes again.
func TestATextSaidAgainKeepsWhoSaidIt(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("the ticket's text ", 10)
	by := func(who, text string) types.InboundInteraction {
		return types.InboundInteraction{Sender: types.CanonicalIdentity{Handle: who}, Body: text}
	}
	got := saidOnce([]types.InboundInteraction{by("ana", long), by("bob", "+1"), by("cto", long+"\n"), by("ana", "+1"), by("bob", "")})
	want := []types.InboundInteraction{by("ana", saidAgain), by("bob", "+1"), by("cto", long+"\n"), by("ana", "+1"), by("bob", "")}
	is, _ := json.Marshal(got)
	if should, _ := json.Marshal(want); string(is) != string(should) {
		t.Errorf("said %s, want %s", is, should)
	}
}

// tooLongToPark is a wake of swe whose prompt alone is more than a parked turn may take,
// as none that was sent through the notification service is.
func tooLongToPark(t *testing.T) *events.Event {
	t.Helper()
	wake := wakeSaying(t, "short")
	n, ok := events.DataAs[*types.ExternalNotification](wake)
	if !ok {
		t.Fatalf("the wake carries %T", wake.Data)
	}
	n.Body = strings.Repeat("x", sandbox.ExecuteStateBytes)
	return wake
}

// A TURN TOO LONG TO PARK IS NOT WORKED: its run is ended, whoever wrote is told, once, and
// its messages are given up with the reason on the record, never run again to the same end.
//
// Mutations, each red: answer that the park was no error, and the turn counts as worked;
// leave out that it is refused for good, and its mail comes back; tell nobody.
func TestATurnTooLongToParkIsToldAndGivenUp(t *testing.T) {
	logs := captureLogs(t)
	e, _ := spendingEngine(t)
	rig := rigRuns(t, e, modelPlayer(t, billingRun))
	e.Company().Config.Providers.LLM = map[string]config.LLMProvider{runnerKey: {RunIn: config.Placements[0]}}
	wake := tooLongToPark(t)
	var record []*events.Event
	var broke error
	d := &Dispatcher{Prompts: e.notifyPrompts,
		Observe: func(_ context.Context, ev *events.Event) { record = append(record, ev) },
		Conditions: func(string) inbox.Conditions {
			return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true, Held: false}
		},
		Turn: func(ctx context.Context, req Request) (turn.Result, error) {
			req.ConversationKey = chatlet.Source + ":room-1:msg-0"
			res, err := e.runTurn(ctx, req)
			broke = err
			return res, err
		},
	}
	if got := d.Dispatch(t.Context(), "swe", []*events.Event{wake}); got.Outcome != queue.OutcomeAck {
		t.Errorf("the delivery ended %+v, want it settled", got)
	}
	if !errors.Is(broke, errTurnTooLong) {
		t.Fatalf("the turn ended with %v, want that it was too long", broke)
	}
	if got := len(rig.started()); got != 1 {
		t.Errorf("the turn launched %d jobs, want one", got)
	}
	var why []string
	for _, ev := range record {
		if skipped, ok := events.DataAs[*types.TurnTriggerSkipped](ev); ok {
			why = append(why, skipped.Reason)
		}
	}
	if len(why) != 1 || !strings.Contains(why[0], errTurnTooLong.Error()) {
		t.Errorf("the record says %q of its message, want once that it was too long", why)
	}
	// NO CHAT RUNS HERE, so what it would have been told is on the log.
	told := 0
	for _, line := range logs.records(t) {
		if detail, _ := line["detail"].(string); line["msg"] == "conversation_notice_unsaid" &&
			strings.Contains(detail, tooLongNotice.what) {
			told++
		}
	}
	if told != 1 {
		t.Errorf("its conversation was told %d times, want once", told)
	}
}
