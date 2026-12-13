package inbox_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

func ev(t *testing.T, kind string) *events.Event {
	t.Helper()
	return &events.Event{ID: uuid.New(), Type: kind}
}

func copyOf(e *events.Event) *events.Event {
	dup := *e
	return &dup
}

// healthy is a node that can do the work: every guard passes.
func healthy() inbox.Conditions {
	return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true}
}

func always(string) bool { return true }

func ids(evs []*events.Event) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.ID.String())
	}
	return out
}

func TestAHealthyNodeProceeds(t *testing.T) {
	t.Parallel()
	// The control. Without it every guard assertion below passes for a
	// handler that refuses everything.
	got := inbox.Screen(healthy(), []*events.Event{ev(t, "notification")})
	if got.Action != inbox.ActionProceed {
		t.Errorf("action = %s (%s), want proceed", got.Action, got.Reason)
	}
	if len(got.Events) != 1 {
		t.Errorf("events = %d, want the one delivered", len(got.Events))
	}
}

func TestDedupeRunsBeforeEveryParkingBranch(t *testing.T) {
	t.Parallel()
	// The parking branches REPUBLISH. Deduping after them meant every park
	// pushed the duplicates back onto the topic, so copies multiplied
	// across shed and sandbox cycles instead of holding steady.
	one := ev(t, "notification")
	dup := copyOf(one)
	partition := []*events.Event{one, dup, ev(t, "notification")}

	c := healthy()
	c.TurnEngineReady = false
	got := inbox.Screen(c, partition)
	if got.Action != inbox.ActionPauseAndPark {
		t.Fatalf("action = %s, want pause-and-park", got.Action)
	}
	if len(got.Events) != 2 {
		t.Errorf("parked %d events, want the 2 distinct ones — a park that "+
			"republishes duplicates multiplies them every cycle", len(got.Events))
	}
}

func TestDedupeKeepsConversationOrder(t *testing.T) {
	t.Parallel()
	// The surviving list is a CONVERSATION: one key-partition, read in
	// sequence. Set-ifying or sorting here reorders a thread.
	a, b, c := ev(t, "notification"), ev(t, "notification"), ev(t, "notification")
	got := inbox.Screen(healthy(), []*events.Event{a, b, copyOf(a), c})
	want := []string{a.ID.String(), b.ID.String(), c.ID.String()}
	for i, id := range ids(got.Events) {
		if i >= len(want) || id != want[i] {
			t.Fatalf("order = %v, want first-seen %v", ids(got.Events), want)
		}
	}
	if len(got.Events) != 3 {
		t.Errorf("events = %d, want 3", len(got.Events))
	}
}

func TestAnEmptyPartitionDrops(t *testing.T) {
	t.Parallel()
	for name, evs := range map[string][]*events.Event{
		"nothing":   nil,
		"only nils": {nil, nil},
	} {
		if got := inbox.Screen(healthy(), evs); got.Action != inbox.ActionDrop {
			t.Errorf("%s: action = %s, want drop", name, got.Action)
		}
	}
}

func TestTheGuardsFireInTheDocumentedOrder(t *testing.T) {
	t.Parallel()
	// Each case turns ON one more failure than the last, so what each
	// asserts is that its guard OUTRANKS everything below it. Reordering
	// any pair breaks exactly one of these — which is what makes the
	// sequence, and not just the individual branches, the thing under test.
	for _, tc := range []struct {
		name string
		c    inbox.Conditions
		want inbox.Action
	}{
		{"ownership outranks everything", inbox.Conditions{
			PauseUnknown: true, Paused: true,
		}, inbox.ActionDefer},
		{"an unread pause outranks a pause, the engine, sandbox and posture", inbox.Conditions{
			Owned: true, PauseUnknown: true, Paused: true, SeatHeldBySandbox: true,
		}, inbox.ActionDefer},
		{"a pause outranks the engine, sandbox and posture", inbox.Conditions{
			Owned: true, Paused: true, SeatHeldBySandbox: true,
		}, inbox.ActionPauseAndPark},
		{"no engine outranks sandbox and posture", inbox.Conditions{
			Owned: true, SeatHeldBySandbox: true,
		}, inbox.ActionPauseAndPark},
		{"sandbox outranks posture", inbox.Conditions{
			Owned: true, TurnEngineReady: true, SeatHeldBySandbox: true,
		}, inbox.ActionHoldAndDefer},
		{"posture is last", inbox.Conditions{
			Owned: true, TurnEngineReady: true,
		}, inbox.ActionDefer},
		{"every guard passing proceeds", inbox.Conditions{
			Owned: true, TurnEngineReady: true, AdmitsTriggers: true,
		}, inbox.ActionProceed},
	} {
		got := inbox.Screen(tc.c, []*events.Event{ev(t, "notification")})
		if got.Action != tc.want {
			t.Errorf("%s: action = %s (%s), want %s", tc.name, got.Action, got.Reason, tc.want)
		}
	}
}

