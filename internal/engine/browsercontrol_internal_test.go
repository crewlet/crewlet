package engine

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// traceRecords is the run records a case's hold book reads and writes: one
// run, found or not, or an error.
type traceRecords struct {
	run   sandbox.PendingRun
	found bool
	err   error
}

func (r traceRecords) Get(context.Context, string) (sandbox.PendingRun, bool, error) {
	return r.run, r.found, r.err
}

func (r traceRecords) RecordBrowserHold(context.Context, string, sandbox.BrowserHold) (bool, error) {
	return r.found, r.err
}

// publishedHolds is a broker that keeps every event published, with its topic.
type publishedHolds struct {
	mu     sync.Mutex
	topics []string
	events []*events.Event
}

func (p *publishedHolds) Publish(_ context.Context, topic string, ev *events.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.topics, p.events = append(p.topics, topic), append(p.events, ev)
	return nil
}

// A HOLD IS PUBLISHED UNDER ITS RUN'S IDENTITY: a hold the node's controls
// traced is published as its turn's agent_turn_browser_held, its agent, role,
// turn, work key and trace read from the run's record and never the job's own
// names, its source the role, at the end's instant, under an id derived from
// the turn, launch and epoch, so a repeat is one row; it carries the tenure,
// the box's report, or no report where none came, how fast the person's input
// showed, and a hand-back's result and note; a run whose record is gone is
// named by the job's turn and seat; and a record the store could not read
// publishes nothing.
//
// Mutations, each red: publish under the job's own names; draw a fresh id;
// leave a hand-back's result or note, or the latency, off the trace.
func TestAHoldIsPublishedUnderItsRunsIdentity(t *testing.T) {
	t.Parallel()
	run := sandbox.PendingRun{TurnID: "turn-9", AgentID: "agent-7", AgentHandle: "swe", Role: "Engineer",
		WorkKey: "issue-4", TraceID: "trace-1", SpanID: "span-1"}
	launch := uuid.New()
	taken, ended := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC), time.Date(2026, 12, 5, 14, 9, 0, 0, time.UTC)
	tabs := []browser.ReportedTab{{ID: "t2", Title: "Two", Origin: "https://two.example"}}
	held := control.Held{Turn: "turn-9", Seat: "dev", Launch: launch, ArmedAt: taken.Add(time.Second), HeldOff: true,
		Tenure: coord.BrowserControlTenure{Epoch: 3, Holder: coord.BrowserControlHolder{Seat: "jane"},
			TakenAt: taken, EndedBy: coord.ControlReleased, EndedAt: ended},
		Report: &browser.HoldReport{Epoch: 3, Origins: []string{"https://two.example"}, TabsOpened: tabs,
			TabsClosed: tabs, More: 1, ModelRefused: 2, Cut: true, Hubs: 1},
		Latency: &types.HoldLatency{KeyToPaint: &types.LatencyMeasure{Samples: 3, P50MS: 120, P95MS: 180},
			Box: &types.LatencyMeasure{Samples: 4, P50MS: 90, P95MS: 140}}}
	pub := &publishedHolds{}
	book := browserHolds{records: traceRecords{run: run, found: true}, pub: pub}
	for range 2 {
		if err := book.Published(t.Context(), held); err != nil {
			t.Fatal(err)
		}
	}
	id := uuid.NewSHA1(browserHeldNamespace, []byte("turn-9/"+launch.String()+"/"+strconv.Itoa(3)))
	want := &types.AgentTurnBrowserHeld{Agent: "agent-7", AgentHandle: "swe", RoleName: "Engineer",
		TurnID: "turn-9", WorkKey: "issue-4", LaunchID: launch.String(), Epoch: 3, Person: "jane", From: taken,
		To: ended, EndedBy: coord.ControlReleased, ArmedAt: taken.Add(time.Second), AgentHeldOff: true,
		BoxReport: true, ModelRefused: 2, Cut: true, Origins: []string{"https://two.example"}, TabsOpened: tabs,
		TabsClosed: tabs, TabsMore: 1, Hubs: 1,
		Latency: &types.HoldLatency{KeyToPaint: &types.LatencyMeasure{Samples: 3, P50MS: 120, P95MS: 180},
			Box: &types.LatencyMeasure{Samples: 4, P50MS: 90, P95MS: 140}}}
	for i, ev := range pub.events {
		if ev.ID != id || ev.Type != "agent_turn_browser_held" || pub.topics[i] != topics.Event(ev.Type) ||
			ev.Source != "Engineer" || ev.TraceID != "trace-1" || !ev.Timestamp.Equal(ended) ||
			!reflect.DeepEqual(ev.Data, want) {
			t.Errorf("publish %d was %+v on %s carrying %+v, want id %s, source Engineer, trace-1, at %s, %+v", i, ev,
				pub.topics[i], ev.Data, id, ended, want)
		}
	}

	handed := held
	handed.Tenure.Epoch, handed.Tenure.EndedBy = 4, coord.ControlHandedBack
	handed.Result, handed.Note = browser.HandBackCouldnt, "The vendor asks for a code\nsent to the founder."
	if err := book.Published(t.Context(), handed); err != nil {
		t.Fatal(err)
	}
	if got, _ := pub.events[2].Data.(*types.AgentTurnBrowserHeld); got == nil || got.Epoch != 4 ||
		got.EndedBy != coord.ControlHandedBack || got.Result != browser.HandBackCouldnt || got.Note != handed.Note {
		t.Fatalf("a hold handed back was published as %+v, want epoch 4 handed back with jane's result and note",
			got)
	}

	gone := browserHolds{records: traceRecords{}, pub: pub}
	held.Report = nil
	if err := gone.Published(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	got, _ := pub.events[3].Data.(*types.AgentTurnBrowserHeld)
	if got == nil || got.TurnID != "turn-9" || got.AgentHandle != "dev" || got.BoxReport || got.Origins == nil ||
		got.TabsOpened == nil || got.TabsClosed == nil {
		t.Errorf("a hold of a run whose record is gone, unreported, was published as %+v, want the job's turn "+
			"and seat and empty lists", got)
	}
	unread := browserHolds{records: traceRecords{err: errors.New("the store is down")}, pub: pub}
	if err := unread.Published(t.Context(), held); err == nil || len(pub.events) != 4 {
		t.Errorf("a hold whose run's record could not be read was published (%v): %d events", err, len(pub.events))
	}
}

