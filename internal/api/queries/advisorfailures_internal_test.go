package queries

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/issuereport"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// recordOf is payload as the event log keeps it, published at.
func recordOf(t *testing.T, at time.Time, payload interface{ EventType() string }) store.EventRecord {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	tags := store.ExtractTags(body)
	return store.EventRecord{ID: fmt.Sprintf("%s@%d", tags["turn_id"], at.UnixMicro()), Type: payload.EventType(),
		Category: "system", Time: at, AgentID: tags["agent_id"], WorkKey: tags["work_key"], Tags: tags, Payload: body}
}

// A TURN COUNTS WHERE IT ENDED ITS WORK FAILED, once, by the newest of its ends: its
// completion or its run being lost. One whose messages went back to its seat ended
// nothing, however often they are tried, and nor did a segment its own turn
// completes again; the engine says both. Rounds that ran out count by what the last
// run failed on, and by nothing where it did not fail. What another class or nobody
// raises is left out.
//
// Mutations, each red: count a turn whose messages went back; count a segment that
// parked; read no lost run; count both ends of one turn, or the older of them; take
// running out of rounds for a cause; take any failed run of a turn for its last;
// count a seat off the chart.
func TestATurnCountsWhereItEndedItsWorkFailed(t *testing.T) {
	t.Parallel()
	s, ceo := acmeSources(t)
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC().Truncate(time.Microsecond)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	at := func(when time.Time, payload interface{ EventType() string }) {
		t.Helper()
		if err := db.Events().Append(t.Context(), recordOf(t, when, payload)); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(id, kind string) types.AgentTurnCompleted {
		return types.AgentTurnCompleted{Agent: ceo, WorkKey: "w-1", TurnID: id, Failed: kind != "", ErrorKind: kind}
	}
	back := func(c types.AgentTurnCompleted) types.AgentTurnCompleted { c.WillRetry = true; return c }
	parked := func(c types.AgentTurnCompleted) types.AgentTurnCompleted { c.Suspended = true; return c }
	run := func(id, kind string) types.ExecutorCollected {
		return types.ExecutorCollected{Agent: ceo, TurnID: id, Failed: kind != "", ErrorKind: kind}
	}
	lost := func(id, reason, kind string) types.ExecutorFailed {
		return types.ExecutorFailed{Agent: ceo, WorkKey: "w-1", TurnID: id, Reason: reason, ErrorKind: kind}
	}

	// TRIED AGAIN until it was given up, on another cause at the end, and tried
	// again until a turn finished it.
	at(ago(5*time.Hour+2*time.Second), back(turn("t-again-1", "oversize")))
	at(ago(5*time.Hour+time.Second), back(turn("t-again-2", "request_refused")))
	at(ago(5*time.Hour), turn("t-again-3", "request_refused"))
	at(ago(6*time.Hour), back(turn("t-mended-1", "request_refused")))
	at(ago(5*time.Hour+30*time.Minute), turn("t-mended-2", ""))
	// ENDED A MOMENT AGO, and still trying.
	at(ago(time.Minute), turn("t-late", "depth_cap"))
	at(ago(30*time.Second), back(turn("t-trying", "request_refused")))
	// OUT OF ROUNDS, over a last run that failed, that did not, and for memory.
	at(ago(9*time.Hour), run("t-stall", "launch_failed"))
	at(ago(8*time.Hour), run("t-stall", "resume_refused"))
	at(ago(7*time.Hour), turn("t-stall", "stall"))
	at(ago(9*time.Hour), run("t-sent-back", "launch_failed"))
	at(ago(8*time.Hour), run("t-sent-back", ""))
	at(ago(7*time.Hour), turn("t-sent-back", "max_iter"))
	at(ago(8*time.Hour), run("t-memory", types.ExecutorErrorOutOfMemory))
	at(ago(7*time.Hour), turn("t-memory", "stall"))
	// ITS RUN LOST, for a reason of the box's, of the turn's own, and of a person's,
	// after a segment that parked or broke without ending it.
	at(ago(11*time.Hour), parked(turn("t-lost", "")))
	at(ago(10*time.Hour), lost("t-lost", types.ExecutorFailureCollect, ""))
	at(ago(13*time.Hour), parked(turn("t-resumed", "request_refused")))
	at(ago(12*time.Hour), lost("t-resumed", types.ExecutorFailureResumeFailing, "server"))
	at(ago(12*time.Hour), lost("t-removed", types.ExecutorFailureItemFinished, ""))
	// A SEGMENT THAT BROKE and whose turn then worked.
	at(ago(13*time.Hour), parked(turn("t-worked", "server")))
	at(ago(12*time.Hour), turn("t-worked", ""))
	// ENDED TWICE: its record's row outlived it, and a recovery pass reaped that.
	at(ago(15*time.Hour), turn("t-reaped", "request_refused"))
	at(ago(14*time.Hour), lost("t-reaped", types.ExecutorFailureAbandoned, ""))
	// ANOTHER CLASS'S, OFF THE CHART, AND BEFORE THE WEEK.
	at(ago(4*time.Hour), turn("t-limit", llm.KindRateLimit.String()))
	gone := turn("t-gone", "request_refused")
	gone.Agent = "a-gone"
	at(ago(4*time.Hour), gone)
	at(ago(8*24*time.Hour), turn("t-old", "request_refused"))

	s.Events = eventfan.Solo("node-a", db.Events(), s.FleetTime)
	got, err := s.failedTurns(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	want := []advisor.FailedTurn{
		{Seat: "ceo", Turn: "t-late", Kind: "depth_cap", At: ago(time.Minute)},
		{Seat: "ceo", Turn: "t-again-3", Kind: "request_refused", At: ago(5 * time.Hour)},
		{Seat: "ceo", Turn: "t-stall", Kind: "resume_refused", At: ago(7 * time.Hour)},
		{Seat: "ceo", Turn: "t-lost", Kind: types.ExecutorFailureCollect, At: ago(10 * time.Hour)},
		{Seat: "ceo", Turn: "t-resumed", Kind: "server", At: ago(12 * time.Hour)},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the week's work ended on %+v\nwant %+v", got, want)
	}
}

// missingNode is a fleet's event log whose answer to the reads partial picks is
// missing a node, and whose records cannot be read whole where torn.
type missingNode struct {
	FleetEvents
	partial func(q store.ListQuery) bool
	torn    bool
}

func (m missingNode) List(ctx context.Context, q store.ListQuery) (eventfan.Listing, eventfan.Coverage, error) {
	listing, coverage, err := m.FleetEvents.List(ctx, q)
	if m.partial != nil && m.partial(q) {
		coverage.Complete = false
	}
	return listing, coverage, err
}

func (m missingNode) ByID(ctx context.Context, id string) (store.EventRecord, eventfan.Coverage, error) {
	if m.torn {
		return store.EventRecord{}, eventfan.Coverage{}, errors.New("no node answered")
	}
	return m.FleetEvents.ByID(ctx, id)
}

// HOW THE WEEK'S WORK ENDED IS READ WHOLE OR NOT AT ALL: a node missing from any of
// the reads, a week's or one turn's, leaves the source unread, since what it holds
// may be the end that decides.
//
// Mutations, each red: take a partial look-up for a whole one; drop a look-up's
// error; count a run whose reason could not be read.
func TestHowWorkEndedIsReadWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	s, ceo := acmeSources(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	stalled := recordOf(t, now.Add(-3*time.Hour), types.AgentTurnCompleted{Agent: ceo, TurnID: "t-1",
		Failed: true, ErrorKind: string(types.GuardStall)})
	ran := recordOf(t, now.Add(-4*time.Hour), types.ExecutorCollected{Agent: ceo, TurnID: "t-1", Failed: true,
		ErrorKind: types.ExecutorErrorLaunchFailed})
	lost := recordOf(t, now.Add(-2*time.Hour), types.ExecutorFailed{Agent: ceo, TurnID: "t-2",
		Reason: types.ExecutorFailureCollect})
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	for _, rec := range []store.EventRecord{stalled, ran, lost} {
		if err := db.Events().Append(t.Context(), rec); err != nil {
			t.Fatal(err)
		}
	}
	whole := eventfan.Solo("node-a", db.Events(), s.FleetTime)
	s.Events = missingNode{FleetEvents: whole}
	if got, err := s.failedTurns(t.Context(), now); err != nil || len(got) != 2 {
		t.Fatalf("read %+v, %v, want both turns", got, err)
	}
	for name, events := range map[string]missingNode{
		"the week's completions": {partial: func(q store.ListQuery) bool { return q.Type == stalled.Type }},
		"the week's lost runs":   {partial: func(q store.ListQuery) bool { return q.Type == lost.Type }},
		"a turn's last run":      {partial: func(q store.ListQuery) bool { return q.TurnID == "t-1" && q.Type == ran.Type }},
		"why a run was lost":     {torn: true},
	} {
		events.FleetEvents = whole
		s.Events = events
		if got, err := s.failedTurns(t.Context(), now); err == nil {
			t.Errorf("with %s not read whole, the week reads as %+v", name, got)
		}
	}
}

// held is a week of failed turns whose look-ups wait until they are let go, each
// answering a last run that broke off.
type held struct {
	pagedLog
	mu      sync.Mutex
	waiting int
	let     chan struct{}
}

func (h *held) List(ctx context.Context, q store.ListQuery) (eventfan.Listing, eventfan.Coverage, error) {
	if q.TurnID == "" {
		return h.pagedLog.List(ctx, q)
	}
	h.mu.Lock()
	h.waiting++
	h.mu.Unlock()
	<-h.let
	return eventfan.Listing{Rows: []store.EventRecord{{Type: q.Type,
		Tags: map[string]string{"error_kind": types.ExecutorErrorLaunchFailed}}}}, eventfan.Coverage{Complete: true}, nil
}

// A BAD WEEK IS LOOKED UP A FEW TURNS AT A TIME, however many ran out of rounds, and
// a turn whose own record names its cause not at all. Mutation: look every failure
// up, or ask for them all at once or one at a time, and a count is off.
func TestABadWeekIsLookedUpAFewTurnsAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, ceo := acmeSources(t)
		const stalled, named = 3*endingReads + 1, 5
		now := time.Now().UTC()
		var rows []store.EventRecord
		for i := range stalled + named {
			kind := string(types.GuardStall)
			if i >= stalled {
				kind = "oversize"
			}
			rows = append(rows, recordOf(t, now.Add(-time.Duration(i+1)*time.Minute), types.AgentTurnCompleted{
				Agent: ceo, TurnID: fmt.Sprintf("t-%d", i), Failed: true, ErrorKind: kind}))
		}
		log := &held{pagedLog: newPagedLog(map[string][]store.EventRecord{turnEnded: rows}), let: make(chan struct{})}
		s.Events = log
		var got []advisor.FailedTurn
		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			got, err = s.failedTurns(t.Context(), now)
		}()
		looked := 0
		for {
			synctest.Wait()
			log.mu.Lock()
			waiting := log.waiting
			log.waiting = 0
			log.mu.Unlock()
			if waiting == 0 {
				break
			}
			if want := min(stalled-looked, endingReads); waiting != want {
				t.Errorf("after %d look-ups %d were in flight, want %d", looked, waiting, want)
			}
			looked += waiting
			for range waiting {
				log.let <- struct{}{}
			}
		}
		<-done
		if err != nil || len(got) != stalled+named || looked != stalled {
			t.Errorf("read %d turns in %d look-ups, %v, want %d in %d", len(got), looked, err, stalled+named, stalled)
		}
	})
}