// A PAUSED SEAT PARKS AND HOLDS ITS INBOX, UNDER THE PAUSE'S OWN HOLD.
//
// The hold is named because two subsystems gate one inbox and each lifts only
// its own: a pause-and-park that took the no-model hold would be lifted by the
// next apply that brought a model, and the seat a person stopped would start
// again with nobody having resumed it. A seat that is paused AND has no model
// is held under the pause, which is the one of the two only a person lifts.
func TestAPausedSeatParksAndHoldsItsInbox(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]inbox.Conditions{
		"paused":                {Owned: true, TurnEngineReady: true, AdmitsTriggers: true, Paused: true},
		"paused with no engine": {Owned: true, AdmitsTriggers: true, Paused: true},
		"paused and shedding":   {Owned: true, TurnEngineReady: true, Paused: true},
		"paused mid-sandbox": {
			Owned: true, TurnEngineReady: true, AdmitsTriggers: true,
			Paused: true, SeatHeldBySandbox: true, SandboxAwaitsAnswer: true,
		},
	} {
		evs := []*events.Event{ev(t, "notification"), ev(t, "notification")}
		got := inbox.Screen(c, evs)
		if got.Action != inbox.ActionPauseAndPark {
			t.Fatalf("%s: action = %s (%s), want pause-and-park", name, got.Action, got.Reason)
		}
		if got.Hold != inbox.HoldSeatPaused {
			t.Errorf("%s: hold = %q, want %q — the pause's own hold, which only a "+
				"resume lifts", name, got.Hold, inbox.HoldSeatPaused)
		}
		if len(got.Events) != len(evs) {
			t.Errorf("%s: parked %d of %d events — a park that drops one loses mail",
				name, len(got.Events), len(evs))
		}
		// NOTHING IS OFFERED to a parked executor either: an answer waits
		// behind a pause like any other mail, because resuming it is work.
		if got.OfferAsSandboxAnswer {
			t.Errorf("%s: a paused seat offered its mail to a parked executor", name)
		}
	}
	// And the no-model park keeps its own.
	if got := inbox.Screen(inbox.Conditions{Owned: true, AdmitsTriggers: true},
		[]*events.Event{ev(t, "notification")}); got.Hold != inbox.HoldNoTurnEngine {
		t.Errorf("no-model park hold = %q, want %q", got.Hold, inbox.HoldNoTurnEngine)
	}
}

