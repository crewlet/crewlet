package engine

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// THE SPEND REPORT AND THE METER AGREE ACROSS MIDNIGHT: on a node 10 s behind
// the fleet at 23:59:55, a round is charged in the fleet's new day, and its
// record, stamped on the node's own clock in the day before, counts in the day
// the counter holds it in, so a day's spend and its budget read the same 42.
//
// Mutation: count a record in the day its instant falls on, or label its share
// on the node's own clock, and the fleet's day reads nothing where its counter
// holds 42.
func TestTheSpendReportAndTheMeterAgreeAcrossMidnight(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	lead := &org.Role{Name: "Lead"}
	fleet := coordmem.NewFleet()
	c := meteredCompany(config.TokenBudget{Day: ceiling(1000)}, lead)
	e := measuredEngine(fleet, c, rawEve, -10*time.Second)
	got, err := e.meterFor(c, lead.Handle()).Spend(ctx, 42)
	if err != nil || !got.OK {
		t.Fatalf("Spend(42) = (%+v, %v), want admitted", got, err)
	}
	fleetDay := period.At(period.Day, rawEve.Add(10*time.Second), time.UTC)

	id, _ := c.Org.AgentIDFor(lead)
	payload, err := json.Marshal(map[string]any{
		"agent_id": id.String(), "turn_id": "t-1", "phase": "execute", "model": "m-1",
		"input_tokens": 40, "output_tokens": 2, "total_tokens": 42,
		"spend_days": []any{map[string]any{"day": got.Day, "input_tokens": 40,
			"output_tokens": 2, "total_tokens": 42, "calls": 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Events().Append(ctx, store.EventRecord{
		ID: "phase-1", Type: "agent_phase_completed", Category: "agent", Time: rawEve,
		Tags:    map[string]string{"agent_id": id.String(), "turn_id": "t-1"},
		Payload: payload,
	}); err != nil {
		t.Fatalf("append the phase: %v", err)
	}

	u, err := fleet.Used(ctx, coord.OrgScope, windowsAt(fleetDay.Start, time.UTC))
	if err != nil || u.In(period.Day).Used != 42 {
		t.Fatalf("the company's day %s holds %+v (%v), want the 42 charged",
			fleetDay.Label, u.In(period.Day), err)
	}
	derived, err := db.UsageForDay(ctx, store.UsageWindow{Start: fleetDay.Start,
		End: fleetDay.End, Label: fleetDay.Label})
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, s := range derived.Seats {
		for _, cell := range s.Tokens {
			total += cell.Total
		}
	}
	if total != 42 {
		t.Errorf("the usage day %s reads %d tokens where its budget counted 42: the round "+
			"recorded at the node's 23:59:55 counted in another day", fleetDay.Label, total)
	}
}
