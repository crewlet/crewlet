package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/issuereport"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/queue"
	queuememory "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
)

// reportingEngine is an engine literal whose reporter sends to a counting relay.
func reportingEngine(t *testing.T) (*Engine, *atomic.Int32) {
	t.Helper()
	e, requests := idleReportingEngine(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go e.issueReports.Run(ctx)
	return e, requests
}

// defectsAs is the company's records at one status, by when they were first found.
func defectsAs(t *testing.T, e *Engine, status coord.IssueReportStatus) []issuereport.Row {
	t.Helper()
	rows, err := e.issueReports.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(rows, func(r issuereport.Row) bool { return r.Status != string(status) })
}

// idleReportingEngine is [reportingEngine] with no sender running.
func idleReportingEngine(t *testing.T) (*Engine, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"status":"filed","issue":"https://github.com/crewlet/crewlet/issues/1"}`)
	}))
	t.Cleanup(relay.Close)
	e := &Engine{issueReports: issuereport.New(issuereport.Config{Store: memory.NewFleet(),
		Client: relay.Client(), URL: relay.URL, Origin: issuereport.Origin{Build: issuereport.Build{Version: "v1.2.3",
			Commit: issuereport.CommitHash(strings.Repeat("a", 40)), Go: "go1.27.2", OS: "linux", Arch: "amd64"}}})}
	return e, &requests
}

func companyReporting(enabled bool) *Company {
	cfg := &config.Company{}
	cfg.Diagnostics.IssueReports.Enabled = enabled
	return &Company{Config: cfg}
}

func soon(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// panicAt is a contained panic in the module function named.
func panicAt(function string) *panics.Panic {
	return &panics.Panic{Scope: panics.ScopeTurn, Kind: panics.KindExplicit, Frames: []panics.Frame{
		{Function: "github.com/crewlet/crewlet/internal/engine." + function, File: "some.go", Line: 1}}}
}

// THE REVISION SAYS WHO IS TOLD, on every apply: a default company's defects are its
// own, a revision that sends them reports the next, and the revision after it, or no
// company, keeps them to itself again.
func TestARevisionSaysWhoIsToldOfADefect(t *testing.T) {
	t.Parallel()
	e, requests := reportingEngine(t)
	unsent := func(n int) func() bool {
		return func() bool { return len(defectsAs(t, e, coord.IssueReportUnsent)) == n }
	}

	e.applyIssueReports(t.Context(), companyReporting(false))
	e.issueReports.Panicked(panicAt("first"))
	soon(t, "a default company's own record", unsent(1))

	e.applyIssueReports(t.Context(), companyReporting(true))
	soon(t, "the report", func() bool {
		// AGAIN AT EACH LOOK: one that comes while its last record is still being
		// written is not a second report. SETTLED before the next revision, which
		// makes a report still on its way the company's own again.
		e.issueReports.Panicked(panicAt("first"))
		return requests.Load() == 1 && len(defectsAs(t, e, coord.IssueReportFiled)) == 1
	})

	for i, c := range []*Company{companyReporting(false), nil} {
		e.applyIssueReports(t.Context(), companyReporting(true))
		e.applyIssueReports(t.Context(), c)
		e.issueReports.Panicked(panicAt(fmt.Sprintf("other%d", i)))
		soon(t, "a record of the company's own", unsent(i+1))
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("%d sent, want the one while a revision sent them", got)
	}
}

// A RUNNING SENDER HEARS EVERY PANIC THIS PROCESS CONTAINS, and a stopped one
// none: the observer goes with the sender, so an engine torn down reports nothing.
func TestTheSenderHearsEveryContainedPanicUntilItStops(t *testing.T) {
	e, requests := idleReportingEngine(t)
	e.applyIssueReports(t.Context(), companyReporting(true))
	e.startIssueSender(t.Context())
	t.Cleanup(e.stopIssueSender)
	contain := func(fn func()) {
		defer func() { panics.Recovered(panics.ScopeQueue, recover()) }()
		fn()
	}
	contain(func() { panic("a queue handler broke") })
	soon(t, "the report", func() bool { return requests.Load() == 1 })
	e.stopIssueSender()
	// A sender of the test's own, so a panic the stopped one still heard would go.
	go e.issueReports.Run(t.Context())
	contain(func() { panic("a second defect") })
	time.Sleep(20 * time.Millisecond)
	if got := requests.Load(); got != 1 {
		t.Errorf("a stopped sender's reporter heard a panic: %d sent", got)
	}
}

// THE LAST PROCESS'S CRASH WAITS FOR THE FIRST REVISION, from the node's own disk, so
// a company that sends its reports sends this one, and one that sends none is told
// all the same. Not parallel: crash output is the process's.
func TestALeftCrashIsRecordedByTheFirstRevision(t *testing.T) {
	t.Cleanup(func() { _ = debug.SetCrashOutput(nil, debug.CrashOptions{}) })
	for name, sends := range map[string]bool{"a company that sends": true, "a company that sends none": false} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			kept := filepath.Join(dir, issuereport.NextStartDir)
			if err := os.MkdirAll(kept, 0o700); err != nil {
				t.Fatal(err)
			}
			crash := "panic: assignment to entry in nil map\n\ngoroutine 1 [running]:\n" +
				"github.com/crewlet/crewlet/internal/engine.(*Engine).serve(0x1)\n\t/build/engine/serve.go:7 +0x1\n"
			if err := os.WriteFile(filepath.Join(kept, "crash"), []byte(crash), 0o600); err != nil {
				t.Fatal(err)
			}
			e, requests := reportingEngine(t)
			next, err := issuereport.OpenNextStart(dir, issuereport.Origin{Build: issuereport.Build{Version: "v1.2.3",
				Commit: issuereport.CommitHash(strings.Repeat("a", 40))}})
			if err != nil {
				t.Fatal(err)
			}
			e.nextStart = next
			e.applyIssueReports(t.Context(), nil)
			if _, err := os.Stat(filepath.Join(kept, "crash.left")); err != nil {
				t.Fatalf("no company, and the crash was not left waiting: %v", err)
			}
			e.applyIssueReports(t.Context(), companyReporting(sends))
			want, sent := coord.IssueReportUnsent, int32(0)
			if sends {
				want, sent = coord.IssueReportFiled, 1
			}
			soon(t, "the crash's record", func() bool { return len(defectsAs(t, e, want)) == 1 })
			e.applyIssueReports(t.Context(), companyReporting(sends))
			if left, err := next.Left(); err != nil || left != nil {
				t.Errorf("the crash is still there to read: %+v, %v", left, err)
			}
			if got := requests.Load(); got != sent {
				t.Errorf("%d sent, want %d", got, sent)
			}
		})
	}
}

// ONLY THE ENGINE'S OWN CAUSE IS A DEFECT TO REPORT: a host that cannot be
// reached, a spent plan, a refused key and an outage of the engine's own
// environment dead-letter mail too, and no maintainer can mend them. A message
// whose deliveries all went on hand-backs has no outside cause to name. A lost
// message is reported whether or not its error carried a stamp.
func TestADeadLetterIsReportedOnlyForTheEnginesOwnCause(t *testing.T) {
	t.Parallel()
	unreachable := sandbox.Because(sandbox.WhyProviderUnavailable, errors.New("the box host did not answer"))
	for name, c := range map[string]struct {
		result queue.Result
		want   int32
	}{
		"an unattributed failure": {queue.Nak(errors.New("a nil map somewhere")), 1},
		"a stamped failure":       {queue.Nak(fmt.Errorf("engine: turn: %w", stampedFailure(errors.New("x")))), 1},
		"a busy store":            {queue.Nak(fmt.Errorf("engine: turn: %w", store.ErrBusy)), 0},
		"a full disk": {queue.Nak(fmt.Errorf("engine: turn: %w",
			&os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC})), 0},
		"hand-backs":          {queue.Defer(queue.DeferSeatMoved, "the seat moved"), 1},
		"an unreachable host": {queue.Nak(fmt.Errorf("engine: turn: %w", unreachable)), 0},
		"a spent plan":        {queue.Nak(&llm.Error{Kind: llm.KindRateLimit, Err: errors.New("limit")}), 0},
		"a refused key":       {queue.Nak(&llm.Error{Kind: llm.KindAuth, Err: errors.New("401")}), 0},
		"a provider outage":   {queue.Nak(&llm.Error{Kind: llm.KindServer, Err: errors.New("overloaded")}), 0},
		"a budget":            {queue.Nak(fmt.Errorf("x: %w", toolloop.ErrBudgetExhausted)), 0},
		"a cancelled context": {queue.Nak(context.Canceled), 0},
		"a deadline":          {queue.Nak(context.DeadlineExceeded), 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, requests := reportingEngine(t)
			e.applyIssueReports(t.Context(), companyReporting(true))
			e.reportDeadLetter(t.Context(), "a-seat", c.result)
			if c.want > 0 {
				soon(t, "the report", func() bool { return requests.Load() == c.want })
				return
			}
			time.Sleep(20 * time.Millisecond)
			if got := requests.Load(); got != 0 {
				t.Errorf("%d sent for an outside cause", got)
			}
		})
	}
}

// A DELIVERY'S HEADROOM DECIDES WHETHER ITS HAND-BACK RETIRES A MESSAGE, on what
// the queue states of each message, a spent sibling and a deferral included.
func TestAHandBackRetiresOnlyASpentMessage(t *testing.T) {
	t.Parallel()
	spent, healthy := uuid.New(), uuid.New()
	failing := queue.Nak(errors.New("failed"))
	ev := func(id uuid.UUID) *events.Event { return &events.Event{ID: id} }
	stated := queue.WithHeadroom(context.Background(), []queue.Headroom{{ID: spent, Left: 0}, {ID: healthy, Left: 7}})
	for name, c := range map[string]struct {
		result queue.Result
		evs    []*events.Event
		ctx    context.Context
		want   bool
	}{
		"a spent message handed back":   {failing, []*events.Event{ev(spent)}, stated, true},
		"a spent sibling":               {failing, []*events.Event{ev(healthy), ev(spent)}, stated, true},
		"a deferral of a spent message": {queue.Defer(queue.DeferSeatMoved, "moved"), []*events.Event{ev(spent)}, stated, true},
		"headroom in hand":              {failing, []*events.Event{ev(healthy)}, stated, false},
		"acknowledged":                  {queue.Ack(), []*events.Event{ev(spent)}, stated, false},
		"no headroom stated":            {failing, []*events.Event{ev(spent)}, context.Background(), false},
		"no message":                    {failing, []*events.Event{nil}, stated, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := deadLetters(c.ctx, c.result, c.evs); got != c.want {
				t.Errorf("deadLetters = %v, want %v", got, c.want)
			}
		})
	}
}

// reportTopology names the placement a company's cell resolves to, and a company
// with no sandbox as none.
func TestAReportsTopologyIsTheClosedSets(t *testing.T) {
	t.Parallel()
	got := issuereport.NewTopology(3, string(config.StreamEmbedded), string(config.CoordinationEmbeddedKV), string(config.PlacementContainer))
	want := issuereport.Topology{Nodes: "2-3", Stream: "embedded", Coordination: "embedded-kv", Sandbox: "container"}
	if got != want {
		t.Errorf("topology = %+v, want %+v", got, want)
	}
}

// A NODE WITHOUT `data` SENDS WHAT IT DETECTS: it builds a reporter like any
// other but runs no core, so a sender tied to the core counts and queues for
// nobody.
func TestANodeThatBuildsAReporterRunsItsSender(t *testing.T) {
	t.Parallel()
	boot := config.DefaultBootstrap()
	boot.Node.Roles = []string{"seats"}
	if HoldsEstate(&boot) {
		t.Fatal("the case wants a node without data")
	}
	queue := queuememory.NewBroker().Client()
	e := &Engine{}
	e.startIssueReports(&boot, &Backends{Queue: queue, Fleet: memory.NewFleet()})
	if e.issueReports == nil {
		t.Fatal("a node with a broker and a fleet store built no reporter")
	}
	e.startIssueSender(t.Context())
	soon(t, "the sender to run", e.issueReports.Sending)
	e.stopIssueSender()
	if e.issueReports.Sending() {
		t.Error("the sender outlived its stop")
	}
}

// A NODE WITH NO REPORTER STARTS NOTHING, and stopping what never started is safe:
// a failed boot's teardown comes through here.
func TestNoReporterNoSender(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	e.startIssueSender(t.Context())
	e.stopIssueSender()
	if e.endIssueSender != nil {
		t.Error("a node with no reporter started a sender")
	}
}

// A RESUME THAT KEPT FAILING IS REPORTED ONLY ON THE ENGINE'S OWN KIND, so a run's
// announcement must carry the classifier's word: unwired, it reads as no kind at all
// and that report is never sent, with nothing to say so.
func TestARunsAnnouncementCarriesTheClassifiersWord(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("sandbox.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`FailureKind:\s+runner\.ErrorKind,`).Match(source) {
		t.Error("the coordinator is built without the classifier")
	}
}

// THE FLEET MOVES SEATS WHEN A NODE DRAINS OR BUILDS DIFFER, as the reporter's
// shadow reads it off every node's beat: one build and no drain is settled; a
// draining node, a second build, or a node that does not say its build (an
// older one, or one whose beat carries no status) is moving. Every node's
// alarms are read, whatever it says of its build.
//
// Mutation: drop the build count and the two-build row reads settled; read an
// unsaid build as matching and the silent rows do; skip a draining beat and
// its row does.
func TestTheReportedFleetMovesOnADrainOrASecondBuild(t *testing.T) {
	t.Parallel()
	beat := func(status coord.NodeStatus) map[string]any {
		return map[string]any{"roles": []string{"seats"}, coord.StatusKey: status.Meta()}
	}
	alarmed := coord.NodeStatus{Build: "v1.2.3",
		Alarms:          []coord.AlarmMark{{Kind: "volume_low", Since: time.Now().UTC().Truncate(time.Second)}},
		AlarmsEvaluated: true}
	for name, tc := range map[string]struct {
		beats  map[string]map[string]any
		moving bool
	}{
		"one build":  {map[string]map[string]any{"a": beat(alarmed), "b": beat(coord.NodeStatus{Build: "v1.2.3"})}, false},
		"two builds": {map[string]map[string]any{"a": beat(alarmed), "b": beat(coord.NodeStatus{Build: "v1.2.4"})}, true},
		"a drain":    {map[string]map[string]any{"a": beat(alarmed), "b": beat(coord.NodeStatus{Build: "v1.2.3", Draining: true})}, true},
		"no build": {map[string]map[string]any{"a": beat(coord.NodeStatus{Build: "v1.2.3"}),
			"b": beat(coord.NodeStatus{Alarms: alarmed.Alarms, AlarmsEvaluated: true})}, true},
		"no status": {map[string]map[string]any{"a": beat(alarmed), "b": {"roles": []string{"seats"}}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			backend := memory.New()
			for id, meta := range tc.beats {
				if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(id), coord.AcquireOptions{
					Owner: id + ":1", TTL: time.Hour, Meta: meta}); err != nil {
					t.Fatal(err)
				}
			}
			fleet, err := (&Engine{backends: &Backends{Coord: backend}}).reportFleet(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if fleet.Moving != tc.moving || !slices.Contains(fleet.Alarms, "volume_low") {
				t.Errorf("fleet = %+v, want moving %v with volume_low standing", fleet, tc.moving)
			}
		})
	}
}