// A HELD COMPANY PARKS EVERY SEAT'S MAIL UNDER THE HOLD'S OWN KEY, which only
// lifting the hold releases: under the no-model key the next apply bringing a
// model would start the work the host stopped, under the pause's a person's
// resume would. A seat a person paused keeps the pause's key, so lifting the
// hold does not start the seat that person stopped. Nothing is offered to a
// parked executor: resuming one is new work.
func TestAHeldCompanyParksEverySeatsMailUnderTheHold(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]inbox.Conditions{
		"held":                {Owned: true, TurnEngineReady: true, AdmitsTriggers: true, Held: true},
		"held with no engine": {Owned: true, AdmitsTriggers: true, Held: true},
		"held and shedding":   {Owned: true, TurnEngineReady: true, Held: true},
		"held mid-sandbox": {Owned: true, TurnEngineReady: true, AdmitsTriggers: true,
			Held: true, SeatHeldBySandbox: true, SandboxAwaitsAnswer: true},
	} {
		evs := []*events.Event{ev(t, "notification"), ev(t, "notification")}
		got := inbox.Screen(c, evs)
		if got.Action != inbox.ActionPauseAndPark || got.Hold != inbox.HoldCompany {
			t.Fatalf("%s: screening = %s under %q (%s), want a park under %q", name, got.Action,
				got.Hold, got.Reason, inbox.HoldCompany)
		}
		if len(got.Events) != len(evs) || got.OfferAsSandboxAnswer {
			t.Errorf("%s: parked %d of %d events, offered as an answer %t", name, len(got.Events),
				len(evs), got.OfferAsSandboxAnswer)
		}
	}
	paused := inbox.Screen(inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true,
		Paused: true, Held: true}, []*events.Event{ev(t, "notification")})
	if paused.Hold != inbox.HoldSeatPaused {
		t.Errorf("a paused seat of a held company is held under %q, want the pause's %q",
			paused.Hold, inbox.HoldSeatPaused)
	}
	if got := inbox.Screen(inbox.Conditions{Owned: true, PauseUnknown: true, Held: true},
		[]*events.Event{ev(t, "notification")}); got.Action != inbox.ActionDefer {
		t.Errorf("an unread hold = %s, want a defer", got.Action)
	}
}

// A NODE THAT HAS NOT READ THE PAUSES YET DEFERS, it neither runs nor parks.
//
// Run, it may start a turn on a seat somebody stopped; parked, it would take a
// pause hold that no resume will ever lift, because nobody paused the seat.
func TestAnUnreadPauseDefersTheDelivery(t *testing.T) {
	t.Parallel()
	c := healthy()
	c.PauseUnknown = true
	got := inbox.Screen(c, []*events.Event{ev(t, "notification")})
	if got.Action != inbox.ActionDefer || !got.NoteDeferred || got.Hold != "" {
		t.Errorf("screening = %+v, want a noted defer that takes no hold", got)
	}
}

func TestSandboxOutranksPostureSoAClarificationBehavesTheSameEverywhere(t *testing.T) {
	t.Parallel()
	// Stated separately from the table because it is the one ordering with
	// a user-visible consequence rather than an internal one: a seat
	// mid-sandbox is already held, so its mail reaching a SHEDDING node must
	// behave exactly as it does on a healthy one — the sandbox hold, which
	// the run's own end lifts, rather than a posture deferral, which the
	// seat host's renew lifts while the run is still going.
	c := inbox.Conditions{Owned: true, TurnEngineReady: true, SeatHeldBySandbox: true, AdmitsTriggers: false}
	if got := inbox.Screen(c, []*events.Event{ev(t, "notification")}); got.Action != inbox.ActionHoldAndDefer ||
		got.Hold != inbox.HoldSandbox {
		t.Errorf("action = %s hold = %q, want hold-and-defer under the sandbox hold", got.Action, got.Hold)
	}
}

// A RUN WAITING FOR A PERSON DOES NOT PARK ITS SEAT, AND STILL CLAIMS FIRST.
//
// This is the case the screening could not express while one field answered
// both questions. A parked run frees its seat by design — the answer arrives
// on the seat's own inbox, and a person can take days — so the reply comes
// through the ORDINARY path looking like any other message. Offered only from
// the park, the match ran exclusively while the seat was HELD, which is the
// one state a parked run is never in: no clarification answer ever reached the
// run that asked, and every box waited out its pause TTL instead.
func TestAnOpenQuestionOffersTheDeliveryOnTheOrdinaryPath(t *testing.T) {
	t.Parallel()
	c := healthy()
	c.SandboxAwaitsAnswer = true
	got := inbox.Screen(c, []*events.Event{ev(t, "notification")})
	if got.Action != inbox.ActionProceed {
		t.Fatalf("action = %s (%s), want proceed — a run waiting on a person "+
			"holds nothing", got.Action, got.Reason)
	}
	if !got.OfferAsSandboxAnswer {
		t.Error("the delivery was not offered to the run that is waiting for it, " +
			"so the answer is consumed as an unrelated turn")
	}
	if len(got.Events) != 1 {
		t.Errorf("events = %d, want the one to offer", len(got.Events))
	}
}

