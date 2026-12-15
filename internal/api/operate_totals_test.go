package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
)

// stateTotals answers the totals a case states for one copy, at the usage log
// position it states, or the error it names. No totals case asks any other
// usage read.
type stateTotals struct {
	queries.UsageReads
	totals usage.Totals
	err    error
}

func (s *stateTotals) MeterTotals(context.Context) (usage.Totals, error) { return s.totals, s.err }

// copyAt is a copy holding m, having applied the usage log through seq.
func copyAt(seq uint64, m usage.Meters) *stateTotals {
	return &stateTotals{totals: usage.Totals{Meters: m,
		At: statelog.Position{Stream: "CREWLET_USAGE_LOG", Generation: 1, Seq: seq}}}
}

// failingSeries is a coordination store this node cannot reach.
type failingSeries struct{ coord.UsageTotalsRecords }

func (failingSeries) AgreeUsageTotals(context.Context, coord.UsageTotalsSeries) (coord.UsageTotalsSeries, error) {
	return coord.UsageTotalsSeries{}, coord.ErrUnavailable
}

// totalsWorld is an operate world whose usage totals a case states.
func totalsWorld(t *testing.T, totals *stateTotals, series coord.UsageTotalsRecords) operateWorld {
	t.Helper()
	opts := api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Usage: totals}}
	opts.Operate.Totals = series
	return newOperateWorld(t, opts)
}

// totalsAnswer decodes a 200 body, holding it to the contract's shape: every
// member present, a source and an epoch within their grammars, observed_at in
// UTC, and every meter named, unique, sorted and non-negative.
func totalsAnswer(t *testing.T, got operateCall) api.OperateUsageTotals {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("usage totals answered %d: %s", got.status, got.body)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(got.body), &members); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, name := range []string{"source", "epoch", "observed_at", "meters", "agents"} {
		if _, ok := members[name]; !ok {
			t.Errorf("the answer has no %q: %s", name, got.body)
		}
	}
	var out api.OperateUsageTotals
	if err := json.Unmarshal([]byte(got.body), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var raw struct {
		ObservedAt string `json:"observed_at"`
	}
	_ = json.Unmarshal([]byte(got.body), &raw)
	if at, err := time.Parse(time.RFC3339Nano, raw.ObservedAt); err != nil || at.Location() != time.UTC {
		t.Errorf("observed_at %q is not RFC 3339 in UTC (%v)", raw.ObservedAt, err)
	}
	if len(out.Source) < 1 || len(out.Source) > 253 {
		t.Errorf("source %q is not 1 to 253 characters", out.Source)
	}
	if !regexp.MustCompile(`^[A-Za-z0-9._-]{1,63}$`).MatchString(out.Epoch) {
		t.Errorf("epoch %q is outside its grammar", out.Epoch)
	}
	name := regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	if len(out.Meters) > 32 {
		t.Errorf("%d meters, past the 32 the contract allows", len(out.Meters))
	}
	if !slices.IsSortedFunc(out.Meters, func(a, b api.OperateMeter) int {
		if a.Name == b.Name {
			t.Errorf("meter %q is listed twice", a.Name)
		}
		return compareNames(a.Name, b.Name)
	}) {
		t.Errorf("the meters are not sorted by name: %+v", out.Meters)
	}
	for _, m := range out.Meters {
		if !name.MatchString(m.Name) || m.Total < 0 {
			t.Errorf("meter %+v breaks its contract", m)
		}
	}
	if len(out.Agents) > coord.MaxUsageAgents || out.AgentsElided < 0 {
		t.Errorf("%d agents and %d left out, past the %d the contract allows", len(out.Agents),
			out.AgentsElided, coord.MaxUsageAgents)
	}
	if !slices.IsSortedFunc(out.Agents, func(a, b api.OperateAgent) int {
		if a.AgentID == b.AgentID {
			t.Errorf("agent %q is listed twice", a.AgentID)
		}
		return compareNames(a.AgentID, b.AgentID)
	}) {
		t.Errorf("the agents are not sorted by id: %+v", out.Agents)
	}
	for _, a := range out.Agents {
		if a.AgentID == "" || len(a.AgentID) > coord.MaxUsageAgentID || a.BusySeconds < 0 {
			t.Errorf("agent %+v breaks its contract", a)
		}
	}
	return out
}

