package engine

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// wakeSaying is the wake of swe that a comment saying text makes at a module's app. A
// COMMENT, since of several whole texts of one ticket a turn shows the last
// ([notify.BodyWholeField]), and here each of them counts.
func wakeSaying(t *testing.T, text string) *events.Event {
	t.Helper()
	o := firstPartyChart(t)
	return routedWake(moduleSource, modulePrompt(), "Somebody commented", "a ticket",
		map[string]string{notify.BodyAuthorField: "mallory"})(t, o, partyRegistry(o), text, anyName)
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

// wholeTurn runs the turn that wake starts to its end, in a box of cell whose job ends at
// once, and says what its state took as it parked. False is a turn whose park was
// refused: its job was launched, and nothing is left that could collect it.
func wholeTurn(t *testing.T, wake *events.Event, cell config.Placement) (int, bool) {
	t.Helper()
	const turnID = "run-1"
	e, _ := spendingEngine(t)
	// A NAME FOR THE BRIDGE, since a box on another machine is refused a loopback address.
	const named = "https://engine.example.com"
	bridge, at := bridgeServedAs(t, named)
	play := modelPlayer(t, billingRun)
	rig := rigRuns(t, e, func(ctx context.Context, req sandbox.RunRequest) sandbox.Result {
		req.MCPServers = maps.Clone(req.MCPServers)
		tools := req.MCPServers[config.ToolServerName]
		tools.URL = strings.Replace(tools.URL, named, at, 1)
		req.MCPServers[config.ToolServerName] = tools
		return play(ctx, req)
	})
	e.bridge, rig.bridge = bridge, bridge
	e.Company().Config.Providers.LLM = map[string]config.LLMProvider{runnerKey: {RunIn: cell}}
	if _, err := e.runTurn(t.Context(), Request{Handle: "swe", WorkKey: "wk-1", RunID: turnID,
		WorkSince: time.Now().UTC(), Events: []*events.Event{wake}}); err != nil {
		t.Fatalf("runTurn: %v", err)
	}
	if got := len(rig.started()); got != 1 {
		t.Fatalf("the turn launched %d jobs, want one", got)
	}
	row, found, err := e.sandbox.Load().pending.Get(t.Context(), turnID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !found || row.Status != sandbox.StatusRunning {
		return 0, false
	}
	if row.Placement != string(cell) {
		t.Fatalf("the job runs in a %s box, want a %s one", row.Placement, cell)
	}
	rig.toItsEnd(t, turnID)
	return len(row.ExecuteState), true
}

// carriedWhole is the longest text of sign that a wake carries whole, and the next longer
// one, which it does not. JSON writes sign in takes bytes.
func carriedWhole(t *testing.T, sign string, takes int) (short, over string) {
	t.Helper()
	long := strings.Repeat(sign, 1<<20/takes)
	short, over = "", long
	for len(over)-len(short) > 1 {
		n := (len(short) + len(over)) / 2
		if text, _ := wakeSays(t, wakeSaying(t, long[:n])); text == long[:n] {
			short = long[:n]
		} else {
			over = long[:n]
		}
	}
	return short, over
}

// A TURN HOLDS EVERY TEXT ITS WAKE CARRIES, in whatever box its job runs. Its state takes
// the text twice in the share it has of its run's record, and what the turn was asked once
// more, cut ([types.MaxTurnAsked]). The longest text carried whole leaves half a MiB
// of that share for the rest of the turn, and so does the next longer one, which is cut: a
// few KiB either way are the turn's own fields.
//
// Mutations: cut nothing, and the turn of the cut text is refused or has less; raise
// notify's bound, leave out what was asked, or keep the text once more on the state, and
// both are or have; lower the bound, cut more than is over, or keep the text once less, and
// one has more.
func TestATurnHoldsEveryTextItsWakeCarries(t *testing.T) {
	t.Parallel()
	for sign, takes := range map[string]int{"a": 1, "<": 6} {
		t.Run(sign, func(t *testing.T) {
			t.Parallel()
			short, over := carriedWhole(t, sign, takes)
			longest, cut := wakeSaying(t, short), wakeSaying(t, over)
			for name, wake := range map[string]*events.Event{"the longest text carried whole": longest,
				"the next longer one": cut} {
				for _, cell := range config.Placements {
					state, held := wholeTurn(t, wake, cell)
					if room := sandbox.ExecuteStateBytes - state; !held || room < 508<<10 || room > 516<<10 {
						t.Errorf("%s: the turn of %s parked %v with %d bytes to spare, want 512 KiB", cell, name,
							held, room)
					}
					t.Logf("%s: the state takes %d bytes with %s", cell, state, name)
				}
				_, letter := wakeSays(t, wake)
				if err := queue.EventFits(topics.AgentInbox(uuid.New()), letter); err != nil ||
					len(letter) >= notify.MaxWakeText {
					t.Errorf("the letter of %s takes %d bytes, want under %d and one its mailbox takes: %v", name,
						len(letter), notify.MaxWakeText, err)
				}
			}
			t.Logf("whole up to %d characters", len(short))
		})
	}
}

// WAKES PUT BACK TOGETHER ARE THE LETTERS THEY WERE, never the one that a turn is given of
// them: two of the longest texts carried whole make a merged wake that no mailbox should
// be handed, and it is made for the turn alone. So the bound each was made within holds
// for what a parked conversation puts back, and what it adds is a mark or two.
//
// Mutation: put the merged wake back in place of the letters it was made of, and one
// comes back, larger than any wake may be.
func TestWakesPutBackTogetherAreTheLettersTheyWere(t *testing.T) {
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
	short, _ := carriedWhole(t, "<", 6)
	mail := []*events.Event{wakeSaying(t, short), wakeSaying(t, short)}
	queue.Prioritize(mail[0])
	merged, ok := mergePartition(notify.NewPrompts(modulePrompt()), mail)
	if !ok {
		t.Fatal("the two wakes make no merged one, so the case proves nothing")
	}
	if _, wire := wakeSays(t, merged); len(wire) <= notify.MaxWakeText {
		t.Fatalf("the merged wake takes %d bytes, so the case proves nothing", len(wire))
	}

	d := &Dispatcher{Park: e.park, Ledgered: inbox.Ledgered,
		Prompts: func() notify.Prompts { return notify.NewPrompts(modulePrompt()) },
		Conditions: func(string) inbox.Conditions {
			return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true, Held: true}
		},
		Turn: func(context.Context, Request) (turn.Result, error) {
			t.Error("a held seat ran a turn")
			return turn.Result{}, nil
		},
	}
	if got := d.Dispatch(t.Context(), "ceo", mail); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Dispatch = %+v, want the mail put back", got)
	}
	if len(back) != len(mail) {
		t.Fatalf("%d letters came back, want %d", len(back), len(mail))
	}
	for i, ev := range back {
		sent, before := wakeSays(t, mail[i])
		got, after := wakeSays(t, ev)
		if got != sent || len(after) > len(before)+1<<10 || len(after) >= notify.MaxWakeText {
			t.Errorf("letter %d went back with %d bytes of %d, its text the same: %v", i, len(after), len(before),
				got == sent)
		}
	}
}