// A HELD SEAT HOLDS AND DEFERS, AND REPUBLISHES NOTHING.
//
// A park would requeue the delivery onto the inbox it came from, and the
// never-stopped consumer would fetch the copy at once, looping every message
// for the length of the run. What reaches here raced the coordinator's sandbox
// hold or found it refused: the hold is named so the dispatcher asks again, the
// delivery is deferred to keep its place at the head, and the deferral is noted
// so the next renew lifts the quiesce, leaving the hold as the one stop.
//
// AND NOTHING IS OFFERED, even with another of the seat's runs waiting for a
// person: the answer is offered first when the run stops holding the seat.
func TestAHeldSeatHoldsAndDefersAndRepublishesNothing(t *testing.T) {
	t.Parallel()
	c := healthy()
	c.SeatHeldBySandbox = true
	c.SandboxAwaitsAnswer = true
	got := inbox.Screen(c, []*events.Event{ev(t, "notification")})
	if got.Action != inbox.ActionHoldAndDefer || got.Hold != inbox.HoldSandbox || !got.NoteDeferred {
		t.Fatalf("screening = %+v, want a noted hold-and-defer under the sandbox hold", got)
	}
	if got.Result().Outcome != queue.OutcomeDefer {
		t.Errorf("outcome = %v, want a deferral that keeps the delivery at the head", got.Result().Outcome)
	}
	if len(got.Events) != 0 {
		t.Errorf("the screening handed back %d events to requeue", len(got.Events))
	}
	if got.OfferAsSandboxAnswer {
		t.Error("a held seat offered its mail as an answer")
	}
}

// NOTHING ELSE IS OFFERED. Every other outcome either has no run to answer or
// consumes nothing, and offering a delivery a seat was never able to read
// would answer somebody's question with a message that went nowhere.
func TestOnlyASeatWithADetachedRunOffersItsDelivery(t *testing.T) {
	t.Parallel()
	shedding := inbox.Conditions{Owned: true, TurnEngineReady: true, SandboxAwaitsAnswer: true}
	for name, c := range map[string]inbox.Conditions{
		"no detached run at all": healthy(),
		"not owned here":         {SandboxAwaitsAnswer: true},
		"no turn engine":         {Owned: true, SandboxAwaitsAnswer: true},
		// A DEFER CONSUMES NOTHING and stops the consumer, so the answer
		// is still on the inbox to be offered when the posture clears.
		"shedding": shedding,
		// AND A HELD SEAT, which defers too, under a hold its run lifts.
		"held by another run": {Owned: true, TurnEngineReady: true, AdmitsTriggers: true,
			SeatHeldBySandbox: true, SandboxAwaitsAnswer: true},
	} {
		if got := inbox.Screen(c, []*events.Event{ev(t, "notification")}); got.OfferAsSandboxAnswer {
			t.Errorf("%s: the delivery was offered as a clarification answer", name)
		}
	}
}

