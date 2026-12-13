package engine_test

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// A RUNNING NODE PUBLISHES ITS OWN DAY, AND NAMES THE SEAT FROM THE CHART.
//
// This holds the wiring: a phase in this node's event log reaches the
// replicated rows through its own publisher, on the company's clock, with the
// seat's handle taken from the chart, not from a record that may carry none.
// THE PHASE IS RECORDED AFTER BOOT, so only a LIVE loop publishes it: one that
// flushed once and died (bound to the start's context, a single Flush where Run
// belongs) does not. DECIDED ON THE LOOP'S OWN TICKS: the rows are read once a
// tick that began after the phase settled the day, so a stalled runner only
// waits longer, and a loop that never ticks again is the liveness bound's to
// fail. The cadence is shortened; the production one is the usage package's.
func TestARunningNodePublishesItsOwnDay(t *testing.T) {
	t.Parallel()
	var settled atomic.Int64
	ticked := make(chan struct{}, 1)
	e := newEngine(t, engine.WithUsageSettled(
		engine.WithUsageFlushEvery(engine.Options{}, 50*time.Millisecond), func() {
			settled.Add(1)
			select {
			case ticked <- struct{}{}:
			default:
			}
		}))
	db := e.Backends().Store

	var seatID, handle string
	c := e.Company()
	for role := range c.Org.AllRoles() {
		if id, ok := c.Org.AgentIDFor(role); ok {
			seatID, handle = id.String(), role.Handle()
			break
		}
	}
	if seatID == "" {
		t.Fatal("the test company has no agent seat")
	}

	now := time.Now().UTC()
	day := period.At(period.Day, now, e.Zone()).Label
	payload, err := json.Marshal(map[string]any{
		"agent_id": seatID, "turn_id": "turn-usage", "phase": "execute",
		"model": "m-1", "provider_key": "primary",
		"input_tokens": 321, "output_tokens": 12, "total_tokens": 333,
		"spend_days": []any{map[string]any{"day": day, "input_tokens": 321,
			"output_tokens": 12, "total_tokens": 333}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Events().Append(t.Context(), store.EventRecord{
		ID: "usage-phase-1", Type: "agent_phase_completed", Category: "agent",
		Time: now, Tags: map[string]string{"agent_id": seatID, "turn_id": "turn-usage"},
		Payload: payload,
	}); err != nil {
		t.Fatalf("append a phase: %v", err)
	}

	// THE SECOND SETTLED TICK FROM HERE began after the first ended, so
	// after the phase was recorded.
	for want := settled.Load() + 2; settled.Load() < want; {
		select {
		case <-ticked:
		case <-time.After(time.Minute): //fixedwait:liveness
			t.Fatalf("the usage publisher settled no tick in a minute (%d in all) — "+
				"nothing publishes this node's day", settled.Load())
		}
	}
	rows, err := usage.Spend(t.Context(), db.Replicated(), usage.SpendQuery{From: day, To: day})
	if err != nil {
		t.Fatalf("read the spend: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("a settled tick after the phase left the replicated rows holding %+v for %s, "+
			"want this node's day", rows, day)
	}
	if r := rows[0]; r.AgentID != seatID || r.Input != 321 || r.Handle != handle || r.Node == "" {
		t.Fatalf("the node published %+v — want seat %s named %q at input 321, "+
			"under this node's id", r, seatID, handle)
	}
}