// A HOLD IS KEPT ON ITS RUN'S RECORD AS ITS TENURE STANDS: a node's hold book
// puts a tenure read live on its run's record open, named by its job and
// epoch, held by the holder's seat from the store's instant of the take, and
// completes it with the store's end, a hand-back's with the person's result;
// a record that is gone takes none, which is no failure, so the controls never
// ask it again; a record the store could not write is the book's error, which
// they do; a node with no fleet records keeps none.
//
// Mutations, each red: name the agent's seat as the holder; leave the end or
// a hand-back's result off the hold; fail where the record takes none; drop
// the store's error.
func TestAHoldIsKeptOnItsRunsRecordAsItsTenureStands(t *testing.T) {
	t.Parallel()
	store := sandbox.NewCoordStore(coordmemory.NewFleet(), unmeasuredFleet)
	run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "turn-9", AgentHandle: "swe"},
		sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	taken, ended := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC), time.Date(2026, 12, 5, 14, 9, 0, 0, time.UTC)
	held := control.Held{Turn: "turn-9", Seat: "swe", Launch: uuid.MustParse(run.LaunchID),
		Tenure: coord.BrowserControlTenure{Epoch: 3, Holder: coord.BrowserControlHolder{Seat: "jane"},
			TakenAt: taken}}
	book := browserHolds{records: store, pub: &publishedHolds{}}
	kept := func(state string) []sandbox.BrowserHold {
		t.Helper()
		got, found, err := store.Get(t.Context(), "turn-9")
		if err != nil || !found {
			t.Fatalf("reading the run's record %s: found=%v err=%v", state, found, err)
		}
		holds, _ := got.RoundBrowserHolds()
		return holds
	}
	if err := book.Opened(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	if holds := kept("after the take"); len(holds) != 1 || holds[0].Launch != run.LaunchID ||
		holds[0].Epoch != 3 || holds[0].Seat != "jane" || !holds[0].From.Equal(taken) || holds[0].Ended() {
		t.Fatalf("a tenure read live is on the record as %+v, want jane's at epoch 3 from %s, open", holds, taken)
	}
	held.Tenure.EndedBy, held.Tenure.EndedAt = coord.ControlReleased, ended
	if err := book.Ended(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	if holds := kept("after the end"); len(holds) != 1 || holds[0].EndedBy != coord.ControlReleased ||
		!holds[0].To.Equal(ended) {
		t.Errorf("an ended tenure is on the record as %+v, want the one hold ended released at %s", holds, ended)
	}
	handed := held
	handed.Tenure.Epoch, handed.Tenure.TakenAt = 4, ended
	handed.Tenure.EndedBy, handed.Tenure.EndedAt = coord.ControlHandedBack, ended.Add(time.Minute)
	handed.Result, handed.Note = browser.HandBackDone, "Signed in; the agent can go on."
	if err := book.Ended(t.Context(), handed); err != nil {
		t.Fatal(err)
	}
	if holds := kept("after the hand-back"); len(holds) != 2 || holds[1].Epoch != 4 ||
		holds[1].EndedBy != coord.ControlHandedBack || holds[1].Result != browser.HandBackDone {
		t.Errorf("a tenure handed back is on the record as %+v, want epoch 4 handed back, saying jane did it",
			holds)
	}

	for name, b := range map[string]browserHolds{
		"a record that is gone": {records: traceRecords{}},
		"no fleet records":      {},
	} {
		if err := b.Opened(t.Context(), held); err != nil {
			t.Errorf("a hold kept with %s failed: %v", name, err)
		}
	}
	down := browserHolds{records: traceRecords{err: errors.New("the store is down")}}
	if err := down.Ended(t.Context(), held); err == nil {
		t.Error("a hold the store could not write was kept without an error")
	}
}

// A NODE'S HOLD BOOK NAMES EACH TRACE BY ITS RUN'S RECORD: a node armed with
// its fleet's run records, over a store offering the control class, traces
// the hold a run's end ends as its turn's agent_turn_browser_held under the
// identity the run's record holds, its agent, role, work key and trace, never
// the job's own names alone.
//
// Mutation: arm the node's hold book without the fleet's run records.
func TestANodesHoldBookNamesEachTraceByItsRunsRecord(t *testing.T) {
	t.Parallel()
	leases, fleet := coordmemory.New(), coordmemory.NewFleet()
	if _, err := sandbox.NewCoordStore(fleet, unmeasuredFleet).BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-1",
		AgentID: "agent-7", AgentHandle: "swe", Role: "Engineer", WorkKey: "issue-4", TraceID: "trace-1",
		SpanID: "span-1"}, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	traced := make(chan *events.Event, 1)
	if err := q.Subscribe(t.Context(), topics.Event("agent_turn_browser_held"), "probe",
		func(_ context.Context, ev *events.Event) queue.Result {
			select {
			case traced <- ev:
			default:
			}
			return queue.Ack()
		}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	e := &Engine{bridge: bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key"),
		BaseURL: "https://engine.example.com"}), screenLimits: screen.NewLimits(nil),
		screenPublisher: screenPublisherOn(t, q), screenWires: testScreenWires(), inputWires: testInputWires(),
		answerBudget: queue.NewAnswerBudget(nil), id: "node-a", incarnation: "node-a:" + uuid.NewString(),
		backends: &Backends{Queue: q, Coord: leases, Fleet: fleet}}
	_ = e.bridge.Handler()
	if err := e.armBrowserScreens(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.stopBrowserScreens(context.WithoutCancel(t.Context()))
		e.stopBrowserControls(context.WithoutCancel(t.Context()))
	})
	epoch := takeScreenJobsBrowser(t, leases)
	session := screenSession(&org.Role{Name: "Engineer", DeclaredHandle: "swe"})
	if _, err := e.openBridge(t.Context(), session, newBridgeLedger(nil, nil), nil,
		sandbox.OpenedJob{LaunchID: screenJob, Browser: sandbox.JobBrowserReady}); err != nil {
		t.Fatalf("openBridge: %v", err)
	}
	if hold := heldOnceRead(t, session.Browser); hold.Epoch != epoch {
		t.Fatalf("the job's hub states %+v, want the take's epoch %d", hold, epoch)
	}
	e.bridge.Close(session.RunID)
	ctx, cancel := context.WithTimeout(t.Context(), viewedWithin)
	defer cancel()
	select {
	case ev := <-traced:
		held, _ := events.DataAs[*types.AgentTurnBrowserHeld](ev)
		if held == nil || held.Agent != "agent-7" || held.RoleName != "Engineer" || held.WorkKey != "issue-4" ||
			held.TurnID != "run-1" || held.Epoch != epoch || held.EndedBy != coord.ControlJobEnded ||
			ev.TraceID != "trace-1" || ev.Source != "Engineer" {
			t.Errorf("the run's end traced %+v under trace %q from %q, want agent-7's hold as Engineer on "+
				"issue-4 at epoch %d, ended job_ended, under trace-1", held, ev.TraceID, ev.Source, epoch)
		}
	case <-ctx.Done():
		t.Fatalf("no hold was traced within %s of the run's end", viewedWithin)
	}
}
