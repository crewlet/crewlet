package engine

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// closedMeet is a stored meet lead called with eng and ops joined and qa
// declined, closed by closer on its own outcome, and the store holding it.
func closedMeet(t *testing.T, closer string) (*meet.Store, meet.Meet) {
	t.Helper()
	now := time.Now().UTC()
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1",
		LaunchID: "launch-1"}, Summary: "settle the release"}, []meet.Participant{
		{Seat: "eng", State: meet.StateCalled}, {Seat: "ops", State: meet.StateCalled},
		{Seat: "qa", State: meet.StateCalled}}, now)
	for _, seat := range []string{"eng", "ops"} {
		if err == nil {
			m, _, err = m.Join(seat, meet.HowStarted, "", "turn-"+seat, now)
		}
	}
	if err == nil {
		m, _, err = m.Decline("qa", meet.ReasonAtCapacity, now)
	}
	if err == nil {
		m, err = closedBy(m, closer)
	}
	if err != nil {
		t.Fatalf("the meet: %v", err)
	}
	s := meet.NewStore(coordmem.NewFleet())
	if err := s.Create(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	return s, m
}

// A POST THAT CITES ITS SEAT'S CLOSED MEET IS WHERE THE OUTCOME WAS POSTED,
// from any run of the seat's, recorded and published once: a seat posts the
// outcome after its close, in that run or a later one, and comments on the same
// work again. A post that cites no meet, or another seat's meet, is a post.
//
// Mutation: open a run's bridge telling nobody of its posts, record a post on
// a meet it does not cite, take any seat's, or publish one that moved nothing,
// and this goes red.
func TestAPostCitingItsSeatsMeetIsWhereTheOutcomeWasPosted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := memory.New()
	if err := q.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
	runs := sandbox.NewCoordStore(coordmem.NewFleet(), unmeasuredFleet)
	for seat, turn := range map[string]string{"lead": "lead-later", "eng": "eng-turn"} {
		if _, err := runs.BeginLaunch(ctx, sandbox.PendingRun{TurnID: turn, AgentHandle: seat, Role: seat,
			Harness: "claude-code", WorkKey: "work-" + seat, CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
			t.Fatalf("BeginLaunch %s: %v", turn, err)
		}
	}
	meets, m := closedMeet(t, "lead")
	e := &Engine{backends: &Backends{Queue: q}, meets: meets, runSteers: &runSteers{store: runs},
		bridge: bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
			Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com"})}
	_ = e.bridge.Handler() // mounted, or the bridge opens no session
	seat := &org.Role{Name: "Lead", DeclaredHandle: "lead"}
	surface := tools.NewSurface("execute", tools.NewRegistry().Snapshot(), nil).ForTurn(&turnctx.Turn{
		RunID: "lead-later", Seat: seat, Org: &org.Organization{Name: "Acme", Roles: []*org.Role{seat}}})
	ledger := newBridgeLedger(&appendingStore{})
	session := &mcpbridge.Session{RunID: "lead-later", Handle: "lead", Role: seat.Name, Surface: surface, Ledger: ledger}
	if _, err := e.openBridge(ctx, session, ledger, nil, sandbox.OpenedJob{LaunchID: "launch-1"}); err != nil {
		t.Fatalf("openBridge: %v", err)
	}
	t.Cleanup(func() { e.bridge.Close("lead-later") })
	short, task := m.ID.String()[:8], named.Item("t-1", "ENG-1")
	post := func(turn, words string) {
		t.Helper()
		if err := ledger.Record(ctx, turn, mcpbridge.Call{Call: tools.Call{Name: "comment_on_work"},
			Posted: tools.Posted{On: task, Words: words}}); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	for name, c := range map[string]struct{ turn, words string }{
		"citing no meet":         {"lead-later", "Two parts, as agreed."},
		"citing something else":  {"lead-later", "Two parts, as of 0123abcd."},
		"another seat's answer":  {"eng-turn", "Agreed on meet " + short + "."},
		"a run no record is of":  {"gone-turn", "Meet " + short + ": two parts."},
		"a meet nobody recorded": {"lead-later", "Meet d5e5c5fc-2a13-4f6e-9c3b-7a1f0e6d2b44: two parts."},
	} {
		post(c.turn, c.words)
		if got, err := meets.Get(ctx, m.ID); err != nil || got.OutcomePosted != nil {
			t.Errorf("after a post %s the outcome is on %+v, %v; want nowhere", name, got.OutcomePosted, err)
		}
	}
	for range 2 {
		post("lead-later", "**Meet "+short+"**: two parts.")
	}
	got, err := meets.Get(ctx, m.ID)
	if err != nil || got.OutcomePosted == nil || *got.OutcomePosted != (meet.Ref{Kind: named.WorkItem, ID: "t-1"}) {
		t.Fatalf("after lead's post the outcome is on %+v, %v; want the task", got.OutcomePosted, err)
	}
	var rows []types.MeetOutcomePosted
	for _, ev := range q.History() {
		if r, ok := events.DataAs[*types.MeetOutcomePosted](ev); ok {
			rows = append(rows, *r)
		}
	}
	want := types.MeetOutcomePosted{MeetID: m.ID, Seat: "lead", On: task, TurnID: "lead-later", WorkKey: "work-lead"}
	if len(rows) != 1 || rows[0] != want {
		t.Errorf("the posts published %+v, want %+v once", rows, want)
	}
}

// A CALL'S POST IS TOLD OF ONCE ITS RECORD LANDS, AND ONLY THEN: told of a call
// whose record the bridge asks for again, the same post would be told of at
// every ask; a call that posted nothing tells of nothing.
//
// Mutation: tell before the record lands, or of every call, and this goes red.
func TestACallsPostIsToldOfOnceItsRecordLands(t *testing.T) {
	t.Parallel()
	post := tools.Posted{On: named.Item("t-1", "ENG-1"), Words: "Two parts."}
	for name, c := range map[string]struct {
		job    string
		posted tools.Posted
		want   int
	}{
		"a recorded post":                     {"launch-1", post, 1},
		"a post the run's log did not take":   {"launch-2", post, 0},
		"a recorded call that posted nothing": {"launch-1", tools.Posted{}, 0},
	} {
		var told []tools.Posted
		l := &bridgeLedger{store: &appendingStore{}, posted: func(_ context.Context, run string, p tools.Posted) {
			if run != "run-1" {
				t.Errorf("%s was told of as run %q's", name, run)
			}
			told = append(told, p)
		}}
		l.bind(sandbox.OpenedJob{LaunchID: c.job})
		if err := l.Record(t.Context(), "run-1", mcpbridge.Call{Call: tools.Call{Name: "comment_on_work"},
			Posted: c.posted}); err != nil {
			t.Fatalf("%s: Record: %v", name, err)
		}
		if len(told) != c.want || c.want == 1 && told[0] != c.posted {
			t.Errorf("%s was told of as %+v, want %d of %+v", name, told, c.want, c.posted)
		}
	}
}