// constantsIn is the value of every constant of a file of the engine's whose
// name or type opens with prefix, in the file's order.
func constantsIn(t *testing.T, file, prefix string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), filepath.FromSlash(file), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	ast.Inspect(parsed, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		typed, _ := spec.Type.(*ast.Ident)
		for i, name := range spec.Names {
			if i >= len(spec.Values) || (!strings.HasPrefix(name.Name, prefix) && (typed == nil || typed.Name != prefix)) {
				continue
			}
			if lit, isLit := spec.Values[i].(*ast.BasicLit); isLit && lit.Kind == token.STRING {
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, value)
			}
		}
		return true
	})
	if len(out) == 0 {
		t.Fatalf("%s declares no %s: the walk read nothing", file, prefix)
	}
	return out
}

// EVERY KIND A TURN CAN FAIL WITH IS SORTED ONCE: this class raises it, another
// class reads it off a better record, the engine's own issue reports take it, it
// is a server's own failure, which no company setting stops, or it is no failure
// to raise. The kinds are read out of the engine's source, so a new one is red
// here until somebody says whose it is.
//
// Mutations, each red: declare a guard, a run's error, a run's loss, a harness's
// kind, a condition or a sandbox class and sort it nowhere; raise a kind that is
// somebody else's; raise a word that is no kind.
func TestEveryKindOfFailureIsSortedOnce(t *testing.T) {
	t.Parallel()
	classes := map[string]advisor.Class{
		types.ExecutorErrorOutOfMemory:                               advisor.ClassSandboxOutOfMemory,
		types.ExecutorErrorMaxTurns:                                  advisor.ClassRoundCap,
		types.ExecutorErrorTurnCapExceeded:                           advisor.ClassRoundCap,
		"budget_exhausted":                                           advisor.ClassBudgetStopped,
		llm.KindRateLimit.String():                                   advisor.ClassModelLimit,
		llm.KindAuth.String():                                        advisor.ClassModelsCredential,
		builtin.SandboxKindPrefix + string(sandbox.WhyConfiguration): advisor.ClassSandboxUnstartable,
		builtin.SandboxKindPrefix + string(sandbox.WhySignInAddress): advisor.ClassSignInAddress,
	}
	reports := map[string]issuereport.Class{
		types.ErrorKindUnclassified:               issuereport.ClassFailureLoop,
		types.ErrorKindPanicked:                   issuereport.ClassEnginePanicked,
		string(types.GuardUnhandledException):     issuereport.ClassEnginePanicked,
		types.ExecutorFailureResumeBroken:         issuereport.ClassEnginePanicked,
		types.ExecutorFailureNoExecuteState:       issuereport.ClassRunStranded,
		types.ExecutorFailureSuspensionUnrecorded: issuereport.ClassRunStranded,
		types.ExecutorFailureStateRetired:         issuereport.ClassRunStranded,
	}
	others := map[string]string{
		string(types.GuardStall):           "read by what the turn's last run failed on",
		string(types.GuardMaxIter):         "read by what the turn's last run failed on",
		types.ExecutorFailureResumeFailing: "read by what the resume failed on, which its record names",
		types.ExecutorFailureAbandoned:     "a server stopped with the run in hand",
		types.ExecutorFailureClaimStranded: "the coordination store failed twice in a row",
		runner.StoppedKind:                 "a person ended the turn",
		types.ExecutorFailureSeatRemoved:   "a person took the seat away",
		types.ExecutorFailureItemFinished:  "the work was finished or removed",
		llm.KindCancelled.String():         "its caller gave the call up",
		builtin.KindStateLogWriteRefused:   "one write no server could make, whatever the settings",
	}
	kinds := []string{"budget_exhausted", runner.StoppedKind, types.ErrorKindUnclassified, types.ErrorKindPanicked}
	kinds = append(kinds, constantsIn(t, "../../events/types/turn.go", "GuardKind")...)
	kinds = append(kinds, constantsIn(t, "../../events/types/executor.go", "ExecutorError")...)
	kinds = append(kinds, constantsIn(t, "../../events/types/executor.go", "ExecutorFailure")...)
	kinds = append(kinds, constantsIn(t, "../../agent/builtin/conditionkind.go", "Kind")...)
	for k := llm.KindFatal; k == llm.KindFatal || k.String() != llm.KindFatal.String(); k++ {
		kinds = append(kinds, k.String())
	}
	for _, why := range sandbox.Whys {
		kinds = append(kinds, builtin.SandboxKindPrefix+string(why))
	}
	for _, kind := range kinds {
		var whose []string
		if advisor.RaisesFailure(kind) {
			whose = append(whose, string(advisor.ClassTurnFailed))
		}
		if class, ok := classes[kind]; ok {
			whose = append(whose, string(class))
			if !slices.Contains(advisor.EvidenceClasses(), class) {
				t.Errorf("%q is left to %s, which the Advisor does not raise", kind, class)
			}
		}
		if report, ok := reports[kind]; ok {
			whose = append(whose, string(report))
		}
		if why, ok := others[kind]; ok {
			whose = append(whose, why)
		}
		// A SANDBOX'S CLASS IS SORTED BY NAME: the engine calls it the server's too,
		// and the company's settings are what start its boxes.
		if builtin.InfrastructureKind(kind) && !strings.HasPrefix(kind, builtin.SandboxKindPrefix) {
			whose = append(whose, "a server's own failure")
		}
		if len(whose) != 1 {
			t.Errorf("%q is sorted as %q, want it sorted once", kind, whose)
		}
	}
	for _, kind := range slices.Concat(advisor.FailureKinds(), slices.Sorted(maps.Keys(classes)),
		slices.Sorted(maps.Keys(reports)), slices.Sorted(maps.Keys(others))) {
		if !slices.Contains(kinds, kind) {
			t.Errorf("%q is sorted and is no kind the engine records", kind)
		}
	}
}