// agentsOf is an answer's agents by id.
func agentsOf(out api.OperateUsageTotals) map[string]int64 {
	m := map[string]int64{}
	for _, a := range out.Agents {
		m[a.AgentID] = a.BusySeconds
	}
	return m
}

// agentsSum is the answer's agents' busy seconds summed.
func agentsSum(out api.OperateUsageTotals) int64 {
	var sum int64
	for _, a := range out.Agents {
		sum += a.BusySeconds
	}
	return sum
}

func compareNames(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// totalOf is one meter's total, failing where the answer does not list it.
func totalOf(t *testing.T, out api.OperateUsageTotals, name string) int64 {
	t.Helper()
	for _, m := range out.Meters {
		if m.Name == name {
			return m.Total
		}
	}
	t.Fatalf("the answer does not list %q: %+v", name, out.Meters)
	return 0
}

// EVERY METER IS LISTED, AT ZERO BEFORE USE, with the estate's figure and
// compute seconds rounded down. Mutation: round them, or drop a zero meter.
func TestTheUsageTotalsListEveryMeterAndCarryTheEstatesFigures(t *testing.T) {
	t.Parallel()
	totals := &stateTotals{}
	w := totalsWorld(t, totals, coordmemory.NewFleet())
	before := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	want := []string{api.MeterAgentRuns, api.MeterBusySeconds, api.MeterComputeSeconds, api.MeterLLMInputTokens,
		api.MeterLLMOutputTokens, api.MeterToolCalls, api.MeterBoxSeconds, api.MeterBoxCPUAboveDefault,
		api.MeterBoxMemoryAboveDefault, api.MeterBoxHomeStorage}
	for _, name := range want {
		if got := totalOf(t, before, name); got != 0 {
			t.Errorf("%s before any use = %d, want 0", name, got)
		}
	}
	if len(before.Meters) != len(want) || len(before.Agents) != 0 {
		t.Errorf("the answer lists %d meters and %d agents, want %d and none: %+v", len(before.Meters),
			len(before.Agents), len(want), before)
	}

	totals.totals.Meters = usage.Meters{AgentRuns: 7, BusyMS: 12_999, InputTokens: 40_000, OutputTokens: 900,
		ToolCalls: 600, Agents: map[string]int64{agentA: 30_999, agentB: 2_000}}
	after := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if got := agentsOf(after); len(got) != 2 || got[agentA] != 30 || got[agentB] != 2 {
		t.Errorf("the agents are %+v, want %s at 30 and %s at 2, each rounded down", after.Agents, agentA, agentB)
	}
	for name, want := range map[string]int64{api.MeterAgentRuns: 7, api.MeterComputeSeconds: 12,
		api.MeterBusySeconds: 32, api.MeterLLMInputTokens: 40_000, api.MeterLLMOutputTokens: 900,
		api.MeterToolCalls: 600} {
		if got := totalOf(t, after, name); got != want {
			t.Errorf("%s = %d, want %d", name, got, want)
		}
	}
}

// THE SERIES IS THE STORE'S: every answer names the kept source and epoch, and
// only a renewal moves the epoch. Mutation: mint a series per request.
func TestTheUsageTotalsAreCountedUnderTheStoredSeries(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	w := totalsWorld(t, &stateTotals{}, fleet)
	first := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	again := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if again.Source != first.Source || again.Epoch != first.Epoch {
		t.Errorf("a second answer names %s/%s, want the first's %s/%s", again.Source, again.Epoch,
			first.Source, first.Epoch)
	}
	held, err := fleet.AgreeUsageTotals(context.Background(), coord.MintUsageTotalsSeries(time.Now()))
	if err != nil || held.Source.Value != first.Source || held.Epoch.Value != first.Epoch {
		t.Fatalf("the store holds %+v (%v), want the series answered", held, err)
	}
	if _, err := fleet.RenewUsageTotalsEpoch(context.Background(),
		coord.MintUsageTotalsSeries(time.Now()).Epoch); err != nil {
		t.Fatal(err)
	}
	renewed := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if renewed.Source != first.Source || renewed.Epoch == first.Epoch {
		t.Errorf("after a renewal the answer names %s/%s, want source %s and a new epoch", renewed.Source,
			renewed.Epoch, first.Source)
	}
}

// A NODE THAT CANNOT READ THE TOTALS OR THEIR SERIES ANSWERS 503 unavailable,
// never a partial body.
func TestUsageTotalsANodeCannotReadAreUnavailable(t *testing.T) {
	t.Parallel()
	for name, w := range map[string]operateWorld{
		"no usage domain":      newOperateWorld(t, api.Options{}),
		"an unreadable estate": totalsWorld(t, &stateTotals{err: errors.New("disk I/O error")}, coordmemory.NewFleet()),
		"an unreachable store": totalsWorld(t, &stateTotals{}, failingSeries{}),
	} {
		got := do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential)
		var body map[string]any
		_ = json.Unmarshal([]byte(got.body), &body)
		if got.status != http.StatusServiceUnavailable || body["error"] != "unavailable" {
			t.Errorf("%s: usage totals answered %d %s, want 503 unavailable", name, got.status, got.body)
		}
		for _, member := range []string{"source", "epoch", "meters"} {
			if _, ok := body[member]; ok {
				t.Errorf("%s: the refusal carries %q: %s", name, member, got.body)
			}
		}
	}
}

