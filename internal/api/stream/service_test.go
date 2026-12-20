package stream_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/tokens"
)

func newService(t *testing.T, opts stream.Options) (*stream.Service, *stream.Client) {
	t.Helper()
	s := buildService(t, opts)
	c := stream.NewClient(reader)
	s.Hub().Register(c)
	return s, c
}

// health stands in for `api.Health`, which this package carries to the wire
// without reading into but its status — so any value the function returns is
// what reaches the tab, and a case can assert it came through untouched.
type health struct {
	Status       string
	InFlight     int
	ShuttingDown bool
}

// NodeStatus is the one fact a socket's posture is decided from.
func (h health) NodeStatus() string { return h.Status }

// buildService fills every required function a case leaves unset with the
// answer a node with no company gives, so a case names only what it is about.
func buildService(t *testing.T, opts stream.Options) *stream.Service {
	t.Helper()
	if opts.Now == nil {
		opts.Now = func() time.Time { return clock }
	}
	if opts.Health == nil {
		opts.Health = func() stream.Health { return health{Status: "ok"} }
	}
	if opts.Posture == nil {
		opts.Posture = func(stream.Health) stream.FramePosture { return stream.FrameLive }
	}
	if opts.Seats == nil {
		opts.Seats = func() tokens.Seats { return tokens.Seats{} }
	}
	if opts.Roster == nil {
		opts.Roster = func() []map[string]any { return nil }
	}
	if opts.Org == nil {
		opts.Org = func() any { return map[string]any{} }
	}
	if opts.Tools == nil {
		opts.Tools = func() any { return nil }
	}
	if opts.Schedules == nil {
		opts.Schedules = func() any { return []any{} }
	}
	if opts.Chart == nil {
		// NO CHART, which every lead relation reads as UNKNOWN: a case
		// about who may watch whom names the chart it means.
		opts.Chart = authz.NoChart{}
	}
	if opts.Holders == nil {
		// NO DIRECTORY, which every login reads as UNKNOWN, for the
		// chart's reason: a case about whose record a login names states
		// the directory it means.
		opts.Holders = blindDirectory{}
	}
	if opts.Placement == nil {
		// NO LEASE READ YET, which claims no seat is unplaced.
		opts.Placement = func() (map[string]bool, error) { return map[string]bool{}, nil }
	}
	// The projection on the SAME clock, as in production where both read
	// the wall clock: the envelopes here are stamped on it, and a live
	// spend window aged on the wall clock would hold none of them.
	s, err := stream.NewService(livestate.New(livestate.WithClock(opts.Now)), opts)
	if err != nil {
		t.Fatalf("stream.NewService: %v", err)
	}
	t.Cleanup(s.Stop)
	return s
}

// EVERY SURFACE FUNCTION IS REQUIRED, and a missing one is refused by name.
//
// The engine beside every API answers each of them. With the health fields
// always present, a missing health function would push a confident zero in
// flight rather than an honest absence, so the constructor is where the mistake
// has to surface.
func TestNewServiceRefusesEveryMissingFunctionByName(t *testing.T) {
	t.Parallel()
	_, err := stream.NewService(livestate.New(), stream.Options{Fleet: fleettime.New(nil, nil)})
	if err == nil {
		t.Fatal("a service with no surface functions was built")
	}
	for _, field := range []string{
		"Health", "Posture", "Seats", "Roster", "Org", "Tools", "Schedules", "Placement",
		"Chart", "Holders",
	} {
		if !strings.Contains(err.Error(), "Options."+field) {
			t.Errorf("the refusal does not name Options.%s: %v", field, err)
		}
	}
}

// blindDirectory is an identity directory that can say nothing — see
// [buildService].
type blindDirectory struct{}

func (blindDirectory) HolderRecord(context.Context, string) (string, error) {
	return "", errors.New("this fixture holds no identity directory")
}

func envelope(etype string, payload map[string]any) livestate.Envelope {
	return livestate.Envelope{
		ID: "e1", Type: etype, Timestamp: "2026-06-14T12:00:00Z",
		Category: "system", Payload: payload,
	}
}

// kindsOf lists the push kinds a client received, in order.
func kindsOf(c *stream.Client) []stream.Kind {
	var out []stream.Kind
	for _, frame := range drain(c) {
		out = append(out, frame.Kind())
	}
	return out
}

