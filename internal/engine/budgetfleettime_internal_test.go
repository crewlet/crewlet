package engine

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// rawEve is 23:59:55 UTC on 14 March on this node's own clock, which its beat
// measured 10 s behind the fleet's within a second ([measuredEngine]): the
// fleet's time is 00:00:05 on the 15th.
var rawEve = time.Date(2026, time.March, 14, 23, 59, 55, 0, time.UTC)

// measuredEngine is an engine over fleet running epoch c on a clock that reads
// raw, its beat having measured it offset from the fleet's within a second.
func measuredEngine(fleet *coordmem.Fleet, c *Company, raw time.Time, offset time.Duration) *Engine {
	e := &Engine{backends: &Backends{Fleet: fleet}, clock: fixedClock(raw), fleetTime: newFleetClock()}
	e.fleetTime.reading.Store(&clockReading{fleet: &fleetMeasure{offset: offset, within: time.Second}})
	e.epoch.current.Store(c)
	return e
}

// EVERY CHARGE AND READ CUTS THE WINDOW THE FLEET IS IN, never the one this
// node's own clock is in: on a node 10 s behind at 23:59:55, a round, an
// auxiliary call and a collected run are counted in the fleet's new day, and
// the live frame draws that day, so a node behind never charges a window its
// peers have left. Mutation: any site's windows cut on e.now.
func TestEveryChargeAndReadCutsTheWindowTheFleetIsIn(t *testing.T) {
	t.Parallel()
	lead := &org.Role{Name: "Lead"}
	fleetDay := windowsAt(rawEve.Add(10*time.Second), time.UTC)
	for _, tc := range []struct {
		name   string
		charge func(ctx context.Context, e *Engine, c *Company) error
	}{
		{"a round", func(ctx context.Context, e *Engine, c *Company) error {
			_, err := e.meterFor(c, lead.Handle()).Spend(ctx, 42)
			return err
		}},
		{"an auxiliary call", func(ctx context.Context, e *Engine, c *Company) error {
			// The epoch's own seam, so its clock is the one under test; only
			// its heads are stood in for.
			registry, err := phase.NewRegistry([]phase.Entry{{Key: "p", Provider: &answeringProvider{}}})
			if err != nil {
				return err
			}
			c.Models = registry
			seam, _ := e.seamFor(c)
			seam.heads = staticHeads{provider: &answeringProvider{in: 30, out: 12}}
			member, err := seam.Auxiliary(lead, turnUse)
			if err != nil {
				return err
			}
			_, err = member.Provider.Complete(ctx, llm.Request{})
			return err
		}},
		{"a collected run", func(ctx context.Context, e *Engine, c *Company) error {
			id, _ := c.Org.AgentIDFor(lead)
			_, _, err := e.sandboxAccountant().Charge(ctx, id.String(), "", 42, nil)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			c := meteredCompany(config.TokenBudget{Day: ceiling(1000)}, lead)
			e := measuredEngine(fleet, c, rawEve, -10*time.Second)
			// Before any charge, so no slot already rolled answers for it.
			frame, sent := (&budgetReporter{engine: e}).frame(t.Context())
			if w := frame.Org.Windows; !sent || len(w) != 1 || w[0].Window != fleetDay[0].Label {
				t.Fatalf("frame before a charge = %+v, want the fleet's day %s", w, fleetDay[0].Label)
			}
			if err := tc.charge(t.Context(), e, c); err != nil {
				t.Fatal(err)
			}
			u, err := fleet.Used(t.Context(), coord.OrgScope, fleetDay)
			if err != nil || u.In(period.Day).Used != 42 {
				t.Fatalf("the company's day %s holds %+v (%v), want the 42 charged: the "+
					"charge was cut on the node's 23:59:55, not the fleet's 00:00:05",
					fleetDay[0].Label, u.In(period.Day), err)
			}
			frame, sent = (&budgetReporter{engine: e}).frame(t.Context())
			if w := frame.Org.Windows; !sent || len(w) != 1 || w[0].Window != fleetDay[0].Label || w[0].Used != 42 {
				t.Fatalf("frame = %+v, want the fleet's day %s at 42", w, fleetDay[0].Label)
			}
		})
	}
}

// A FULL WINDOW REFUSES UNTIL ITS END PASSES ON THE FLEET'S TIME, judged at the
// earliest edge: a node whose clock runs 10 s ahead, measured within a
// second, still holds its full day at 00:00:09.5 on its own clock, when the
// fleet's is 23:59:59.5 (its latest edge already past midnight) and a peer
// may still charge that day, and lets it go once the fleet's earliest is past
// midnight. Mutation: standing judged on the node's own clock, or at the
// latest edge.
func TestAFullWindowRefusesUntilItsEndPassesAtTheEarliest(t *testing.T) {
	t.Parallel()
	lead := &org.Role{Name: "Lead", TokenBudget: org.TokenCeilings{period.Day: 100}}
	c := meteredCompany(config.TokenBudget{}, lead)
	midnight := time.Date(2026, time.March, 15, 0, 0, 0, 0, time.UTC)
	at := midnight.Add(-time.Hour)
	m := &meter{budgets: coordmem.NewFleet(), agentScope: scopeOf(t, c, lead), basis: basisOf(c, lead),
		clock: func() fleettime.Clock { return nodeAt(at, 10*time.Second, 0, time.Second) }}
	if got, err := m.Spend(t.Context(), 101); err != nil || got.OK {
		t.Fatalf("Spend(101) of a 100-token day = (%+v, %v), want refused", got, err)
	}
	at = midnight.Add(-500 * time.Millisecond)
	if _, held := m.Refused(t.Context()); !held {
		t.Fatal("the day was let go at 00:00:09.5 on the node's clock, the fleet's 23:59:59.5")
	}
	at = midnight.Add(2 * time.Second)
	if got, held := m.Refused(t.Context()); held {
		t.Fatalf("the day is still held at the fleet's 00:00:02, past its end at the "+
			"earliest edge: %+v", got)
	}
}

// A MODEL'S LIMIT IS HELD ON THE FLEET'S TIME FROM ITS RECEIPT: the node a
// resume meets it on, 10 s ahead and measured within a second, converts the
// vendor's retry instant by what is left of it on its own clock, minted at the
// fleet's latest edge, so the hold every node then waits on is never early
// against that reading and stands 9 s short of the instant its own clock
// named. None stays none: only the park's release lifts it.
// Mutation: carry the instant as this node's own clock read it.
func TestAModelsLimitIsHeldOnTheFleetsTimeFromItsReceipt(t *testing.T) {
	t.Parallel()
	e := measuredEngine(coordmem.NewFleet(), nil, rawEve, 10*time.Second)
	retry := rawEve.Add(time.Minute)
	if got, want := e.atReceipt(retry), deadlineAt(retry.Add(-9*time.Second)); !got.Equal(want) {
		t.Fatalf("a limit lifting at %v on this node's clock is held until %v; want %v, a minute on "+
			"from the fleet's latest", retry, got.Shown(), want.Shown())
	}
	if got := e.atReceipt(time.Time{}); !got.IsZero() {
		t.Fatalf("a limit naming no instant is held until %v; want none", got.Shown())
	}
}