// A READER MOVING BETWEEN NODES NEVER SEES A TOTAL FALL: a copy behind the one
// that answered last answers the epoch's high-water mark, and a copy ahead of
// it raises the mark. Mutation: answer the copy's own sum.
func TestAReaderMovingBetweenNodesNeverSeesATotalFall(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	ahead := copyAt(100, usage.Meters{AgentRuns: 110, BusyMS: 5_000, InputTokens: 900})
	behind := copyAt(90, usage.Meters{AgentRuns: 100, BusyMS: 4_000, InputTokens: 800})
	a, b := totalsWorld(t, ahead, fleet), totalsWorld(t, behind, fleet)

	first := totalsAnswer(t, do(t, a.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	second := totalsAnswer(t, do(t, b.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if second.Epoch != first.Epoch || totalOf(t, second, api.MeterAgentRuns) != 110 ||
		totalOf(t, second, api.MeterComputeSeconds) != 5 || totalOf(t, second, api.MeterLLMInputTokens) != 900 {
		t.Fatalf("a node whose copy is behind answered %+v after %+v, want the larger totals under one epoch",
			second, first)
	}
	behind.totals = copyAt(130, usage.Meters{AgentRuns: 125, BusyMS: 5_000, InputTokens: 950}).totals
	third := totalsAnswer(t, do(t, b.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	fourth := totalsAnswer(t, do(t, a.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if third.Epoch != first.Epoch || totalOf(t, fourth, api.MeterAgentRuns) != 125 ||
		totalOf(t, fourth, api.MeterLLMInputTokens) != 950 {
		t.Fatalf("after a copy moved ahead the nodes answered %+v then %+v, want 125 runs and 950 tokens from both",
			third, fourth)
	}
}

// A COPY THAT HAS APPLIED THE LOG PAST THE MARK'S POSITION YET HOLDS LESS PROVES
// THE TOTALS WENT BACK, and a new epoch begins at what it holds; a copy merely
// behind never does. Mutation: answer the mark there, or mint on any copy below.
func TestACaughtUpCopyHoldingLessBeginsANewEpoch(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	ahead := copyAt(100, usage.Meters{AgentRuns: 110, InputTokens: 900})
	a := totalsWorld(t, ahead, fleet)
	first := totalsAnswer(t, do(t, a.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))

	restored := copyAt(120, usage.Meters{AgentRuns: 100, InputTokens: 950})
	b := totalsWorld(t, restored, fleet)
	after := totalsAnswer(t, do(t, b.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if after.Epoch == first.Epoch || after.Source != first.Source || totalOf(t, after, api.MeterAgentRuns) != 100 ||
		totalOf(t, after, api.MeterLLMInputTokens) != 950 {
		t.Fatalf("a caught-up copy holding less answered %+v after %+v, want a new epoch at its own totals",
			after, first)
	}
	held, err := fleet.AgreeUsageTotals(context.Background(), coord.MintUsageTotalsSeries(time.Now()))
	if err != nil || held.Epoch.Value != after.Epoch || held.Epoch.Sequence != 120 {
		t.Fatalf("the store holds %+v (%v), want the new epoch and its position", held.Epoch, err)
	}
	again := totalsAnswer(t, do(t, b.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if again.Epoch != after.Epoch {
		t.Errorf("the next answer names epoch %s, want %s: the totals went back once", again.Epoch, after.Epoch)
	}
}

// racingSeries is the coordination store with another node's answer landing
// between each of this node's reads and writes of the mark, `losses` times.
type racingSeries struct {
	*coordmemory.Fleet
	losses, attempts int
}

func (r *racingSeries) SetUsageTotalsEpoch(ctx context.Context, next coord.UsageTotalsMark) (
	coord.UsageTotalsMark, bool, error) {
	r.attempts++
	if r.losses == 0 {
		return r.Fleet.SetUsageTotalsEpoch(ctx, next)
	}
	r.losses--
	held, err := r.Fleet.AgreeUsageTotals(ctx, coord.MintUsageTotalsSeries(time.Now()))
	if err != nil {
		return coord.UsageTotalsMark{}, false, err
	}
	// THE OTHER NODE'S COPY IS AHEAD, at 115, holding five more runs.
	raised := held.Epoch
	raised.Totals = maps.Clone(held.Epoch.Totals)
	raised.Totals[api.MeterAgentRuns] += 5
	raised.Generation, raised.Sequence = 1, 115
	if _, _, err := r.Fleet.SetUsageTotalsEpoch(ctx, raised); err != nil {
		return coord.UsageTotalsMark{}, false, err
	}
	return coord.UsageTotalsMark{}, false, nil
}

// A LOST COMPARE-AND-SET IS TRIED AGAIN over what the other answer wrote, and
// one that never lands is 503 after its eighth attempt, never an unraised
// answer. Mutation: answer without the mark landing, or retry without a bound.
func TestARaceForTheMarkIsTriedAgainAndThenRefused(t *testing.T) {
	t.Parallel()
	series := &racingSeries{Fleet: coordmemory.NewFleet()}
	w := totalsWorld(t, copyAt(100, usage.Meters{AgentRuns: 100}), series)
	first := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))

	series.attempts, series.losses = 0, 1
	w.app = totalsWorld(t, copyAt(110, usage.Meters{AgentRuns: 102}), series).app
	raced := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	// ONE WRITE, LOST: the retry read the other answer's mark, already above
	// this copy, and answered it without writing again.
	if series.attempts != 1 || raced.Epoch != first.Epoch || totalOf(t, raced, api.MeterAgentRuns) != 105 {
		t.Fatalf("after one lost race the answer is %+v over %d write(s), want 105 runs, the other answer's, "+
			"after one", raced, series.attempts)
	}

	series.attempts, series.losses = 0, 1<<20
	w.app = totalsWorld(t, copyAt(120, usage.Meters{AgentRuns: 200}), series).app
	got := do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential)
	if got.status != http.StatusServiceUnavailable || series.attempts != 8 {
		t.Fatalf("a mark that never lands answered %d after %d attempts, want 503 after 8: %s", got.status,
			series.attempts, got.body)
	}
}

// A COPY HOLDING A RECORD IT COULD NOT APPLY IS BEHIND, whatever its checkpoint:
// it reports its applied prefix (internal/usage's MeterTotals), below the mark,
// so it neither mints an epoch nor moves the mark. Mutation: compare its sums.
func TestACopyHoldingARecordItCouldNotApplyNeverBeginsAnEpoch(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	a := totalsWorld(t, copyAt(100, usage.Meters{AgentRuns: 110, InputTokens: 900}), fleet)
	first := totalsAnswer(t, do(t, a.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))

	// CHECKPOINTED AT 120 past a record it retained at 95: applied through 94.
	retaining := copyAt(94, usage.Meters{AgentRuns: 108, InputTokens: 900})
	b := totalsWorld(t, retaining, fleet)
	got := totalsAnswer(t, do(t, b.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	held, err := fleet.AgreeUsageTotals(context.Background(), coord.MintUsageTotalsSeries(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != first.Epoch || totalOf(t, got, api.MeterAgentRuns) != 110 || held.Epoch.Sequence != 100 ||
		held.Epoch.Totals[api.MeterAgentRuns] != 110 {
		t.Fatalf("a copy retaining a record answered %+v and left the mark at %+v, want the epoch and its "+
			"mark unchanged", got, held.Epoch)
	}
}

// Three agents, by their seats' derived ids.
const (
	agentA = "0f0a7c1e-1a2b-5c3d-8e4f-000000000001"
	agentB = "0f0a7c1e-1a2b-5c3d-8e4f-000000000002"
	agentC = "0f0a7c1e-1a2b-5c3d-8e4f-000000000003"
)

// NO AGENT'S BUSY SECONDS EVER FALL, WHICHEVER NODE ANSWERS, AND THE AGENTS SUM
// TO busy_seconds: a copy behind answers each agent's largest answered total,
// and an agent removed from the company, whose seconds a behind copy lacks,
// keeps its total. Mutation: answer each copy's own agents, or sum busy_seconds
// from the copy rather than from the agents answered.
func TestNoAgentsBusySecondsFallAcrossNodesAndTheAgentsSumToTheCompanys(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	ahead := copyAt(100, usage.Meters{Agents: map[string]int64{agentA: 5_500, agentB: 3_999}})
	behind := copyAt(90, usage.Meters{Agents: map[string]int64{agentA: 1_000}})
	a, b := totalsWorld(t, ahead, fleet), totalsWorld(t, behind, fleet)

	first := totalsAnswer(t, do(t, a.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	second := totalsAnswer(t, do(t, b.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if got := agentsOf(second); second.Epoch != first.Epoch || got[agentA] != 5 || got[agentB] != 3 ||
		totalOf(t, second, api.MeterBusySeconds) != 8 || agentsSum(second) != 8 {
		t.Fatalf("a node whose copy is behind answered %+v after %+v, want agent a at 5, b at 3 and "+
			"busy_seconds their sum, 8", second, first)
	}
	// B, REMOVED FROM THE COMPANY, works no more; A and a new C do. The copy
	// answering first lacks B's days, as one that has not caught up does.
	behind.totals = copyAt(95, usage.Meters{Agents: map[string]int64{agentA: 9_000, agentC: 2_100}}).totals
	ahead.totals = copyAt(120, usage.Meters{Agents: map[string]int64{agentA: 9_200, agentB: 3_999,
		agentC: 2_100}}).totals
	third := totalsAnswer(t, do(t, b.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	fourth := totalsAnswer(t, do(t, a.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	for _, out := range []api.OperateUsageTotals{third, fourth} {
		if got := agentsOf(out); out.Epoch != first.Epoch || got[agentA] != 9 || got[agentB] != 3 ||
			got[agentC] != 2 || totalOf(t, out, api.MeterBusySeconds) != 14 || agentsSum(out) != 14 {
			t.Fatalf("after copies moved the nodes answered %+v then %+v, want a 9, b 3 kept, c 2 and "+
				"busy_seconds 14 from both", third, fourth)
		}
	}
}

// AN AGENT A CAUGHT-UP COPY HOLDS LESS OF PROVES THE TOTALS WENT BACK, as a
// meter does. Mutation: compare the meters alone.
func TestACaughtUpCopyHoldingLessOfAnAgentBeginsANewEpoch(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	a := totalsWorld(t, copyAt(100, usage.Meters{AgentRuns: 3, Agents: map[string]int64{agentA: 9_000,
		agentB: 1_000}}), fleet)
	first := totalsAnswer(t, do(t, a.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	b := totalsWorld(t, copyAt(110, usage.Meters{AgentRuns: 3, Agents: map[string]int64{agentA: 4_000,
		agentB: 7_000}}), fleet)
	after := totalsAnswer(t, do(t, b.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if got := agentsOf(after); after.Epoch == first.Epoch || got[agentA] != 4 || got[agentB] != 7 ||
		totalOf(t, after, api.MeterBusySeconds) != 11 {
		t.Fatalf("a caught-up copy holding less of an agent answered %+v after %+v, want a new epoch at "+
			"its own agents", after, first)
	}
}

// THE LIST IS BOUNDED: past coord.MaxUsageAgents the answer lists the largest
// totals and says how many it left out, whose seconds stay in busy_seconds,
// and the mark holds no more than it lists. Mutation: list every agent, or
// drop the left-out agents' seconds from busy_seconds.
func TestTheAgentsListStopsAtItsBoundAndSaysWhatItLeftOut(t *testing.T) {
	t.Parallel()
	agents := map[string]int64{}
	var all int64
	for i := range coord.MaxUsageAgents + 3 {
		ms := int64(1_000 * (i + 1))
		agents[fmt.Sprintf("0f0a7c1e-1a2b-5c3d-8e4f-%012d", i)] = ms
		all += ms / 1000
	}
	fleet := coordmemory.NewFleet()
	w := totalsWorld(t, copyAt(100, usage.Meters{Agents: agents}), fleet)
	got := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	listed := agentsOf(got)
	if len(got.Agents) != coord.MaxUsageAgents || got.AgentsElided != 3 ||
		totalOf(t, got, api.MeterBusySeconds) != all || listed[fmt.Sprintf("0f0a7c1e-1a2b-5c3d-8e4f-%012d", 0)] != 0 {
		t.Fatalf("an estate of %d agents answered %d listed, %d left out and busy_seconds %d, want %d, 3, "+
			"%d and the smallest left out", coord.MaxUsageAgents+3, len(got.Agents), got.AgentsElided,
			totalOf(t, got, api.MeterBusySeconds), coord.MaxUsageAgents, all)
	}
	held, err := fleet.AgreeUsageTotals(context.Background(), coord.MintUsageTotalsSeries(time.Now()))
	if err != nil || len(held.Epoch.Agents) != coord.MaxUsageAgents {
		t.Fatalf("the mark holds %d agents (%v), want %d", len(held.Epoch.Agents), err, coord.MaxUsageAgents)
	}
}

// A COPY ON A NEWER GENERATION HOLDING LESS OF AN AGENT NEVER TAKES THE MARK'S
// POSITION: taken, any later copy at it holding as little would read as the
// totals gone back and mint an epoch. Mutation: judge the meters alone there.
func TestACopyOnANewerGenerationHoldingLessOfAnAgentLeavesTheMarksPosition(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	a := totalsWorld(t, copyAt(100, usage.Meters{AgentRuns: 3, Agents: map[string]int64{agentA: 9_000}}), fleet)
	first := totalsAnswer(t, do(t, a.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	newer := &stateTotals{totals: usage.Totals{Meters: usage.Meters{AgentRuns: 4,
		Agents: map[string]int64{agentA: 4_000, agentB: 6_000}},
		At: statelog.Position{Stream: "CREWLET_USAGE_LOG", Generation: 2, Seq: 5}}}
	b := totalsWorld(t, newer, fleet)
	got := totalsAnswer(t, do(t, b.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	held, err := fleet.AgreeUsageTotals(context.Background(), coord.MintUsageTotalsSeries(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != first.Epoch || agentsOf(got)[agentA] != 9 || held.Epoch.Generation != 1 ||
		held.Epoch.Sequence != 100 {
		t.Fatalf("a newer generation's copy holding less of an agent answered %+v and left the mark at "+
			"generation %d, %d; want agent a at 9 and the mark where it was", got, held.Epoch.Generation,
			held.Epoch.Sequence)
	}
}