func TestIngestPushesTheResultOfApplyingAnEvent(t *testing.T) {
	t.Parallel()
	// A dashboard renders what arrives here; it does not re-derive it from
	// the raw event stream. Every tab used to keep its own copy of the
	// projection, and each drifted its own way.
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	s.Ingest(envelope("agent_phase_started", map[string]any{
		"agent_id": "a-lead", "role": "Lead", "turn_id": "tn-1",
	}))

	got := drain(c)
	var agents *stream.Frame
	for i := range got {
		if got[i].Kind() == stream.KindAgents {
			agents = got[i]
		}
	}
	if agents == nil {
		t.Fatalf("no agents push: %v", kindsOf(c))
	}
	// A LIST of rows, each carrying its own agent id. This test asserted a
	// map keyed by role and passed for it — while store.js guards
	// applyAgents with Array.isArray and DISCARDED every push, so a full
	// turn ran with the seat rendered idle from start to finish. The
	// client is the compatibility reference, so
	// the assertion is written the way the client reads the frame.
	// DECODED FROM THE BYTES, which is what the guard actually sees: the
	// frame is encoded once for a whole posture now, so there is no Go
	// value left on the way to a client to assert about instead.
	var rows []map[string]any
	decodeData(t, agents, &rows)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want the one seat that moved", len(rows))
	}
	if got := rows[0]["agent_id"]; got != "a-lead" {
		t.Errorf("row agent_id = %v; the client keys on this field and drops a "+
			"row without it", got)
	}
	if got := rows[0]["activity"]; got != string(livestate.ActivityWorking) {
		t.Errorf("row activity = %v, want working", got)
	}
}

// A SEAT MOVES BETWEEN NODES ON A LEASE, WHICH PUBLISHES NOTHING, so the
// placement is READ — on the shared tick and on every snapshot — and the seats
// whose state it moved are pushed to every open tab. A read that fails moves
// nothing: an unreachable lease table is not "no node holds anything".
func TestPlacementIsReadAndWhatItMovedIsPushed(t *testing.T) {
	t.Parallel()
	var (
		mu     sync.Mutex
		placed = map[string]bool{"a-lead": true}
		fail   error
	)
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil),
		Placement: func() (map[string]bool, error) {
			mu.Lock()
			defer mu.Unlock()
			return maps.Clone(placed), fail
		},
	})
	s.RefreshPlacement()
	drain(c)

	mu.Lock()
	placed["a-lead"] = false
	mu.Unlock()
	s.RefreshPlacement()
	rows := agentRows(t, drain(c))
	if len(rows) != 1 || rows[0]["agent_id"] != "a-lead" ||
		rows[0]["activity"] != string(livestate.ActivityStopped) {
		t.Fatalf("pushed = %v, want the seat no node holds, by its agent id, stopped", rows)
	}
	if got := rows[0]["stopped_reason"]; got != string(livestate.StoppedUnplaced) {
		t.Errorf("stopped_reason = %v, want unplaced", got)
	}

	// Nothing moved, nothing pushed.
	s.RefreshPlacement()
	if rows := agentRows(t, drain(c)); len(rows) != 0 {
		t.Errorf("an unchanged placement pushed %v", rows)
	}

	// A failed read keeps what was last read.
	mu.Lock()
	placed, fail = map[string]bool{}, errors.New("lease table unreachable")
	mu.Unlock()
	s.RefreshPlacement()
	if rows := agentRows(t, drain(c)); len(rows) != 0 {
		t.Errorf("a failed read moved seats: %v", rows)
	}
	if snap := s.Snapshot(reader)["agents"].([]map[string]any); len(snap) != 0 {
		t.Errorf("snapshot = %v with an empty roster", snap)
	}
}

// A RUN RECORD'S READ-BACK PUSHES THE SEATS IT MOVED, not only the panel: a
// question found by the reconcile makes its seat need somebody on every open
// screen at the moment the panel shows it.
func TestAReconcilePushesTheSeatsItMoved(t *testing.T) {
	t.Parallel()
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil),
		Placement: func() (map[string]bool, error) { return map[string]bool{"a-coder": true}, nil },
	})
	s.RefreshPlacement()
	drain(c)

	s.ReconcileExecutors([]livestate.ExecutorRecord{{Entry: livestate.ExecutorEntry{
		TurnID: "tn-1", AgentID: "a-coder", Role: "Coder", Status: livestate.ExecutorAwaiting,
	}}}, clock)
	rows := agentRows(t, drain(c))
	if len(rows) != 1 || rows[0]["agent_id"] != "a-coder" ||
		rows[0]["activity"] != string(livestate.ActivityNeeds) {
		t.Errorf("pushed = %v, want the seat needing somebody", rows)
	}
}