func TestEveryDeferRecordsThatTheConsumerStopped(t *testing.T) {
	t.Parallel()
	// Ownership freshness refuses inside an ordinary heartbeat window on a
	// perfectly healthy node — nothing detaches, nothing changes hands, so
	// nothing else would ever un-quiesce the consumer. Without the note the
	// seat goes deaf for the life of the process the first time a batch
	// lands in that window.
	for name, c := range map[string]inbox.Conditions{
		"not owned": {},
		"shedding":  {Owned: true, TurnEngineReady: true},
	} {
		got := inbox.Screen(c, []*events.Event{ev(t, "notification")})
		if got.Action != inbox.ActionDefer {
			t.Fatalf("%s: action = %s, want defer", name, got.Action)
		}
		if !got.NoteDeferred {
			t.Errorf("%s: a defer did not record that the consumer stopped", name)
		}
		if got.Reason == "" {
			t.Errorf("%s: a defer carried no reason", name)
		}
	}
	// AND THE HELD SEAT'S DEFERRAL, for the same reason: its hold, not the
	// quiesce, is what keeps the delivery waiting, and a quiesce nobody
	// noted would outlast the hold — a seat whose run settled and whose
	// inbox never resumed.
	held := healthy()
	held.SeatHeldBySandbox = true
	if got := inbox.Screen(held, []*events.Event{ev(t, "notification")}); !got.NoteDeferred {
		t.Error("a held seat's deferral did not record that the consumer stopped")
	}
	// A park is not a defer and must NOT quiesce: it acks once its requeue
	// has landed, and the no-model park's pause belongs to the engine, which
	// lifts it when a model arrives — not the seat host's to resume.
	c := healthy()
	c.TurnEngineReady = false
	if got := inbox.Screen(c, []*events.Event{ev(t, "notification")}); got.NoteDeferred {
		t.Error("a park asked the host to quiesce the consumer")
	}
}

func TestOnlyADeferReachesTheQueueAsADefer(t *testing.T) {
	t.Parallel()
	// A park acks only AFTER its requeue lands, which the caller sequences.
	// Mapping it to a Defer here would stop the consumer on a seat that is
	// merely busy.
	deferred := inbox.Screen(inbox.Conditions{}, []*events.Event{ev(t, "notification")})
	if deferred.Result().Outcome != queue.OutcomeDefer {
		t.Errorf("a defer mapped to %v", deferred.Result().Outcome)
	}
	c := healthy()
	c.TurnEngineReady = false
	parked := inbox.Screen(c, []*events.Event{ev(t, "notification")})
	if parked.Result().Outcome != queue.OutcomeAck {
		t.Errorf("a park mapped to %v, want an ack", parked.Result().Outcome)
	}
}

func TestTheWorkKeyComesFromConstituentIDs(t *testing.T) {
	t.Parallel()
	// A coalesced digest is minted fresh on every merge, so a key taken
	// from it would differ on every redelivery and match nothing. Keying on
	// the constituents is what makes a redelivery recognisable.
	a, b := ev(t, "notification"), ev(t, "notification")
	first := inbox.Route([]*events.Event{a, b}, always)
	second := inbox.Route([]*events.Event{a, b}, always)
	if first.WorkKey == "" {
		t.Fatal("no work key was derived")
	}
	if first.WorkKey != second.WorkKey {
		t.Errorf("the same constituents keyed differently: %q vs %q", first.WorkKey, second.WorkKey)
	}
	if third := inbox.Route([]*events.Event{a}, always); third.WorkKey == first.WorkKey {
		t.Error("a different constituent set produced the same key")
	}
}

func TestOnlyLedgeredTypesContributeToTheKey(t *testing.T) {
	t.Parallel()
	// A type the ledger never writes cannot be looked up by it, so
	// including it produces a key matching nothing — the turn then reruns
	// on every redelivery.
	ledgered := ev(t, "notification")
	other := ev(t, "internal")
	only := func(kind string) bool { return kind == "notification" }

	with := inbox.Route([]*events.Event{ledgered, other}, only)
	without := inbox.Route([]*events.Event{ledgered}, only)
	if with.WorkKey != without.WorkKey {
		t.Errorf("a non-ledgered event changed the key: %q vs %q", with.WorkKey, without.WorkKey)
	}
	// But it still gets DISPATCHED — it is not ledgered, not irrelevant.
	if len(with.Events) != 2 {
		t.Errorf("dispatch dropped the non-ledgered event: %d events", len(with.Events))
	}
}

