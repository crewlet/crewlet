package builtin_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE WORK TOOLS CUT THEIR DAY ON THE COMPANY'S CLOCK, AS IT IS AT THE CALL
// (ADR-0018).
//
// 23:30 on 23 September in Los Angeles is 06:30 on the 24th in UTC, so a day
// cut on UTC is the wrong date for seven hours of every Los Angeles day. The
// clock is read at the call, not captured at registration: the operator's
// surface is not rebuilt for a new clock.
func TestTheWorkToolsCutTheirDayOnTheCompanysClockAtTheCall(t *testing.T) {
	t.Parallel()
	losAngeles, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	var clock atomic.Pointer[time.Location]
	clock.Store(losAngeles)

	now := time.Date(2026, time.September, 24, 6, 30, 0, 0, time.UTC)
	trk := newFakeTracker()
	reg := workRegistry(t, builtin.WorkDeps{
		Reader: trk, Writer: trk.as,
		Now:  func() time.Time { return now },
		Zone: clock.Load,
	})

	if res := callWork(t, reg, worklet.ListWorkItemsTool, map[string]any{"due": "overdue"}); res.Failed {
		t.Fatalf("list_work_items: %s", res.Output)
	}
	// Midnight on the 23rd in Los Angeles (PDT, UTC-7), which is where
	// `overdue` begins and what every row's overdue mark is cut on.
	if want := time.Date(2026, time.September, 23, 7, 0, 0, 0, time.UTC); !trk.query.DayStart.Equal(want) {
		t.Errorf("list_work_items cut today at %v, want the company's midnight %v",
			trk.query.DayStart, want)
	}
	callWork(t, reg, worklet.MyWorkTool, nil)
	if trk.myWorkZone != losAngeles {
		t.Errorf("my_work cut its day on %v, want the company's clock %v",
			trk.myWorkZone, losAngeles)
	}

	// AN APPLY MOVES THE CLOCK, and the same registered tools follow it.
	clock.Store(berlin)
	if res := callWork(t, reg, worklet.ListWorkItemsTool, map[string]any{"due": "overdue"}); res.Failed {
		t.Fatalf("list_work_items: %s", res.Output)
	}
	// Midnight on the 24th in Berlin (CEST, UTC+2).
	if want := time.Date(2026, time.September, 23, 22, 0, 0, 0, time.UTC); !trk.query.DayStart.Equal(want) {
		t.Errorf("after the clock moved, list_work_items cut today at %v, want %v",
			trk.query.DayStart, want)
	}
	callWork(t, reg, worklet.MyWorkTool, nil)
	if trk.myWorkZone != berlin {
		t.Errorf("after the clock moved, my_work cut its day on %v, want %v",
			trk.myWorkZone, berlin)
	}
}

// NO CLOCK IS UTC, never a crash: a surface wired without one is the default
// company, whose clock is UTC.
func TestAWorkSurfaceWithNoClockCutsOnUTC(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.September, 24, 6, 30, 0, 0, time.UTC)
	for name, zone := range map[string]func() *time.Location{
		"no seam":              nil,
		"a seam answering nil": func() *time.Location { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trk := newFakeTracker()
			reg := workRegistry(t, builtin.WorkDeps{
				Reader: trk, Writer: trk.as,
				Now:  func() time.Time { return now },
				Zone: zone,
			})
			callWork(t, reg, worklet.MyWorkTool, nil)
			if trk.myWorkZone != time.UTC {
				t.Errorf("my_work cut its day on %v, want UTC", trk.myWorkZone)
			}
		})
	}
}

// THE WORK TOOLS ASK AT THE FLEET'S EARLIEST EDGE (ADR-0203): on a node an
// hour ahead of the fleet, list_work_items cuts today where the fleet's time
// says, never at the node's own reading an hour on, so at 23:30 in Los Angeles
// nothing due today reads overdue. With no fleet clock the tool is refused,
// never asked on the node's own clock.
//
// Mutation: ask at the tool's own clock, or answer with no fleet clock, and
// this fails.
func TestTheWorkToolsAskAtTheFleetsEarliestEdge(t *testing.T) {
	t.Parallel()
	losAngeles, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	fleet := time.Date(2026, time.September, 24, 6, 30, 0, 0, time.UTC)
	own := func() time.Time { return fleet.Add(time.Hour) }
	trk := newFakeTracker()
	deps := builtin.WorkDeps{Reader: trk, Writer: trk.as, Now: own,
		Zone: func() *time.Location { return losAngeles },
		Fleet: fleettime.New(own, func() (time.Duration, time.Duration, bool) {
			return time.Hour, 5 * time.Second, true
		})}
	if res := callWork(t, workRegistry(t, deps), worklet.ListWorkItemsTool, map[string]any{"due": "overdue"}); res.Failed {
		t.Fatalf("list_work_items: %s", res.Output)
	}
	// Midnight on the 23rd in Los Angeles: the fleet's day, not the node's 24th.
	if want := time.Date(2026, time.September, 23, 7, 0, 0, 0, time.UTC); !trk.query.DayStart.Equal(want) {
		t.Errorf("a node an hour ahead cut today at %v, want the fleet's midnight %v",
			trk.query.DayStart, want)
	}

	deps.Fleet = fleettime.Clock{}
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, builtin.Deps{Work: deps,
		Authorize: builtin.Decide(authz.NoChart{}, fleettime.New(nil, nil))}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if res := callWork(t, reg, worklet.ListWorkItemsTool, nil); !res.Failed ||
		tools.RefusalOf(res) != tools.RefusalUnavailable {
		t.Errorf("list_work_items with no fleet clock answered %q, want it refused as unavailable",
			res.Output)
	}
}