// agentRows is every row the `agents` pushes among the frames carried, decoded
// from the bytes a client reads.
func agentRows(t *testing.T, got []*stream.Frame) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, frame := range got {
		if frame.Kind() != stream.KindAgents {
			continue
		}
		var rows []map[string]any
		decodeData(t, frame, &rows)
		out = append(out, rows...)
	}
	return out
}

func TestTheEventArrivesBeforeItsConsequences(t *testing.T) {
	t.Parallel()
	// A derived push arriving before the event that caused it would
	// briefly show a consequence with no cause in the feed beside it.
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	s.Ingest(envelope("agent_phase_started", map[string]any{"agent_id": "a-lead", "role": "Lead", "task_id": "t-1"}))

	kinds := kindsOf(c)
	if len(kinds) < 2 {
		t.Fatalf("kinds = %v, want the event and its consequence", kinds)
	}
	if kinds[0] != stream.KindEvent {
		t.Errorf("kinds = %v, want the event first", kinds)
	}
}

func TestAStreamOnlyEventPushesNoFeedRow(t *testing.T) {
	t.Parallel()
	// A progress round updates the live call and must never enter the
	// activity feed — the event store drops it, so a feed carrying it
	// would be one no reload could reproduce.
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	s.Ingest(livestate.Envelope{
		ID: "e1", Type: "agent_turn_progress", Timestamp: "2026-06-14T12:00:00Z",
		Payload: map[string]any{
			"agent_id": "a-lead", "role": "Lead", "turn_id": "tn-1", "phase": "plan", "round_num": 0,
		},
	})
	kinds := kindsOf(c)
	for _, kind := range kinds {
		if kind == stream.KindEvent {
			t.Errorf("kinds = %v: a progress round was pushed as a feed row", kinds)
		}
	}
	if len(kinds) == 0 {
		t.Error("a progress round pushed nothing at all")
	}
}

// A ROW'S ANNOUNCED WRITE GOES OUT AS AN EVENT, to the readers of the row it
// names (an event reaches only an admin, as the turn's read does), and moves
// nothing else: it is the word an open trace asks for its turn again on.
//
// Mutation: push only what Events marks, and nothing is pushed.
func TestARowsAnnouncedWriteIsPushedAsAnEvent(t *testing.T) {
	t.Parallel()
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	s.Ingest(livestate.Envelope{
		ID: "e1", Type: "event_recorded", Timestamp: "2026-06-14T12:00:00Z",
		Payload: map[string]any{"record_id": "r-1", "record_type": "agent_turn_browser_held", "turn_id": "tn-1"},
	})
	if kinds := kindsOf(c); !slices.Equal(kinds, []stream.Kind{stream.KindEvent}) {
		t.Errorf("kinds = %v, want the announced write as an event alone", kinds)
	}
}

func TestAnEventThatMovesNothingPushesNothing(t *testing.T) {
	t.Parallel()
	// Anything not named by the change did not move and is not re-sent.
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	s.Ingest(livestate.Envelope{
		ID: "e1", Type: "agent_turn_progress", Timestamp: "2026-06-14T12:00:00Z",
		// No agent id: the round names no seat and is dropped.
		Payload: map[string]any{"turn_id": "tn-1"},
	})
	if kinds := kindsOf(c); len(kinds) != 0 {
		t.Errorf("kinds = %v, want nothing", kinds)
	}
}

func TestSandboxAndBudgetPushTheirOwnKinds(t *testing.T) {
	t.Parallel()
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})

	s.Ingest(envelope("executor_launched", map[string]any{
		"turn_id": "tn-1", "role": "Coder",
	}))
	if kinds := kindsOf(c); !contains(kinds, stream.KindExecutors) {
		t.Errorf("kinds = %v, want an executors push", kinds)
	}

	s.Ingest(livestate.Envelope{
		ID: "e2", Type: "budget_meters", Timestamp: "2026-06-14T12:00:01Z",
		Payload: map[string]any{"meter_id": "m-1", "seq": 1, "timezone": "UTC",
			"org": map[string]any{"windows": []any{map[string]any{
				"period": "day", "window": "2026-06-14", "used": 5, "limit": 10, "state": "ok",
			}}}},
	})
	if kinds := kindsOf(c); !contains(kinds, stream.KindBudget) {
		t.Errorf("kinds = %v, want a budget push", kinds)
	}

}

