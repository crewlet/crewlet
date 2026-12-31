package engine

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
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

// carriedWhole is a text of sign that a wake carries whole, and one at most a KiB
// longer that it does not, both as JSON writes them, where sign takes takes bytes.
func carriedWhole(t *testing.T, sign string, takes int) (short, over string) {
	t.Helper()
	long := strings.Repeat(sign, 1<<20/takes)
	short, over = "", long
	for len(over)-len(short) > 1<<10/takes {
		n := (len(short) + len(over)) / 2
		if text, _ := wakeSays(t, wakeSaying(t, long[:n])); text == long[:n] {
			short = long[:n]
		} else {
			over = long[:n]
		}
	}
	return short, over
}

// A TURN HOLDS EVERY TEXT ITS WAKE CARRIES, and every text it could hold is carried
// whole. Its state takes the text three times in the share it has of its run's record, and
// what the turn was asked once more, cut ([types.MaxTurnAsked]). So a text that no turn
// could hold is cut, and to a size that leaves half a MiB for the rest of the turn's
// context; and the longest one carried whole all but fills the share by itself, in
// whatever box the turn's job runs.
//
// Mutations: cut nothing, or cut to the bound, and the turn of the cut text is refused or
// has no room; raise notify's bound, leave out what was asked, or keep the text once more on
// the state, and the turn of a text carried whole is refused; lower the bound, or keep the
// text once less, and a turn that is full has room to spare.
func TestATurnHoldsEveryTextItsWakeCarries(t *testing.T) {
	t.Parallel()
	if notify.MaxWakeText != sandbox.ExecuteStateBytes {
		t.Errorf("a wake's text may weigh %d in the turn it starts, whose state has %d", notify.MaxWakeText,
			sandbox.ExecuteStateBytes)
	}
	for sign, takes := range map[string]int{"a": 1, "<": 6} {
		t.Run(sign, func(t *testing.T) {
			t.Parallel()
			short, over := carriedWhole(t, sign, takes)
			// 4 KiB less, for what else there is on the state of a turn that has no more.
			longest, cut := wakeSaying(t, short[:len(short)-4<<10/takes]), wakeSaying(t, over)
			for _, cell := range config.Placements {
				full, held := wholeTurn(t, longest, cell)
				if room := sandbox.ExecuteStateBytes - full; !held || room > 16<<10 {
					t.Errorf("%s: the turn of the longest text carried whole parked %v with %d bytes to spare", cell,
						held, room)
				}
				state, held := wholeTurn(t, cut, cell)
				if room := sandbox.ExecuteStateBytes - state; !held || room < 1<<19-8<<10 {
					t.Errorf("%s: the turn of a cut text parked %v with %d bytes to spare, want half a MiB", cell,
						held, room)
				}
				t.Logf("%s: the state takes %d bytes with the longest text carried whole, and %d with a cut one", cell,
					full, state)
			}
			_, whole := wakeSays(t, wakeSaying(t, short))
			_, less := wakeSays(t, cut)
			if len(whole) >= notify.MaxWakeText || len(less) >= len(whole) {
				t.Errorf("the letters take %d bytes whole and %d cut, want both under %d", len(whole), len(less),
					notify.MaxWakeText)
			}
			t.Logf("whole up to %d characters, its letter %d bytes; cut, %d", len(short), len(whole), len(less))
		})
	}
}

// NO TURN EVER GOT TO ITS END ON A TEXT THAT IS CUT, in whatever box its job runs and
// however soon that ends: every turn parks behind its job before anything collects it, so
// the bound takes from no turn what it had. The same text, cut, is worked to the end.
//
// Mutation: lower notify's bound, and a turn gets to its end on a text that is cut.
func TestNoTurnGotToItsEndOnATextThatIsCut(t *testing.T) {
	t.Parallel()
	_, over := carriedWhole(t, "a", 1)
	cut := wakeSaying(t, over)
	for _, cell := range config.Placements {
		t.Run(string(cell), func(t *testing.T) {
			t.Parallel()
			if state, ended := wholeTurn(t, uncut(t, cut, over), cell); ended {
				t.Errorf("the turn of all %d characters got to its end with a state of %d bytes", len(over), state)
			}
			if _, ended := wholeTurn(t, cut, cell); !ended {
				t.Errorf("the turn of the text as it is cut did not get to its end")
			}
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
// letter: 690 KiB of `<` is a delivery of under 1 MB, and carried whole its wake was over
// the 8 MiB that the broker takes, so every try to route it failed until it was given up.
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
	if said, wire := wakeSays(t, <-woken); !strings.Contains(said, "left out the middle of this text here. The whole is 690 KiB long") {
		t.Errorf("a wake of %d bytes does not say what it leaves out", len(wire))
	}
}