func TestAPartitionWithNoLedgeredEventsKeysToNothing(t *testing.T) {
	t.Parallel()
	// An empty key is the documented "a turn with no ledgerable trigger",
	// which skips the guard because there is nothing to collapse. It must
	// not be a hash of nothing that then collides with every other such
	// turn.
	never := func(string) bool { return false }
	if got := inbox.Route([]*events.Event{ev(t, "internal")}, never); got.WorkKey != "" {
		t.Errorf("work key = %q, want empty", got.WorkKey)
	}
}

func TestOnlyAMultiEventPartitionCoalesces(t *testing.T) {
	t.Parallel()
	// A single event dispatches exactly as it did before batching existed.
	if got := inbox.Route([]*events.Event{ev(t, "notification")}, always); got.Coalesce {
		t.Error("a single event was routed for coalescing")
	}
	if got := inbox.Route([]*events.Event{ev(t, "notification"), ev(t, "notification")}, always); !got.Coalesce {
		t.Error("a multi-event partition was not routed for coalescing")
	}
}

func TestTheDegradedPathRunsTheHeadAndRequeuesTheTail(t *testing.T) {
	t.Parallel()
	a, b, c := ev(t, "notification"), ev(t, "notification"), ev(t, "notification")
	head, tail, key := inbox.Degraded([]*events.Event{a, b, c}, always)

	if len(head) != 1 || head[0] != a {
		t.Errorf("head = %v, want the first event", ids(head))
	}
	if len(tail) != 2 || tail[0] != b || tail[1] != c {
		t.Errorf("tail = %v, want the rest in order", ids(tail))
	}
	// The head's key is the HEAD'S ALONE. Recording the partition's key
	// would mark the tail worked while its copies are still on the queue
	// waiting to be.
	if want := inbox.WorkKeyFor([]*events.Event{a}, always); key != want {
		t.Errorf("head key = %q, want the head's own %q", key, want)
	}
	if partition := inbox.WorkKeyFor([]*events.Event{a, b, c}, always); key == partition {
		t.Error("the head was recorded under the whole partition's key")
	}
}

func TestDegradingAnEmptyPartitionIsNotAPanic(t *testing.T) {
	t.Parallel()
	head, tail, key := inbox.Degraded(nil, always)
	if head != nil || tail != nil || key != "" {
		t.Errorf("got %v / %v / %q, want nothing", head, tail, key)
	}
}

// THE INSTANT A UNIT OF WORK BEGAN IS DERIVED FROM THE SAME EVENTS AS ITS KEY,
// and it is the EARLIEST of them.
//
// Every operation id a turn derives from the key carries this instant as its
// mint time, and the state log refuses to decide again an operation minted
// before its node adopted a donated snapshot — so the instant is read as a
// lower bound on when the work could first have written anything. A later one
// reads a re-run after an adoption as a new operation and decides it twice; an
// event the key does not count cannot move it, or two dispatches of one unit of
// work would carry two instants for one key.
func TestWhenAUnitOfWorkBeganIsItsEarliestKeyedEvent(t *testing.T) {
	t.Parallel()
	at := func(e *events.Event, minutes int) *events.Event {
		e.Timestamp = time.Date(2026, 9, 1, 8, minutes, 0, 0, time.UTC)
		return e
	}
	first := at(ev(t, "notification"), 10)
	later := at(ev(t, "notification"), 20)
	unkeyed := at(ev(t, "chatter"), 1)
	keyed := func(kind string) bool { return kind == "notification" }

	got := inbox.WorkSinceFor([]*events.Event{later, unkeyed, first}, keyed)
	if !got.Equal(first.Timestamp) {
		t.Fatalf("the work began at %s, want the earliest keyed event's %s — "+
			"an event the key does not count must not move it", got, first.Timestamp)
	}
	if routed := inbox.Route([]*events.Event{later, first}, keyed); !routed.WorkSince.Equal(first.Timestamp) {
		t.Fatalf("Route carries %s, want %s", routed.WorkSince, first.Timestamp)
	}
	if none := inbox.WorkSinceFor([]*events.Event{unkeyed}, keyed); !none.IsZero() {
		t.Fatalf("a dispatch with no keyed event began at %s, want the zero "+
			"instant beside its empty key", none)
	}
}