// A RECONCILE THAT MOVED THE SET IS PUSHED, and one that did not is not: the
// reconcile is what corrects an open panel after a lost event, and a push every
// interval whether or not anything changed would redraw every panel for nothing.
func TestAReconcilePushesTheSandboxSetOnlyWhenItMoved(t *testing.T) {
	t.Parallel()
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	record := livestate.ExecutorRecord{Entry: livestate.ExecutorEntry{
		TurnID: "tn-1", Role: "Coder", Status: livestate.ExecutorRunning,
	}}
	s.ReconcileExecutors([]livestate.ExecutorRecord{record}, clock)
	if kinds := kindsOf(c); !slices.Equal(kinds, []stream.Kind{stream.KindExecutors}) {
		t.Fatalf("kinds = %v, want one executors push", kinds)
	}
	s.ReconcileExecutors([]livestate.ExecutorRecord{record}, clock.Add(time.Second))
	if kinds := kindsOf(c); len(kinds) != 0 {
		t.Errorf("kinds = %v, want nothing pushed for a reconcile that moved nothing", kinds)
	}
}

func TestSpendIsFoldedOnTheTickAndNotOnThePublishPath(t *testing.T) {
	t.Parallel()
	// The rollup is MARKED here and folded by the shared tick. Aggregating
	// on Ingest would run inside the caller's publish — which on a merged
	// node is the engine's own goroutine, mid-turn, between a model's
	// answer and its tools — so a busy company would pay one aggregation
	// per phase instead of one every tick.
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil), HealthInterval: 10 * time.Millisecond})
	s.Ingest(envelope("agent_phase_completed", map[string]any{
		"agent_id": "a-lead", "role": "Lead", "phase": "plan", "model": "m-1",
		"input_tokens": 6, "output_tokens": 4, "total_tokens": 10,
	}))
	if kinds := kindsOf(c); contains(kinds, stream.KindTokens) {
		t.Fatalf("the rollup was folded on the publish path: %v", kinds)
	}

	s.StartHealthTicks(t.Context())
	var rollup *tokens.Rollup
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && rollup == nil {
		for _, frame := range drain(c) {
			if frame.Kind() == stream.KindTokens {
				var got tokens.Rollup
				decodeData(t, frame, &got)
				rollup = &got
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if rollup == nil {
		t.Fatal("no tokens push ever arrived")
	}
	if rollup.Totals.TotalTokens != 10 || rollup.Totals.Calls != 1 {
		t.Errorf("totals = %+v, want the one folded phase", rollup.Totals)
	}
	if len(rollup.ByPhase) != 1 || rollup.ByPhase[0].Phase != "plan" {
		t.Errorf("by_phase = %+v", rollup.ByPhase)
	}
	// The window, which a reader prints beside the numbers. Two instants
	// an hour apart at least — the projection's own rolling window — rather
	// than a day count that could not name a window ending in the past.
	at, err := time.Parse(time.RFC3339, rollup.Since)
	if err != nil {
		t.Fatalf("since = %q: %v", rollup.Since, err)
	}
	till, err := time.Parse(time.RFC3339, rollup.Until)
	if err != nil {
		t.Fatalf("until = %q: %v", rollup.Until, err)
	}
	if !till.After(at) {
		t.Errorf("window = %s .. %s, want a half-open one with something in it",
			rollup.Since, rollup.Until)
	}
}

// A RECORD AGEING OUT PUSHES THE ROLLUP, with nothing arriving.
//
// The tick folds the rollup only when it moved, and a record leaving the live
// window publishes nothing — so pushed on arrivals alone, every open screen
// kept the company's last busy day under the heading of the day it was in, for
// as long as the company stayed quiet.
func TestARecordAgeingOutPushesTheRollupOnTheTick(t *testing.T) {
	t.Parallel()
	var now atomic.Int64
	now.Store(clock.UnixNano())
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil),
		Now:            func() time.Time { return time.Unix(0, now.Load()).UTC() },
		HealthInterval: 10 * time.Millisecond,
	})
	s.Ingest(envelope("agent_phase_completed", map[string]any{
		"agent_id": "a-lead", "role": "Lead", "phase": "plan", "model": "m-1",
		"total_tokens": 10,
	}))
	s.StartHealthTicks(t.Context())
	if rollup := awaitRollup(t, c); rollup.Totals.TotalTokens != 10 {
		t.Fatalf("totals = %+v, want the one phase folded", rollup.Totals)
	}

	now.Store(clock.Add(livestate.LiveSpendWindow + time.Minute).UnixNano())
	rollup := awaitRollup(t, c)
	if rollup.Totals.TotalTokens != 0 || rollup.Totals.Calls != 0 {
		t.Errorf("totals = %+v, want an empty window a day after its only record", rollup.Totals)
	}
	if want := clock.Add(time.Minute).Format(time.RFC3339); rollup.Since != want {
		t.Errorf("since = %s, want the window cut a day before the clock, at %s", rollup.Since, want)
	}
}