// A BROKER HANDS ITS AGENT WHAT A LONG DELIVERY MADE, and keeps nothing of it as a dead
// letter: 690 KiB of `<` is a delivery of under 1 MB, and carried whole its wake is over
// four times what a mailbox takes, so every try to route it fails until it is given up.
//
// Mutation: cut nothing, and the agent is not woken.
func TestTheBrokerTakesTheWakeOfALongText(t *testing.T) {
	srv, err := jetstream.StartServer(t.Context(), jetstream.Config{StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, NakDelay: time.Millisecond, NakCeiling: 5 * time.Millisecond})
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	t.Cleanup(srv.Shutdown)
	q, err := srv.Client(t.Context())
	if err != nil {
		t.Fatalf("Client: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })

	o := firstPartyChart(t)
	id, _ := o.AgentIDFor(o.AgentSeatByHandle("swe"))
	woken := make(chan *events.Event, 25)
	if err := q.Subscribe(t.Context(), topics.AgentInbox(id), "swe",
		func(_ context.Context, ev *events.Event) queue.Result {
			woken <- ev
			return queue.Ack()
		}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	text := strings.Repeat("<", 690<<10)
	reg := partyRegistry(o)
	svc, err := notify.New(notify.Options{Queue: q, Registry: func() *notify.Registry { return reg },
		Prompts: notify.NewPrompts(modulePrompt()),
		Parsers: []notify.Parser{oneRoute{source: moduleSource, out: notify.Routed{
			Inbound: notify.Inbound{Source: moduleSource, EventType: "comment", Sender: "someone", Body: text},
			To:      notify.Recipient{Handle: "swe"}}}}})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}
	if err := svc.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	delivery := events.New(types.RawWebhook{BodyRaw: []byte(`{"text":"` + text + `"}`),
		Headers: map[string]string{}}, events.NewTrace())
	delivery.Source = moduleSource
	if err := q.Publish(t.Context(), topics.NotificationsInbound, delivery); err != nil {
		t.Fatalf("the broker did not take the delivery, so it proves nothing: %v", err)
	}

	dead := func() (kept int) {
		for _, failed := range []bool{true, false} {
			letters, err := q.DeadLettersOn(t.Context(),
				queue.RetiredTo(topics.NotificationsInbound, notify.InboundGroup, failed))
			if err != nil {
				t.Fatalf("DeadLettersOn: %v", err)
			}
			kept += len(letters)
		}
		return kept
	}
	eventually(t, "the delivery to wake its agent, or to be given up", func() bool {
		return len(woken) > 0 || dead() > 0
	})
	if kept := dead(); kept != 0 || len(woken) != 1 {
		t.Fatalf("the agent was woken %d times and %d deliveries were given up, want one and none", len(woken), kept)
	}
	if said, wire := wakeSays(t, <-woken); !strings.Contains(said, " left out here: the text is 690 KiB long") {
		t.Errorf("a wake of %d bytes does not say what it leaves out", len(wire))
	}
}
