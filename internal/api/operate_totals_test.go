package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/usage"
)

// stateTotals answers the meter totals a case states, or the error it names.
// Every other usage read is the embedded nil's, which no totals case asks.
type stateTotals struct {
	queries.UsageReads
	meters usage.Meters
	err    error
}

func (s *stateTotals) MeterTotals(context.Context) (usage.Meters, error) { return s.meters, s.err }

// failingSeries is a coordination store this node cannot reach.
type failingSeries struct{ coord.UsageTotalsRecords }

func (failingSeries) AgreeUsageTotals(context.Context, coord.UsageTotalsSeries) (coord.UsageTotalsSeries, error) {
	return coord.UsageTotalsSeries{}, coord.ErrUnavailable
}

// totalsWorld is an operate world whose usage totals a case states.
func totalsWorld(t *testing.T, totals *stateTotals, series coord.UsageTotalsRecords) operateWorld {
	t.Helper()
	opts := api.Options{Sources: queries.Sources{Usage: totals}}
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
	for _, name := range []string{"source", "epoch", "observed_at", "meters"} {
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
		t.Errorf("%d meters, past the 32 a reader takes", len(out.Meters))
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
	return out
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
	want := []string{api.MeterAgentRuns, api.MeterComputeSeconds, api.MeterLLMInputTokens,
		api.MeterLLMOutputTokens, api.MeterToolCalls}
	for _, name := range want {
		if got := totalOf(t, before, name); got != 0 {
			t.Errorf("%s before any use = %d, want 0", name, got)
		}
	}
	if len(before.Meters) != len(want) {
		t.Errorf("the answer lists %d meters, want %d: %+v", len(before.Meters), len(want), before.Meters)
	}

	totals.meters = usage.Meters{AgentRuns: 7, BusyMS: 12_999, InputTokens: 40_000, OutputTokens: 900,
		ToolCalls: 600}
	after := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	for name, want := range map[string]int64{api.MeterAgentRuns: 7, api.MeterComputeSeconds: 12,
		api.MeterLLMInputTokens: 40_000, api.MeterLLMOutputTokens: 900, api.MeterToolCalls: 600} {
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