// awaitRollup is the next spend rollup pushed to c, failing the test when none
// arrives within two seconds — two hundred of the cases' ten-millisecond ticks.
// Decoded off the frame's bytes, as the client reads it: the client's store
// takes `.totals` off the data, so a frame whose data did not decode as the
// rollup is a failure here rather than a figure nobody can read.
func awaitRollup(t *testing.T, c *stream.Client) tokens.Rollup {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case frame := <-c.Out():
			if frame.Kind() != stream.KindTokens {
				continue
			}
			var rollup tokens.Rollup
			decodeData(t, frame, &rollup)
			return rollup
		case <-deadline:
			t.Fatal("no tokens push arrived")
			return tokens.Rollup{}
		}
	}
}

func contains(haystack []stream.Kind, needle stream.Kind) bool {
	return slices.Contains(haystack, needle)
}

// --- the snapshot -------------------------------------------------------- //

func TestASnapshotIsBuiltFromMemoryAlone(t *testing.T) {
	t.Parallel()
	// The whole reason the projection exists: a dashboard that rebuilt
	// agent history from the store on every reconnect would take a
	// thirty-day scan per tab, and would lose any call mid-flight while it
	// did.
	s, _ := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	s.Ingest(envelope("agent_phase_started", map[string]any{"agent_id": "a-lead", "role": "Lead", "task_id": "t-1"}))

	snap := s.Snapshot(reader)
	for _, key := range []string{"health", "agents", "events", "executors", "tokens", "budget"} {
		if _, present := snap[key]; !present {
			t.Errorf("snapshot is missing %q", key)
		}
	}
	events, _ := snap["events"].([]livestate.FeedRow)
	if len(events) != 1 {
		t.Errorf("snapshot events = %v", events)
	}
}

// --- the shared health tick ---------------------------------------------- //

func TestTheHealthTickIsSharedAndKeepsTicking(t *testing.T) {
	t.Parallel()
	// ONE timer for the whole service. What it keeps honest is the same
	// answer for every tab, so a timer per client would multiply identical
	// work by however many people happened to be watching.
	//
	// On an injected interval, as Options.HealthInterval exists for: a case
	// waiting out the production five seconds measures nothing more, and
	// that the default IS the production value is
	// TestAnUnsetIntervalTicksAtTheProductionCadence's.
	s := buildService(t, stream.Options{Fleet: fleettime.New(nil, nil),
		Health:         func() stream.Health { return health{Status: "ok", InFlight: 3} },
		HealthInterval: 20 * time.Millisecond,
	})

	a, b := stream.NewClient(reader), stream.NewClient(reader)
	s.Hub().Register(a)
	s.Hub().Register(b)
	s.StartHealthTicks(t.Context())
	// A second call must not start a second timer.
	s.StartHealthTicks(t.Context())

	for name, c := range map[string]*stream.Client{"a": a, "b": b} {
		select {
		case frame := <-c.Out():
			if frame.Kind() != stream.KindHealth {
				t.Errorf("%s received %q, want a health tick", name, frame.Kind())
			}
			var got health
			decodeData(t, frame, &got)
			if got.InFlight != 3 {
				t.Errorf("%s health = %#v", name, got)
			}
		case <-time.After(2 * time.Second): // a hundred ticks
			t.Fatalf("%s never received a health tick", name)
		}
	}
}

func TestTheSnapshotCarriesTheEnginesOwnHealth(t *testing.T) {
	t.Parallel()
	// The snapshot and the tick answer from the same function, so a tab
	// that connects mid-drain sees the drain at once rather than on the
	// next tick.
	s, _ := newService(t, stream.Options{Fleet: fleettime.New(nil, nil),
		Health: func() stream.Health {
			return health{Status: "shutting_down", InFlight: 2, ShuttingDown: true}
		},
	})
	got, _ := s.Snapshot(reader)["health"].(health)
	if got.Status != "shutting_down" || got.InFlight != 2 || !got.ShuttingDown {
		t.Errorf("health = %#v, want the engine's own answer", got)
	}
}

func TestStartingTheTickTwiceStartsOneTimer(t *testing.T) {
	t.Parallel()
	// A second call is ordinary, and a second TIMER would double every
	// tab's health traffic and leave one of them running past Stop, since
	// only the later one is the one Stop knows about.
	const interval = 20 * time.Millisecond
	s := buildService(t, stream.Options{Fleet: fleettime.New(nil, nil), HealthInterval: interval})
	c := stream.NewClient(reader)
	s.Hub().Register(c)

	s.StartHealthTicks(t.Context())
	s.StartHealthTicks(t.Context())
	s.StartHealthTicks(t.Context())

	const windows = 10
	time.Sleep(windows * interval)
	got := len(drain(c))

	// Generous on both sides: what is being told apart is one timer from
	// three, not one tick from two.
	if got > 2*windows {
		t.Errorf("health ticks = %d over %d intervals, want about %d: "+
			"a repeated start began a second timer", got, windows, windows)
	}
	if got == 0 {
		t.Error("no health ticks at all, so this measured nothing")
	}
}

func TestStoppingEndsTheTickAndTheClients(t *testing.T) {
	t.Parallel()
	s := buildService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	c := stream.NewClient(reader)
	s.Hub().Register(c)
	s.StartHealthTicks(t.Context())
	s.Stop()

	// Whatever ticked before the stop drains, and then the channel is
	// closed — which is what releases a transport's writer goroutine.
	closed := false
	for range c.Out() {
	}
	select {
	case _, open := <-c.Out():
		closed = !open
	default:
	}
	if !closed {
		t.Error("Stop left a client's channel open")
	}
	if s.Hub().Clients() != 0 {
		t.Error("Stop left clients registered")
	}
	// Idempotent: a second Stop returns rather than closing a closed channel.
	s.Stop()
}

func TestACancelledContextEndsTheTick(t *testing.T) {
	t.Parallel()
	s := buildService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	ctx, cancel := context.WithCancel(context.Background())
	s.StartHealthTicks(ctx)
	cancel()
	// Stop must still return rather than waiting on a goroutine that has
	// already left through the other door.
	done := make(chan struct{})
	go func() { defer close(done); s.Stop() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop hung after the tick's context was cancelled")
	}
}

// A PUBLISHED COMPANY RE-SENDS EVERY COMPANY-DERIVED PUSH, by the kinds this
// package declares.
//
// The roster, the org tree, the tool catalogue and the schedules come from the
// company and no event ever corrects them, so each is sent whole on every
// publish. The kinds are this package's own constants, named by the one method
// that sends them: the one caller used to spell all four as literals in another
// package, which compiled cleanly the day a constant here was renamed and sent
// a frame the dashboard drops.
func TestAPublishedCompanyReSendsEveryCompanyDerivedPush(t *testing.T) {
	t.Parallel()
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	s.CompanyPublished()
	var got []stream.Kind
	for range 4 {
		select {
		case frame := <-c.Out():
			got = append(got, frame.Kind())
		case <-time.After(5 * time.Second):
			t.Fatalf("a published company re-sent %v, want four pushes", got)
		}
	}
	slices.Sort(got)
	want := []stream.Kind{stream.KindOrg, stream.KindSchedules, stream.KindSeats, stream.KindTools}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("a published company re-sent %v, want %v", got, want)
	}
}

// A CATALOGUE THAT MOVED BETWEEN PUBLISHES RE-SENDS THE CATALOGUE ALONE.
//
// A shared MCP server the engine brought back with other tools is refiled into
// the company already published, and no event corrects the `tools` push, so it
// is re-sent whole — and nothing else is: the roster, the org tree and the
// schedules have not moved, and a re-send of each would redraw every open
// screen for a change to one.
func TestACatalogueChangeReSendsTheCatalogueAlone(t *testing.T) {
	t.Parallel()
	s, c := newService(t, stream.Options{Fleet: fleettime.New(nil, nil)})
	s.ToolsChanged()
	select {
	case frame := <-c.Out():
		if frame.Kind() != stream.KindTools {
			t.Fatalf("a catalogue change sent a %q push, want %q", frame.Kind(), stream.KindTools)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a catalogue change re-sent nothing")
	}
	select {
	case frame := <-c.Out():
		t.Fatalf("a catalogue change also sent a %q push", frame.Kind())
	case <-time.After(100 * time.Millisecond):
	}
}
